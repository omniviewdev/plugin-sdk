package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

// run is the file of one run. It never holds the input or the body of a record. Handle is for no screen.
type run struct {
	Head     resourcev2.WriteHead `json:"Head"`
	Press    string               `json:"Press"`
	Began    int64                `json:"Began"`
	Open     bool                 `json:"Open"`
	Outcome  resourcev2.Outcome   `json:"Outcome"`
	Effect   resourcev2.Effect    `json:"Effect"`
	Usable   bool                 `json:"Usable"`
	Paused   string               `json:"Paused"` // Why nobody could look, or looking, restart, or empty.
	Waits    []string             `json:"Waits"`
	Format   uint32               `json:"Format"`
	Handle   []byte               `json:"Handle"`
	Address  string               `json:"Address"`
	Reason   string               `json:"Reason"`
	Tries    int                  `json:"Tries"`
	FirstTry int64                `json:"FirstTry"`
	Heard    int64                `json:"Heard"`

	Words string `json:"Words"` // Made for the reader.
	Looks int    `json:"Looks"`
	due   time.Time
	busy  bool
}

const (
	looksToEnd = 4
	timeToEnd  = 1200 * time.Millisecond // Two minutes, a hundred times faster.

	callLimit   = 5 * time.Second
	observeCall = 35 * time.Second
	beat        = 20 * time.Millisecond // How often the host looks at what there is to do.
	soonestMs   = 100
	soonest     = soonestMs * time.Millisecond
	afterNoWord = 400 * time.Millisecond // After a look that could not tell.
	latestMs    = 3_600_000
	atOnce      = 4 // Looks.
)

type host struct {
	mu       sync.Mutex
	store    store
	runs     map[string]*run // By press.
	client   *rp.Client
	process  *goplugin.Client
	pid      int
	bin      string
	backend  string
	revision string
	typ      resourcev2.TypeActionTarget
	facts    resourcev2.CreateFacts
	limit    time.Duration
	refused  string // The last press that made no run.
}

func serveHost(state, bin, backend string) error {
	//nolint:gosec // The test names the folder.
	f, err := os.OpenFile(filepath.Join(state, ".lock"), os.O_CREATE|os.O_RDWR, ownerOnly)
	if err != nil {
		return err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another instance holds the lock")
	}
	defer f.Close()
	h := &host{
		store:   store{filepath.Join(state, "runs"), true},
		runs:    map[string]*run{},
		bin:     bin,
		backend: backend,
		limit:   callLimit,
	}
	if v := os.Getenv("R2_CALL_LIMIT"); v != "" {
		h.limit, _ = time.ParseDuration(v)
	}
	if err = os.MkdirAll(h.store.dir, ownerFolder); err != nil {
		return err
	}
	runs, _ := h.store.load()
	for _, r := range runs {
		if r.Open {
			r.Paused = "restart"
		}
		h.runs[r.Press] = &r
	}
	if err = h.startPlugin(); err != nil {
		return err
	}
	go h.keepPlugin()
	go h.observer()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /press", func(w http.ResponseWriter, r *http.Request) {
		var in json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&in)
		pressed := h.press(r.URL.Query().Get("id"), in, r.URL.Query().Get("place"))
		h.mu.Lock() // The observer writes to the run.
		defer h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(pressed)
	})
	mux.HandleFunc("POST /delete", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(h.delete(r.URL.Query().Get("item")))
	})
	mux.HandleFunc("GET /runs", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, r := range h.runs {
			r.Words = r.says()
		}
		_ = json.NewEncoder(w).Encode(h.runs)
	})
	mux.HandleFunc("GET /info", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"pid": h.pid, "refused": h.refused})
	})
	mux.HandleFunc("POST /plugin", func(_ http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.bin = r.URL.Query().Get("bin")
	})
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	at := filepath.Join(state, "host.addr")
	//nolint:gosec // The test names the folder.
	wrote := os.WriteFile(at+".tmp", []byte(l.Addr().String()), ownerOnly)
	if err = errors.Join(wrote, os.Rename(at+".tmp", at)); err != nil { //nolint:gosec // The test names the folder.
		return err
	}
	return http.Serve(l, mux) //nolint:gosec // Loopback, for the time of one test.
}

func (r *run) says() string {
	if r.Open {
		return wordsOpen(r.Paused, r.Waits, time.UnixMilli(r.Heard).Format("2 Jan 15:04"))
	}
	return words(r.Outcome, r.Effect, r.Usable, r.Reason)
}

