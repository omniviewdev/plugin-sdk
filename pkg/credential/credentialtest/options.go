package credentialtest

import (
	"slices"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// Option adjusts one Mount. Supply each kind at most once. A malformed or conflicting option
// fails the test at Mount with a message naming the problem. The zero Option is invalid.
type Option struct{ apply func(*mountConfig) }

type mountConfig struct {
	clock      *timeutil.FakeClock
	start      time.Time
	startSet   bool
	without    []protocol.Feature
	withoutSet bool
	err        string // The first problem found. Fixed text, never caller data.
}

// extensionFeatures are the features which refine a role: a Mount offers all of them unless
// WithoutFeatures withholds some, so the plugin is judged against a current host by default.
var extensionFeatures = [...]protocol.Feature{protocol.FeatureTarget, protocol.FeatureAudience,
	protocol.FeatureParameters, protocol.FeatureLeaseInputs, protocol.FeatureAWSCredentials,
	protocol.FeaturePresentation}

// WithoutFeatures mounts the scripted host as one which predates the named extensions: it does not
// offer them, so the pair does not negotiate them, the plugin sends nothing they add and a plugin whose
// declarations need one fails Mount. Name extensions only (target, audience, parameters, lease-inputs,
// aws-credentials, presentation): a role or an unknown feature fails the test at Mount. Name all six to
// mount a host which offers none of them. A plugin which declares presentation still mounts without that
// feature, described to the host without it (see Harness.Declarations). Supply it at most once.
func WithoutFeatures(features ...protocol.Feature) Option {
	return Option{apply: func(c *mountConfig) {
		if c.withoutSet {
			c.fail("credentialtest: WithoutFeatures was supplied more than once")
			return
		}
		c.withoutSet = true
		for _, f := range features {
			if !slices.Contains(extensionFeatures[:], f) {
				c.fail("credentialtest: WithoutFeatures names a feature which is not an extension")
				return
			}
		}
		c.without = slices.Clone(features)
	}}
}

func (c *mountConfig) fail(msg string) {
	if c.err == "" {
		c.err = msg
	}
}

// The mounted clock accepts instants from minYear through maxYear-1 (UTC). The range is far wider
// than any credential lifetime. It keeps the clock exact: the fake clock moves by at most about
// 292 years per step, a start reached in several steps is verified, never approximated, and the
// peers' certificates stay encodable.
const (
	minYear       = 1000
	maxYear       = 9000
	maxClockSteps = 32 // 32 steps of about 292 years cover the whole supported range.
)

func supported(at time.Time) bool {
	year := at.UTC().Year()
	return year >= minYear && year < maxYear
}

// frozen reports whether clock is a frozen fake clock rather than one that follows the wall clock
// (timeutil.NewInstantFakeClock, or a zero-value FakeClock). It decides by how the clock's instant is
// made, never by watching it move, because watching depends on how finely the wall clock ticks. A frozen
// clock's instants are built from a UTC date: they carry no monotonic reading and are in UTC. The other
// kinds hand out time.Now, which carries a monotonic reading and is in the local zone. Either sign is
// enough to refuse a clock, so neither a platform nor a time zone can make the two kinds look alike.
func frozen(clock *timeutil.FakeClock) bool {
	at := clock.Now()
	// Round(0) strips a monotonic reading and nothing else. == is deliberate: Equal ignores that reading.
	return at == at.Round(0) && at.Location() == time.UTC //nolint:staticcheck // QF1009: Equal would hide the reading.
}

// WithClock mounts both peers on clock instead of a clock the harness owns. Give the same clock to
// an issuer under test so its expiry calculations follow Harness.Advance. The clock must be an
// initialised, frozen fake clock (timeutil.NewFakeClock) reading an instant in years 1000 through
// 8999 (UTC), as WithStartTime requires: a nil, zero-value or instant (timeutil.NewInstantFakeClock)
// clock follows the wall clock, so Mount fails the test instead of accepting it. Move the clock only
// through Harness.Advance: replacements and expiries scripted for the new time run only there, and
// time must never move backwards. The mount does not take ownership of the clock, and one clock must
// not be shared by two mounts (each Advance would move the other's time). WithClock cannot be
// combined with WithStartTime.
func WithClock(clock *timeutil.FakeClock) Option {
	return Option{func(c *mountConfig) {
		switch {
		case clock == nil:
			c.fail("credentialtest: WithClock needs a clock, not nil")
		case c.clock != nil:
			c.fail("credentialtest: WithClock was given twice")
		case c.startSet:
			c.fail("credentialtest: WithClock and WithStartTime cannot be combined")
		case !frozen(clock):
			c.fail("credentialtest: WithClock needs an initialised frozen clock (timeutil.NewFakeClock); " +
				"a zero-value or instant clock follows the wall clock")
		case !supported(clock.Now()):
			c.fail("credentialtest: WithClock reads an instant outside the supported years 1000 through 8999")
		default:
			c.clock = clock
		}
	}}
}

// WithStartTime starts the harness-owned clock at exactly the given instant instead of the
// wall-clock instant of Mount. The clock stays frozen there until Advance. It accepts years 1000
// through 8999 (UTC); Mount fails the test for any other instant, including the zero time, rather
// than starting somewhere else. It cannot be combined with WithClock.
func WithStartTime(at time.Time) Option {
	return Option{func(c *mountConfig) {
		switch {
		case at.IsZero():
			c.fail("credentialtest: WithStartTime needs a non-zero time")
		case !supported(at):
			c.fail("credentialtest: WithStartTime is outside the supported years 1000 through 8999")
		case c.startSet:
			c.fail("credentialtest: WithStartTime was given twice")
		case c.clock != nil:
			c.fail("credentialtest: WithClock and WithStartTime cannot be combined")
		default:
			c.start, c.startSet = at, true
		}
	}}
}

// frozenClock returns the caller's clock, or a new frozen one started at exactly the requested
// instant (the wall-clock instant of the call by default). It reports false only if the instant
// could not be reached exactly, which the supported range rules out.
func (c *mountConfig) frozenClock() (*timeutil.FakeClock, bool) {
	if c.clock != nil {
		return c.clock, true
	}
	start := c.start
	if !c.startSet {
		start = time.Now()
	}
	clock := timeutil.NewFakeClock() // Anchored at a fixed date; move it to the requested instant.
	for range maxClockSteps {
		step := start.Sub(clock.Now()) // Saturates beyond about 292 years; the next step continues.
		if step == 0 {
			break
		}
		clock.Advance(step)
	}
	return clock, clock.Now().Equal(start)
}
