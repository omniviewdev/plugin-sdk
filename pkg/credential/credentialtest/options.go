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
	with       []protocol.Feature
	withSet    bool
	without    []protocol.Feature
	withoutSet bool
	err        string // The first problem found. Fixed text, never caller data.
}

// extensionFeatures are the features which refine a role. A Mount offers each of them, so the plugin is
// judged against a current host, unless WithoutFeatures withholds it or it is opt-in (see isOptIn).
var extensionFeatures = [...]protocol.Feature{protocol.FeatureTarget, protocol.FeatureAudience,
	protocol.FeatureParameters, protocol.FeatureLeaseInputs, protocol.FeatureAWSCredentials,
	protocol.FeaturePresentation, protocol.FeatureRevocationHandle}

// isOptIn reports whether a Mount offers an extension only when WithFeatures names it, because no released
// host offers it yet: a plugin is judged against the hosts it meets in the field unless a test asks for the host
// which is coming. The revocation handle changes what an issuer's own Revoke receives, which the SDK cannot hide
// from a plugin's tests, so a test chooses the host and does not inherit one.
func isOptIn(f protocol.Feature) bool { return f == protocol.FeatureRevocationHandle }

// WithFeatures mounts the scripted host as one which offers the named extensions which a Mount does not
// offer by default. There is one, credential.revocation-handle.v1. No released host offers it yet, so a
// Mount is the host a plugin meets in the field, which sends Revoke and Observe the issuer's private
// state, and a test names the feature to be the host which is coming, which sends the revocation handle
// instead and no state. An issuer reads its lease from one or the other, and the SDK cannot hide that
// difference from the issuer's own code: test a plugin which declares revocation on both hosts. Name
// extensions only: a role or an unknown feature fails the test at Mount, as does naming a feature which
// WithoutFeatures names too. Naming one which a Mount offers by default changes nothing. Supply it at
// most once.
func WithFeatures(features ...protocol.Feature) Option {
	return Option{apply: func(c *mountConfig) {
		if c.withSet {
			c.fail("credentialtest: WithFeatures was supplied more than once")
			return
		}
		c.withSet = true
		for _, f := range features {
			switch {
			case !slices.Contains(extensionFeatures[:], f):
				c.fail("credentialtest: WithFeatures names a feature which is not an extension")
				return
			case slices.Contains(c.without, f):
				c.fail("credentialtest: WithFeatures and WithoutFeatures name the same feature")
				return
			}
		}
		c.with = slices.Clone(features)
	}}
}

// WithoutFeatures mounts the scripted host as one which predates the named extensions: it does not
// offer them, so the pair does not negotiate them, the plugin sends nothing they add and a plugin whose
// declarations need one fails Mount. Name extensions only (target, audience, parameters, lease-inputs,
// aws-credentials, presentation, revocation-handle): a role or an unknown feature fails the test at
// Mount. Name the first six to mount a host which offers none of the extensions a Mount offers by
// default. A Mount does not offer revocation-handle by default (see WithFeatures), so naming it changes
// nothing but says, in the test, that this is the host which predates it; naming it in WithFeatures as
// well fails the test. A plugin which declares presentation still mounts without that feature, described
// to the host without it (see Harness.Declarations). Supply it at most once.
func WithoutFeatures(features ...protocol.Feature) Option {
	return Option{apply: func(c *mountConfig) {
		if c.withoutSet {
			c.fail("credentialtest: WithoutFeatures was supplied more than once")
			return
		}
		c.withoutSet = true
		for _, f := range features {
			switch {
			case !slices.Contains(extensionFeatures[:], f):
				c.fail("credentialtest: WithoutFeatures names a feature which is not an extension")
				return
			case slices.Contains(c.with, f):
				c.fail("credentialtest: WithFeatures and WithoutFeatures name the same feature")
				return
			}
		}
		c.without = slices.Clone(features)
	}}
}

// offered lists the extensions this mount offers the plugin: every one but those WithoutFeatures withholds
// and the opt-in ones which WithFeatures does not name. The two options name no feature in common.
func (c *mountConfig) offered() []protocol.Feature {
	var out []protocol.Feature
	for _, f := range extensionFeatures {
		if isOptIn(f) {
			if slices.Contains(c.with, f) {
				out = append(out, f)
			}
		} else if !slices.Contains(c.without, f) {
			out = append(out, f)
		}
	}
	return out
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
