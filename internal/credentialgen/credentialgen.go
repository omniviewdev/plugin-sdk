// Package credentialgen is the module-internal seam between the managed resource
// controller and the SDK's credential capability. It lets the credential package
// attach sources to native client generations without exporting a hook that a
// plugin author could implement, install, uninstall or call. Code outside this
// module cannot import the package, name its types or reach its unexported
// methods, so the seam stays out of the author-facing API.
package credentialgen

import (
	"context"
	"time"
)

// Publisher runs publish under the controller's registry lock when id is still a
// configured, unchanged connection of an open controller. It reports whether
// publish ran. publish must only update local state.
type Publisher = func(id string, publish func()) bool

// Provider supplies per-generation credential sources. Snapshot and retirement
// run under the registry lock: they must only access local state, never call the
// host, run a native callback or reenter the controller.
type Provider interface {
	// Snapshot the binding at generation creation. Decorate the acquisition
	// context later, with the initiating caller's deadline (zero if absent).
	SnapshotCredentialSources(ctx context.Context, id string) func(context.Context, time.Time) context.Context
	// Retire sources when their configured profile changes or disappears.
	RetireCredentialSources(id string)
	// Map credential failures leaving native hooks to reviewed resource classes.
	CredentialStartError(err error) error
}

// Binder is a controller package's static binder: a zero-size type whose method
// reaches that package's unexported bind function for host, the controller the
// slot was installed with. It installs provider and returns the Publisher that
// shares the controller's registry lock. A nil provider uninstalls. It returns
// nil when the controller manages no clients and so installs no hook.
type Binder interface {
	BindCredentials(host any, provider Provider) Publisher
}

// Slot is embedded through a private alias in a controller. The type argument
// selects the binder at compile time, so installing it allocates nothing and
// the package holds no state. Its methods are unexported, so embedding exposes
// nothing outside this package.
type Slot[B Binder] struct{ host any }

func (s *Slot[B]) bindCredentials(provider Provider) Publisher {
	if s.host == nil {
		return nil
	}
	var binder B
	return binder.BindCredentials(s.host, provider)
}

type hostSlot interface{ bindCredentials(Provider) Publisher }

// Install records host, the controller that embeds s. Call it once, during
// construction.
func Install[B Binder](s *Slot[B], host any) { s.host = host }

// Bind installs provider on h, or uninstalls the current one when provider is
// nil. It returns nil when h is not a controller or installs no hook.
func Bind(h any, provider Provider) Publisher {
	slot, ok := h.(hostSlot)
	if !ok {
		return nil
	}
	return slot.bindCredentials(provider)
}

// SourceBinder is the consumer package's static binder: a zero-size type whose
// method reaches that package's unexported registration wiring.
type SourceBinder interface {
	BindSources(consumer, provider any)
}

// Consumer is embedded through a private alias in the credential plugin to mark
// it as a consumer of sources. The type argument selects the binder at compile
// time, so a zero-value marker in a struct literal is already complete and the
// package holds no state. Its method is unexported.
type Consumer[B SourceBinder] struct{}

func (*Consumer[B]) bindSources(consumer, provider any) {
	var binder B
	binder.BindSources(consumer, provider)
}

type sourceConsumer interface{ bindSources(consumer, provider any) }

// BindSources hands c, which may wrap an embedded consumer, to its binder with
// the controller provider, or with nil to detach it. A value that does not embed
// a Consumer is ignored.
func BindSources(c, provider any) {
	if k, ok := c.(sourceConsumer); ok {
		k.bindSources(c, provider)
	}
}
