// Package instanceclock selects time for one credential transport before serving.
// Only the in-module harness can install a different clock; there is no global override.
package instanceclock

import "github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"

// Slot is embedded through a private alias. Its method is invisible outside this package.
type Slot struct{ clock timeutil.Clock }

func (s *Slot) credentialClock() *Slot { return s }

type instance interface{ credentialClock() *Slot }

// Set installs the clock on an unused transport. It must never race with serving or dialing.
func Set(p instance, clock timeutil.Clock) { p.credentialClock().clock = clock }

// Get returns exactly the production clock unless this instance has an override.
func Get(p instance) timeutil.Clock {
	if clock := p.credentialClock().clock; clock != nil {
		return clock
	}
	return timeutil.RealClock{}
}
