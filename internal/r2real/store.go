package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// store holds one file for each run, temporary file, sync, rename, sync of the folder.
type store struct {
	dir        string
	syncFolder bool
}

func (s store) save(id string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	final := filepath.Join(s.dir, id+".json")
	f, err := os.CreateTemp(s.dir, id+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync() // F_FULLFSYNC on this system.
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), final); err != nil || !s.syncFolder {
		return err
	}
	folder, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

// load reads the runs, and counts the files that cannot be read.
func (s store) load() ([]run, int) {
	var runs []run
	broken := 0
	names, _ := os.ReadDir(s.dir)
	for _, n := range names {
		if !strings.HasSuffix(n.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, n.Name()))
		var r run
		if err != nil || json.Unmarshal(raw, &r) != nil {
			broken++
			continue
		}
		runs = append(runs, r)
	}
	return runs, broken
}

const (
	usualReport = 4 << 10
	largeReport = 190 << 10
	perMilli    = 1000 // Microseconds.
)

func benchStore(dir string) error {
	payload := map[string]string{"report": strings.Repeat("x", usualReport)}
	big := map[string]string{"report": strings.Repeat("x", largeReport)}
	for _, c := range []struct {
		name       string
		n, workers int
		folder     bool
		v          any
	}{
		{"200 saves, one at a time, 4 KiB", 200, 1, true, payload},
		{"200 saves, one at a time, no folder sync", 200, 1, false, payload},
		{"200 saves at once, 4 KiB", 200, 200, true, payload},
		{"200 saves, 8 at once, 4 KiB", 200, 8, true, payload},
		{"200 saves at once, 190 KiB", 200, 200, true, big},
	} {
		folder, err := os.MkdirTemp(dir, "bench")
		if err != nil {
			return err
		}
		s := store{folder, c.folder}
		took := make([]time.Duration, c.n)
		slots := make(chan struct{}, c.workers)
		var all sync.WaitGroup
		begin := time.Now()
		for i := range c.n {
			at := time.Now()
			if c.workers < c.n {
				slots <- struct{}{}
				at = time.Now()
			}
			all.Go(func() {
				if failed := s.save(fmt.Sprint("run-", i), c.v); failed != nil {
					panic(failed)
				}
				took[i] = time.Since(at)
				if c.workers < c.n {
					<-slots
				}
			})
		}
		all.Wait()
		total := time.Since(begin)
		slices.Sort(took)
		fmt.Fprintf(
			os.Stdout,
			"%-44s p50 %7.1f ms  p99 %7.1f ms  max %7.1f ms  all %7.1f ms\n",
			c.name,
			ms(took[c.n/2]),
			ms(took[c.n*99/100]),
			ms(took[c.n-1]),
			ms(total),
		)
		_ = os.RemoveAll(folder) //nolint:gosec // The folder that this run made.
	}
	return nil
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / perMilli }
