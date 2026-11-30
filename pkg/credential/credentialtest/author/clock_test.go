package author_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

func apiSlots() credential.PluginOpts {
	return credential.PluginOpts{Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}}}
}

// Without an option the mounted clock starts at the wall-clock instant of
// Mount, stays frozen, and moves only through Advance.
func TestMountedClockStartsAtTheWallClockAndOnlyAdvanceMovesIt(t *testing.T) {
	before := time.Now()
	h := credentialtest.Mount(t, "images", apiSlots())
	after := time.Now()
	start := h.Now()
	if start.Before(before) || start.After(after) {
		t.Fatal("the mounted clock did not start at the wall-clock instant of Mount")
	}
	providerOK(t, "bind", h.Bind(providerContext(t), map[string][]credential.Lease{"api": {token(providerMarker)}}))
	if !h.Now().Equal(start) {
		t.Fatal("the mounted clock followed the wall clock instead of staying frozen")
	}
	h.Advance(90 * time.Minute)
	if !h.Now().Equal(start.Add(90 * time.Minute)) {
		t.Fatal("Advance did not move the mounted clock by exactly its argument")
	}
}

func TestStartTimeOptionSetsTheFrozenClock(t *testing.T) {
	for _, start := range []time.Time{
		time.Date(2031, time.March, 4, 5, 6, 7, 8, time.UTC),
		time.Date(2650, time.January, 1, 0, 0, 0, 0, time.UTC), // More than one Duration away from the fake epoch.
		time.Date(1970, time.January, 2, 0, 0, 0, 0, time.UTC),
	} {
		h := credentialtest.Mount(t, "images", apiSlots(), credentialtest.WithStartTime(start))
		if !h.Now().Equal(start) {
			t.Fatalf("WithStartTime(%s) mounted a clock at %s", start, h.Now())
		}
		h.Advance(time.Hour)
		if !h.Now().Equal(start.Add(time.Hour)) {
			t.Fatal("Advance moved a clock which began at an explicit start time incorrectly")
		}
	}
}

// An issuer built with an injected clock follows Advance; one that reads
// time.Now is judged against a clock which no longer follows it afterwards.
func TestIssuerClockInjectionFollowsAdvance(t *testing.T) {
	clock := timeutil.NewFakeClock()
	clock.Advance(time.Since(clock.Now())) // Anchor at the wall clock, as a production issuer assumes.
	meta := bearerMeta("Clocked")
	issuer := func(id string, now func() time.Time) credential.Issuer {
		return credential.Issuer{ID: id, Produces: credential.TypeBearer, Revocation: credential.TTLBound,
			Discover: credential.OneCandidate("only", meta),
			Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
				return credential.Issued(credential.Bearer([]byte(providerMarker)),
					credential.Until(now().Add(30*time.Second))), nil
			},
		}
	}
	h := credentialtest.Mount(t, "images", credential.PluginOpts{Issuers: []credential.Issuer{
		issuer("injected", clock.Now), issuer("wall", time.Now),
	}}, credentialtest.WithClock(clock))
	ctx := providerContext(t)
	for _, id := range []string{"injected", "wall"} {
		if _, err := h.Discover(ctx, id); err != nil {
			t.Fatal("discovery did not complete")
		}
	}
	if !h.Now().Equal(clock.Now()) {
		t.Fatal("the mount did not adopt the caller's clock")
	}
	issue := func(id string) error {
		_, err := h.Issue(ctx, id, "only", credentialtest.Attempt{MaxTTL: time.Minute})
		return err
	}
	if issue("injected") != nil || issue("wall") != nil {
		t.Fatal("a freshly mounted issuer was refused")
	}
	h.Advance(100 * time.Hour)
	if !clock.Now().Equal(h.Now()) {
		t.Fatal("Advance did not move the caller's clock")
	}
	if issue("injected") != nil {
		t.Fatal("an issuer using the injected clock did not follow Advance")
	}
	if issue("wall") == nil {
		t.Fatal("an issuer reading time.Now was judged against a clock it can follow")
	}
}

// Only Fatal is routed to this probe, run on its own goroutine like a test.
type fatalProbe struct {
	testing.TB
	mu  sync.Mutex
	msg string
}

func (p *fatalProbe) Fatal(args ...any) {
	p.mu.Lock()
	p.msg = fmt.Sprint(args...)
	p.mu.Unlock()
	runtime.Goexit()
}

