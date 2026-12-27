package eval

import (
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// Read is what a check reads of a subject through one of its bindings.
type Read struct {
	Name string
	// Binding is the declaration. It is the check's own: a caller does not change it.
	Binding check.Binding
	// Window is the window of the binding with a param read for its value, as BindingRequest has it. It is zero for a
	// binding with no window, and for one that has a Reason.
	Window time.Duration
	// Reason is why the binding cannot be read whatever the subject, which is the reason that an evaluation gives for
	// it, and empty when it can be asked for.
	Reason check.Reason
	// LinkOnly says that explains names the binding, and that no expression reads it, no fix runs on it and no
	// other binding is of it. It is no part of a verdict: an evaluation does not ask for it, and a host reads it
	// only to link findings.
	LinkOnly bool
}

// Reads returns what the check reads with the params, from BindParams, or the zero Params for the defaults, in the
// order of the names of its bindings. Params that were bound for another check are no values of this one, and every
// read then has the reason invalid, as an evaluation with them is refused.
func (c *Check) Reads(params Params) []Read {
	values, foreign := params.values, false
	switch params.check {
	case nil:
		values = c.params.defaults
	case c:
	default:
		foreign = true
	}
	out := make([]Read, len(c.bindings))
	for i := range c.bindings {
		declared := &c.bindings[i]
		out[i] = Read{Name: declared.name, Binding: declared.declaration, LinkOnly: declared.linkOnly}
		if foreign {
			out[i].Reason = invalidBinding().reason
			continue
		}
		window, fail := windowOf(declared, values)
		if fail.failed() {
			out[i].Reason = fail.reason
			continue
		}
		out[i].Window = window
	}
	return out
}
