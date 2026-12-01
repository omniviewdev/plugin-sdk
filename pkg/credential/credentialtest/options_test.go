package credentialtest //nolint:testpackage // Apply an option to a config without mounting a pair.

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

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