func TestMalformedMountOptionsFailTheTest(t *testing.T) {
	clock := timeutil.NewFakeClock()
	start := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		options []credentialtest.Option
	}{
		{"zero option", []credentialtest.Option{{}}},
		{"nil clock", []credentialtest.Option{credentialtest.WithClock(nil)}},
		{"zero start time", []credentialtest.Option{credentialtest.WithStartTime(time.Time{})}},
		{"clock and start time", []credentialtest.Option{
			credentialtest.WithClock(clock), credentialtest.WithStartTime(start)}},
		{"start time and clock", []credentialtest.Option{
			credentialtest.WithStartTime(start), credentialtest.WithClock(clock)}},
		{"two start times", []credentialtest.Option{
			credentialtest.WithStartTime(start), credentialtest.WithStartTime(start)}},
		{"two clocks", []credentialtest.Option{credentialtest.WithClock(clock), credentialtest.WithClock(clock)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fatalProbe{TB: t}
			done := make(chan struct{})
			go func() {
				defer close(done)
				credentialtest.Mount(p, "images", apiSlots(), tc.options...)
			}()
			select {
			case <-done:
			case <-time.After(providerWatchdog):
				t.Fatal("Mount with malformed options neither returned nor failed")
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.msg == "" {
				t.Fatal("Mount accepted malformed options")
			}
		})
	}
}

// Only a hang guard; the verdict above is the recorded failure.
const providerWatchdog = 10 * time.Second

func mountMessage(t *testing.T, options ...credentialtest.Option) string {
	t.Helper()
	p := &fatalProbe{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		credentialtest.Mount(p, "images", apiSlots(), options...)
	}()
	select {
	case <-done:
	case <-time.After(providerWatchdog):
		t.Fatal("Mount with malformed options neither returned nor failed")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.msg
}

// WithClock takes only an initialised, frozen fake clock, and WithStartTime only an instant the clock
// holds exactly: each refusal names its problem at Mount instead of mounting something else.
func TestClockOptionsFailWithAClearMessage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		option credentialtest.Option
		phrase string
	}{
		{"instant clock", credentialtest.WithClock(timeutil.NewInstantFakeClock()), "initialised frozen clock"},
		{"zero-value clock", credentialtest.WithClock(&timeutil.FakeClock{}), "initialised frozen clock"},
		{"nil clock", credentialtest.WithClock(nil), "not nil"},
		{"start before the range", credentialtest.WithStartTime(time.Date(999, time.December, 31, 23, 0, 0, 0, time.UTC)),
			"supported years"},
		{"start after the range", credentialtest.WithStartTime(time.Date(9000, time.January, 1, 0, 0, 0, 0, time.UTC)),
			"supported years"},
		{"zero start time", credentialtest.WithStartTime(time.Time{}), "non-zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if msg := mountMessage(t, tc.option); !strings.Contains(msg, tc.phrase) {
				t.Fatalf("Mount did not refuse with %q: %q", tc.phrase, msg)
			}
		})
	}
	// A caller-owned frozen clock is accepted as it is, never replaced.
	owned := timeutil.NewFakeClock()
	h := credentialtest.Mount(t, "images", apiSlots(), credentialtest.WithClock(owned))
	if !h.Now().Equal(owned.Now()) {
		t.Fatal("the mount did not adopt the caller's frozen clock")
	}
}

// A start time is held exactly or refused: never a silent substitute for a far instant.
func TestStartTimeIsExactOrRefused(t *testing.T) {
	for _, start := range []time.Time{
		time.Date(1000, time.January, 1, 0, 0, 0, 0, time.UTC),
		time.Date(1850, time.June, 7, 8, 9, 10, 11, time.UTC),
		time.Date(2031, time.March, 4, 5, 6, 7, 8, time.FixedZone("offset", 5*3600)),
		time.Date(2650, time.January, 1, 0, 0, 0, 0, time.UTC),
		time.Date(8999, time.December, 31, 22, 0, 0, 0, time.UTC),
		time.Now(),
	} {
		h := credentialtest.Mount(t, "images", apiSlots(), credentialtest.WithStartTime(start))
		if !h.Now().Equal(start) {
			t.Fatalf("WithStartTime(%s) mounted a clock at %s", start, h.Now())
		}
		h.Advance(time.Hour)
		if !h.Now().Equal(start.Add(time.Hour)) {
			t.Fatal("a clock started at an explicit instant did not advance by exactly its argument")
		}
	}
}
