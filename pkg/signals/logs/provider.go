package logs

import (
	"sync/atomic"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// Service serves the logs of the resources that a provider registered: live sessions (it is a signals.Streamer) and the
// read of rows (Query). It is made from the resolvers and the kinds that a provider gives, and holds nothing of any
// session: every session has its own scheduler, catalog and goroutines, and Close ends them.
type Service struct {
	resources map[string]Resource
	kinds     map[string]Kind
	clock     Clock
	// scheduled is how many goroutines of sessions run, which a test reads.
	scheduled atomic.Int32
}

var _ signals.Streamer = (*Service)(nil)

// NewService makes the logs of a provider, or refuses a registration that cannot work (ErrBadOptions).
func NewService(opts ProviderOptions) (*Service, error) {
	if err := validateOptions(&opts); err != nil {
		return nil, err
	}
	l := &Service{resources: opts.Resources, kinds: opts.Kinds, clock: opts.Clock}
	if l.clock == nil {
		l.clock = RealClock{}
	}
	return l, nil
}