// startPlugin is loader.go of the host: automatic TLS, one listener for the broker, only gRPC.
func (h *host) startPlugin() error {
	h.mu.Lock()
	bin := h.bin
	h.mu.Unlock()
	cmd := exec.CommandContext(context.Background(), bin)
	cmd.Env = []string{
		"HOME=" + os.Getenv("HOME"),
		"TMPDIR=" + os.Getenv("TMPDIR"),
		"OMNIVIEW_STATE_DIR=" + os.Getenv("OMNIVIEW_STATE_DIR"),
		"R2_BACKEND=" + h.backend,
		"R2_FAULT=" + os.Getenv("R2_PLUGIN_FAULT"),
		"R2_SIMPLE=" + os.Getenv("R2_SIMPLE"),
	}
	process := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:     sdk.HandshakeConfig(pluginID),
		VersionedPlugins:    map[int]goplugin.PluginSet{1: {"resource": &rp.GRPCPlugin{}}},
		GRPCBrokerMultiplex: true, AutoMTLS: true, Cmd: cmd, SkipHostEnv: true,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC}, GRPCDialOptions: sdk.GRPCDialOptions(),
		Logger: hclog.New(&hclog.LoggerOptions{Level: hclog.Error, Output: os.Stderr}),
	})
	protocol, err := process.Client()
	if err != nil {
		return err
	}
	raw, err := protocol.Dispense("resource")
	if err != nil {
		return err
	}
	c, ctx := raw.(*rp.Client), context.Background() //nolint:errcheck // The set above serves only this type.
	if _, err = c.LoadConnections(ctx); err != nil {
		return err
	}
	if _, err = c.StartConnection(ctx, connectionID); err != nil {
		return err
	}
	catalog, err := c.Catalog(ctx, resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: connectionID}})
	if err != nil {
		return err
	}
	typ := catalog.Types[0]
	var facts resourcev2.CreateFacts
	if len(typ.Writes) > 0 { // A version that lost its create still answers looks.
		if facts, err = resourcev2.ReadCreateFacts(typ.Writes[0].Consent); err != nil {
			return err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.client, h.process, h.pid, h.revision, h.facts = c, process, cmd.Process.Pid, catalog.Revision, facts
	h.typ = resourcev2.TypeActionTarget{
		Provider:  catalog.Provider,
		Authority: "host",
		Type:      typ.Type,
		Scope:     resourcev2.QueryScope{},
	}
	return nil
}

func (h *host) keepPlugin() {
	for range time.Tick(beat) {
		h.mu.Lock()
		gone := h.process.Exited()
		h.mu.Unlock()
		if gone {
			_ = h.startPlugin()
		}
	}
}

func (h *host) saveLocked(r *run) {
	if err := h.store.save(r.Head.RunID, r); err != nil {
		panic(err)
	}
}

// press is the door. shown stands for the place that an earlier question showed; without it the question is made now.
func (h *host) press(token string, in json.RawMessage, shown string) *run {
	h.mu.Lock()
	known, c, revision := h.runs[token], h.client, h.revision
	h.mu.Unlock()
	if known != nil {
		return known // One press, one run.
	}
	none := func(why string) *run {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.refused = why
		return &run{Outcome: resourcev2.Refused, Reason: why}
	}
	// The question: it needs a plugin that answers, and the account that its client reaches now.
	asking, cancel := context.WithTimeout(context.Background(), h.limit)
	status, err := c.CheckConnection(asking, connectionID)
	cancel()
	if err != nil {
		return none("The plugin is not running. Nothing was sent")
	}
	if line, mayAsk := wordsPlace(status); !mayAsk {
		return none(line + ". Nothing was sent")
	}
	if shown == "" {
		shown = status.Place
	}
	h.mu.Lock()
	if known = h.runs[token]; known != nil { // Another call with this press was quicker.
		h.mu.Unlock()
		return known
	}
	r := &run{
		Press:  token,
		Open:   true,
		Effect: resourcev2.EffectUnknown,
		Began:  time.Now().UnixMilli(),
		Heard:  time.Now().UnixMilli(),
		busy:   true,
		Head: resourcev2.WriteHead{
			Route: resourcev2.AccessRoute{
				Connection: connectionID,
			}, RunID: resourcev2.NewRunID(), Verb: resourcev2.VerbCreate, Target: h.typ, Place: shown,
		},
	}
	fault("host before save")
	h.runs[token] = r
	h.saveLocked(r)
	fault("host after save")
	h.mu.Unlock()
	body := map[string]resourcev2.Value{"json": {Kind: kindString, String: string(in)}}
	var note struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(in, &note)
	body["text"] = resourcev2.Value{Kind: kindString, String: note.Text}
	ctx, cancel := context.WithTimeout(resourcev2.WithCatalogRevision(context.Background(), revision), h.limit)
	defer cancel()
	go fault("host while sending")
	answer, err := c.Write(
		ctx,
		resourcev2.WriteRequest{WriteHead: r.Head, Input: resourcev2.Value{Kind: "map", Map: body}},
	)
	fault("host before the answer is saved")
	h.mu.Lock()
	defer h.mu.Unlock()
	r.busy = false
	switch {
	case resourcev2.IsWriteRefused(err):
		r.Open, r.Outcome, r.Effect, r.Reason = false, resourcev2.Refused, resourcev2.EffectNone, "Nothing was sent"
	case err != nil:
		r.Paused = looking
	default:
		h.take(r, answer)
	}
	h.saveLocked(r)
	return r
}

// take puts an answer into the record. It is the only place that ends a run.
func (h *host) take(r *run, a resourcev2.RunAnswer) {
	r.due = time.Now().Add(soonest)
	switch {
	case a.Refused != nil:
		r.Open, r.Outcome, r.Effect = false, resourcev2.Refused, resourcev2.EffectNone
		r.Paused, r.Reason = "", a.Refused.Message
		return
	case a.Report == nil:
		r.Paused = a.Paused // It never counts.
		return
	}
	r.Heard = time.Now().UnixMilli()
	if len(a.Report.Handle.Data) > 0 {
		r.Handle, r.Format = a.Report.Handle.Data, a.Report.Handle.Format
	}
	facts := resourcev2.RunFacts{}
	switch {
	case a.Report.Cannot != nil:
		if r.Tries++; r.FirstTry == 0 {
			r.FirstTry = time.Now().UnixMilli()
		}
		r.Paused, r.due = looking, time.Now().Add(afterNoWord)
		if a.Report.Cannot.Final || r.Tries >= looksToEnd && time.Since(time.UnixMilli(r.FirstTry)) >= timeToEnd {
			r.Open, r.Outcome, r.Paused = false, resourcev2.Unknown, ""
		}
	case a.Report.Going != nil:
		s := a.Report.Going
		facts, r.Paused, r.Waits, r.Tries, r.FirstTry = s.RunFacts, "", s.Waits, 0, 0
		if s.Effect != resourcev2.EffectUnknown {
			r.Effect = s.Effect
		}
		again := min(max(s.AgainMS, soonestMs), latestMs)
		r.due = time.Now().Add(time.Duration(again) * time.Millisecond)
	default:
		e := a.Report.End
		facts, r.Open, r.Outcome, r.Usable, r.Paused = e.RunFacts, false, e.Outcome, e.Usable, ""
		if e.Effect != resourcev2.EffectUnknown {
			r.Effect = e.Effect
		}
		if e.Reason != nil {
			r.Reason = e.Reason.Message
		}
	}
	if facts.Reference != nil {
		r.Address = facts.Reference.Address.ID
	}
}

// observer asks for each run by itself, four at once.
func (h *host) observer() {
	slots := make(chan struct{}, atOnce)
	for range time.Tick(beat) {
		h.mu.Lock()
		for _, r := range h.runs {
			if !r.Open || r.busy || r.due.After(time.Now()) {
				continue
			}
			select {
			case slots <- struct{}{}:
			default:
				continue
			}
			r.busy = true
			r.Looks++
			c, ref := h.client, resourcev2.RunRef{
				WriteHead: r.Head,
				Handle:    resourcev2.Handle{Format: r.Format, Data: r.Handle},
			}
			go func() {
				defer func() { <-slots }()
				ctx, cancel := context.WithTimeout(context.Background(), observeCall)
				defer cancel()
				a, err := c.ObserveRun(ctx, ref)
				if err != nil {
					a = resourcev2.RunAnswer{Paused: resourcev2.PausedNoContact}
				}
				h.mu.Lock()
				defer h.mu.Unlock()
				r.busy = false
				h.take(r, a)
				fault("host before a look is saved")
				h.saveLocked(r)
				fault("host after a look is saved")
			}()
		}
		h.mu.Unlock()
	}
}

// delete is today's arm mutate, which S1b leaves as it is.
func (h *host) delete(id string) string {
	h.mu.Lock()
	c, revision, typ := h.client, h.revision, h.typ
	h.mu.Unlock()
	_, err := c.Mutate(resourcev2.WithCatalogRevision(context.Background(), revision), resourcev2.MutationRequest{
		Route: resourcev2.AccessRoute{Connection: connectionID}, Operation: "delete",
		Input: resourcev2.Value{Kind: "null"},
		Reference: resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider:  typ.Provider,
				Authority: typ.Authority,
				Type:      typ.Type,
				ID:        id,
			},
		},
	})
	switch {
	case err == nil:
		return "Deleted"
	case resourcev2.IsWriteRefused(err):
		var said *resourcev2.ResourceOperationError
		_ = errors.As(err, &said)
		return "Not deleted: " + said.Message
	}
	return "Not known if it was deleted"
}
