package author_test

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Only AssertCalls is routed to this probe. Forward other test failures normally.
type assertionProbe struct {
	testing.TB
	capture bool
	text    string
}

func (p *assertionProbe) Errorf(format string, args ...any) {
	if p.capture {
		p.text = fmt.Sprintf(format, args...)
		return
	}
	p.TB.Errorf(format, args...)
}

func TestHarnessRedactsScriptsAndBadExpectations(t *testing.T) {
	const secret = "test-private-expectation"
	p := &assertionProbe{TB: t}
	h := credentialtest.Mount(p, "images", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := h.Bind(ctx, map[string][]credential.Lease{"api": {token(secret)}}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	h.Target(http.StatusOK).ServeHTTP(httptest.NewRecorder(), request)
	p.capture = true
	h.AssertCalls(credentialtest.Call{Method: secret, Slot: secret})
	p.capture = false
	if !strings.Contains(p.text, "index 0") || strings.Contains(p.text, secret) {
		t.Fatal("assertion did not report a useful redacted difference")
	}
	encoded, err := json.Marshal(h)
	if err != nil || string(encoded) != `"[REDACTED]"` || fmt.Sprintf("%#v", h) != "[REDACTED]" {
		t.Fatal("formatted or JSON harness value was not redacted")
	}
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("rendering", "fixture", h)
	if strings.Contains(logs.String(), secret) || !strings.Contains(logs.String(), "[REDACTED]") {
		t.Fatal("structured harness rendering was not redacted")
	}
	var data bytes.Buffer
	if gob.NewEncoder(&data).Encode(h) == nil || bytes.Contains(data.Bytes(), []byte(secret)) {
		t.Fatal("gob exported protected harness state")
	}
}

func TestMountsDoNotShareClockOrMaterial(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Far apart, so a clock shared between the mounts could not be mistaken for two.
	starts := []time.Time{
		time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC),
		time.Date(2071, time.June, 8, 9, 10, 11, 0, time.UTC),
	}
	mounts := make([]*credentialtest.Harness, len(starts))
	for i, start := range starts {
		mounts[i] = credentialtest.Mount(t, "images", credential.PluginOpts{
			Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}},
		}, credentialtest.WithStartTime(start))
		lease := token([]string{"one", "two"}[i])
		lease.Expiry = credential.Until(start.Add(time.Hour))
		if err := mounts[i].Bind(ctx, map[string][]credential.Lease{"api": {lease}}); err != nil {
			t.Fatal(err)
		}
	}
	first, second := mounts[0], mounts[1]
	s1 := startSource(ctx, t, first, "api")
	s2 := startSource(ctx, t, second, "api")
	if !first.Now().Equal(starts[0]) || !second.Now().Equal(starts[1]) {
		t.Fatal("a mount did not keep the clock it was given")
	}
	first.Advance(time.Hour)
	if !first.Now().Equal(starts[0].Add(time.Hour)) || !second.Now().Equal(starts[1]) {
		t.Fatal("advancing one mount moved the other's clock")
	}
	if _, err := s1.Get(ctx); err == nil {
		t.Fatal("advancing first mount did not expire its lease")
	}
	expectToken(ctx, t, s2, "two", 1)
	first.Retire()
	expectToken(ctx, t, s2, "two", 1)
}

// A typo in a method name used to compare against nothing and pass vacuously.
func TestCountAndAssertCallsRejectAnUnknownMethodLoudly(t *testing.T) {
	const typo = "Invaldate"
	p := &assertionProbe{TB: t}
	h := credentialtest.Mount(p, "images", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}},
	})
	p.capture = true
	counts := []int{h.Count(credentialtest.Call{Method: typo}), h.Count(credentialtest.Call{})}
	countText := p.text
	p.text = ""
	h.AssertCalls(credentialtest.Call{Method: typo})
	assertText := p.text
	p.text = ""
	known := h.Count(credentialtest.Call{Method: credentialtest.MethodInvalidate, Slot: "api"})
	p.capture = false
	if counts[0] != 0 || counts[1] != 0 || !strings.Contains(countText, "unknown call method") ||
		strings.Contains(countText, typo) {
		t.Fatal("Count did not refuse an unknown method without echoing it")
	}
	if !strings.Contains(assertText, "index 0") || !strings.Contains(assertText, "unknown method") ||
		strings.Contains(assertText, typo) {
		t.Fatal("AssertCalls did not refuse an unknown method at its index without echoing it")
	}
	if known != 0 || p.text != "" {
		t.Fatal("a recognized method name was refused")
	}
}

func TestStartPreservesCredentialClassesNotAuthorProse(t *testing.T) {
	const secret = "private-native-hook-canary"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := bearerConsumer(t, "api")
	for _, tc := range []struct {
		native error
		code   string
	}{
		{credential.ErrInteractionRequired, "UNAUTHORIZED"},
		{credential.ErrAccessRequired, "FORBIDDEN"},
		{resourcev2.NewError(secret, secret), "INTERNAL"},
	} {
		if err := h.Bind(ctx, nil); err != nil {
			t.Fatal("could not bind profile")
		}
		err := h.Start(ctx, func(context.Context) (func(), error) { return nil, tc.native })
		if err == nil || resourcev2.ErrorCode(err) != tc.code || strings.Contains(err.Error(), secret) {
			t.Fatalf("expected only resource class %s from startup", tc.code)
		}
	}
}
