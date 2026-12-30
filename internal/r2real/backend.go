package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
)

type item struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	Mark    string `json:"mark,omitempty"`
	Job     string `json:"job,omitempty"`
	ReadyAt int64  `json:"readyAt,omitempty"` // Milliseconds of the wall clock.
}

type arrival struct {
	Method string `json:"Method"`
	Path   string `json:"Path"`
	Key    string `json:"Key"`
	Run    string `json:"Run"`
	At     int64  `json:"At"`
}

// hangFor is how long a request hangs, longer than a host waits for it.
const hangFor = 3 * time.Second

type backend struct {
	mu       sync.Mutex
	dir      string
	Items    []item         `json:"Items"`
	Made     int            `json:"Made"` // Items ever made, so that no ID comes again.
	Arrivals []arrival      `json:"Arrivals"`
	Keys     map[string]int `json:"Keys"`
	Account  string         `json:"Account"`
	fault    struct {
		Point, Act string
		Times      int
	}
}

func (b *backend) save() {
	raw, _ := json.Marshal(b)
	_ = os.WriteFile(filepath.Join(b.dir, "backend.tmp"), raw, ownerOnly)
	_ = os.Rename(filepath.Join(b.dir, "backend.tmp"), filepath.Join(b.dir, "backend.json"))
}

// at does what the test asked for at a point. It is true when the request has been answered, or never will be.
func (b *backend) at(point string, w http.ResponseWriter) bool {
	b.mu.Lock()
	act := ""
	if b.fault.Point == point && b.fault.Times > 0 {
		b.fault.Times--
		act = b.fault.Act
	}
	b.mu.Unlock()
	switch act {
	case "kill":
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	case "drop":
		c, _, _ := w.(http.Hijacker).Hijack() //nolint:errcheck // A server of HTTP/1 can hijack.
		_ = c.Close()
		return true
	case "refuse":
		http.Error(w, "text is not allowed", http.StatusUnprocessableEntity)
		return true
	case "sign in":
		http.Error(w, "sign in", http.StatusUnauthorized)
		return true
	case "hang":
		time.Sleep(hangFor)
	case "hang and refuse":
		time.Sleep(hangFor)
		http.Error(w, "text is not allowed", http.StatusUnprocessableEntity)
		return true
	}
	return false
}

func reply(w http.ResponseWriter, code int, v any) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (b *backend) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text  string `json:"text"`
		DurMS int64  `json:"durMs"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	b.mu.Lock()
	b.Arrivals = append(
		b.Arrivals,
		arrival{"POST", r.URL.Path, r.Header.Get("Idempotency-Key"), r.Header.Get("X-Run"), time.Now().UnixMilli()},
	)
	b.save()
	b.mu.Unlock()
	if b.at("before commit", w) {
		return
	}
	b.mu.Lock()
	it := item{ID: fmt.Sprintf("item-%d", b.Made+1), Text: in.Text, Mark: r.Header.Get("X-Mark")}
	if in.DurMS > 0 {
		it.Job, it.ReadyAt = "job-"+it.ID, time.Now().UnixMilli()+in.DurMS
	}
	it = b.keep(it, r)
	b.save()
	b.mu.Unlock()
	if b.at("after commit", w) {
		return
	}
	reply(w, http.StatusCreated, it)
}

// keep adds the item, unless the backend honours a key that it has seen. The caller holds mu.
func (b *backend) keep(it item, r *http.Request) item {
	if key := r.Header.Get("Idempotency-Key"); key != "" && r.Header.Get("X-Honour") != "" {
		if n, seen := b.Keys[key]; seen {
			return b.Items[n]
		}
		b.Keys[key] = len(b.Items)
	}
	b.Made++
	b.Items = append(b.Items, it)
	return it
}

func (b *backend) remove(w http.ResponseWriter, r *http.Request) {
	if b.at("delete", w) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n := slices.IndexFunc(b.Items, func(i item) bool { return i.ID == r.PathValue("id") })
	if n < 0 {
		http.Error(w, "gone", http.StatusNotFound)
		return
	}
	b.Items = slices.Delete(b.Items, n, n+1)
	b.save()
}

func serveBackend(dir string) error {
	b := &backend{dir: dir, Keys: map[string]int{}, Account: "A"}
	//nolint:gosec // The test names the folder.
	if raw, err := os.ReadFile(filepath.Join(dir, "backend.json")); err == nil {
		_ = json.Unmarshal(raw, b)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /items", b.create)
	mux.HandleFunc("GET /account", func(w http.ResponseWriter, _ *http.Request) {
		if b.at("account", w) {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		reply(w, http.StatusOK, "account:"+b.Account)
	})
	mux.HandleFunc("POST /account", func(_ http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.Account = r.URL.Query().Get("is")
	})
	mux.HandleFunc("DELETE /items/{id}", b.remove)
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		n := slices.IndexFunc(b.Items, func(i item) bool { return i.ID == r.PathValue("id") })
		if n < 0 {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		reply(w, http.StatusOK, b.Items[n])
	})
	mux.HandleFunc("GET /items", func(w http.ResponseWriter, _ *http.Request) {
		if b.at("read", w) {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		reply(w, http.StatusOK, b.Items)
	})
	mux.HandleFunc("GET /world", func(w http.ResponseWriter, _ *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		reply(w, http.StatusOK, b)
	})
	mux.HandleFunc("POST /fault", func(_ http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.fault.Times = max(1, len(r.URL.Query().Get("times")))
		b.fault.Point, b.fault.Act = r.URL.Query().Get("point"), r.URL.Query().Get("act")
	})
	address := "127.0.0.1:0"
	//nolint:gosec // The test names the folder.
	if raw, err := os.ReadFile(filepath.Join(dir, "backend.addr")); err == nil {
		address = string(raw)
	}
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", address)
	if err != nil {
		return err
	}
	at := filepath.Join(dir, "backend.addr")
	//nolint:gosec // The test names the folder.
	if err = os.WriteFile(at, []byte(l.Addr().String()), ownerOnly); err != nil {
		return err
	}
	return http.Serve(l, mux) //nolint:gosec // Loopback, for the time of one test.
}
