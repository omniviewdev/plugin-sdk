package live_test

import (
	"bytes"
	"errors"
	"sync"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

func TestNewFallsBackToDefaultLevel(t *testing.T) {
	if got := live.New("bogus").Level(); got != privacy.DefaultLevel {
		t.Fatalf("level = %s", got)
	}
}

func TestApplyGenerations(t *testing.T) {
	s := live.New(privacy.LevelLocal)
	gen, ok, err := s.Apply(live.Config{Generation: 0, Level: privacy.LevelAll}, nil)
	if err != nil || !ok || gen != 0 {
		t.Fatalf("first config at generation 0: gen %d ok %v err %v", gen, ok, err)
	}
	if _, ok, _ = s.Apply(live.Config{Generation: 0, Level: privacy.LevelOff}, nil); ok {
		t.Fatal("same generation applied twice")
	}
	if _, ok, _ = s.Apply(live.Config{Generation: 2, Level: privacy.LevelError}, nil); !ok {
		t.Fatal("newer generation refused")
	}
	if gen, ok, _ = s.Apply(live.Config{Generation: 1, Level: privacy.LevelOff}, nil); ok || gen != 2 {
		t.Fatalf("older generation: gen %d ok %v", gen, ok)
	}
	if s.Level() != privacy.LevelError {
		t.Fatalf("level = %s", s.Level())
	}
}

func TestApplyRejectsInvalidConfig(t *testing.T) {
	s := live.New(privacy.LevelLocal)
	for _, tc := range []struct {
		cfg live.Config
		key []byte
	}{
		{live.Config{Generation: 1, Level: "loud"}, nil},
		{live.Config{Generation: 1, Level: privacy.LevelAll}, []byte("short")},
	} {
		if _, _, err := s.Apply(tc.cfg, tc.key); !errors.Is(err, live.ErrInvalidConfig) {
			t.Errorf("err = %v", err)
		}
	}
	if s.Generation() != 0 || s.Level() != privacy.LevelLocal {
		t.Fatal("refused config changed the state")
	}
}

func TestRefFollowsKey(t *testing.T) {
	s := live.New(privacy.LevelLocal)
	if s.Ref("connection", "prod") != "" {
		t.Fatal("ref without a key")
	}
	key := bytes.Repeat([]byte{1}, privacy.KeySize)
	if _, _, err := s.Apply(live.Config{Generation: 1, Level: privacy.LevelLocal}, key); err != nil {
		t.Fatal(err)
	}
	key[0] = 9 // the state keeps its own copy
	p, _ := privacy.NewPseudonymizer(bytes.Repeat([]byte{1}, privacy.KeySize))
	if got := s.Ref("connection", "prod"); got != p.RefKind("connection", "prod") {
		t.Fatalf("ref = %q", got)
	}
	if _, _, err := s.Apply(live.Config{Generation: 2, Level: privacy.LevelLocal}, nil); err != nil {
		t.Fatal(err)
	}
	if s.Ref("connection", "prod") != "" {
		t.Fatal("a config without a key keeps the old key")
	}
}

func TestOnChange(t *testing.T) {
	s := live.New(privacy.LevelLocal)
	var mu sync.Mutex
	var got []privacy.Level
	cancel := s.OnChange(func(c live.Config) {
		mu.Lock()
		got = append(got, c.Level)
		mu.Unlock()
	})
	_, _, _ = s.Apply(live.Config{Generation: 1, Level: privacy.LevelAll}, nil)
	_, _, _ = s.Apply(live.Config{Generation: 1, Level: privacy.LevelOff}, nil) // ignored
	cancel()
	_, _, _ = s.Apply(live.Config{Generation: 2, Level: privacy.LevelOff}, nil)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != privacy.LevelAll {
		t.Fatalf("calls = %v", got)
	}
}

func TestConcurrentApplyEndsAtNewest(t *testing.T) {
	s := live.New(privacy.LevelLocal)
	var wg sync.WaitGroup
	for i := 1; i <= 50; i++ {
		wg.Add(1)
		go func(gen uint64) {
			defer wg.Done()
			level := privacy.LevelOff
			if gen == 50 {
				level = privacy.LevelAll
			}
			_, _, _ = s.Apply(live.Config{Generation: gen, Level: level}, nil)
		}(uint64(i))
	}
	wg.Wait()
	if s.Generation() != 50 || s.Level() != privacy.LevelAll {
		t.Fatalf("gen %d level %s", s.Generation(), s.Level())
	}
}
