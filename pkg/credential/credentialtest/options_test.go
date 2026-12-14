package credentialtest //nolint:testpackage // Apply an option to a config without mounting a pair.

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// A clock is frozen, or it is not, whatever the resolution of the wall clock. Inside a synctest bubble the
// wall clock stands still between reads, which is what a clock too coarse for a read-comparing check would
// look like: an instant clock, which follows the wall clock, must still be refused, and a frozen one still
// accepted.
func TestWithClockDoesNotDependOnTheResolutionOfTheWallClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if first, second := time.Now(), time.Now(); !first.Equal(second) {
			t.Fatal("the bubble's wall clock moved between two reads, so it cannot stand in for a coarse clock")
		}
		for name, clock := range map[string]*timeutil.FakeClock{
			"instant clock":    timeutil.NewInstantFakeClock(),
			"zero-value clock": {},
		} {
			var cfg mountConfig
			WithClock(clock).apply(&cfg)
			if !strings.Contains(cfg.err, "frozen") || cfg.clock != nil {
				t.Fatalf("%s: a clock which follows the wall clock was accepted (error %q)", name, cfg.err)
			}
		}

		frozen := timeutil.NewFakeClock()
		var cfg mountConfig
		WithClock(frozen).apply(&cfg)
		if cfg.err != "" || cfg.clock != frozen {
			t.Fatalf("a frozen clock was refused: %q", cfg.err)
		}
		frozen.Advance(time.Hour) // A frozen clock which has moved is still frozen.
		cfg = mountConfig{}
		WithClock(frozen).apply(&cfg)
		if cfg.err != "" || cfg.clock != frozen {
			t.Fatalf("a frozen clock which had been advanced was refused: %q", cfg.err)
		}
	})
}

// A Mount offers every extension but the opt-in ones, and WithFeatures is how a test offers those: the host a
// plugin is judged against is the one it meets in the field unless a test chooses the one which is coming. The
// two options describe one set of extensions, so they may not contradict each other, whichever comes first.
func TestWhichExtensionsAMountOffers(t *testing.T) {
	handle := protocol.FeatureRevocationHandle
	defaults := []protocol.Feature{protocol.FeatureTarget, protocol.FeatureAudience, protocol.FeatureParameters,
		protocol.FeatureLeaseInputs, protocol.FeatureAWSCredentials, protocol.FeaturePresentation}
	for _, tc := range []struct {
		name    string
		options []Option
		offered []protocol.Feature
		err     string // A fragment of the failure; empty when the options are admitted.
	}{
		{"no option", nil, defaults, ""},
		{"the opt-in feature asked for", []Option{WithFeatures(handle)}, append(slices.Clone(defaults), handle), ""},
		{"the opt-in feature withheld", []Option{WithoutFeatures(handle)}, defaults, ""},
		{"a default feature asked for", []Option{WithFeatures(protocol.FeatureTarget)}, defaults, ""},
		{"a default feature withheld", []Option{WithoutFeatures(protocol.FeatureTarget)}, defaults[1:], ""},
		{"a default withheld and the opt-in asked for",
			[]Option{WithoutFeatures(protocol.FeatureTarget), WithFeatures(handle)},
			append(slices.Clone(defaults[1:]), handle), ""},
		{"asked for, then withheld", []Option{WithFeatures(handle), WithoutFeatures(handle)}, nil, "name the same feature"},
		{"withheld, then asked for", []Option{WithoutFeatures(handle), WithFeatures(handle)}, nil, "name the same feature"},
		{"asked for twice", []Option{WithFeatures(handle), WithFeatures(handle)}, nil, "more than once"},
		{"a role", []Option{WithFeatures(protocol.FeatureIssuers)}, nil, "not an extension"},
		{"an unknown feature", []Option{WithFeatures("credential.nonsense.v1")}, nil, "not an extension"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg mountConfig
			for _, o := range tc.options {
				o.apply(&cfg)
			}
			if tc.err != "" {
				if !strings.Contains(cfg.err, tc.err) {
					t.Fatalf("the options were admitted or failed otherwise: %q", cfg.err)
				}
				return
			}
			if cfg.err != "" {
				t.Fatalf("the options were refused: %q", cfg.err)
			}
			if got := cfg.offered(); !slices.Equal(got, tc.offered) {
				t.Fatalf("the mount offers %v, want %v", got, tc.offered)
			}
		})
	}
}
