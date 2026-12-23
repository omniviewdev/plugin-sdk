package logs

import (
	"slices"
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
	// permits bound the resolvers that run at once across the service: a permit is held until the resolver really
	// returns, so a resolver that is stuck is never more than a permit, however many calls were cancelled over it.
	permits chan struct{}
	// dropped counts the sources that were left out of a catalog or a read: beyond a bound of their description, past
	// the size of the catalog or of what is looked at, or refused by the scheduler.
	dropped atomic.Int64
}

// maxResolvers is how many resolvers of a service run at once.
const maxResolvers = 16

// Dropped is how many times the service has left a source out, over every session and every read of rows, for the
// provider's own account of it. A session's summary counts its own sources: see signals.Summary.Dropped.
func (l *Service) Dropped() int64 { return l.dropped.Load() }

var _ signals.Streamer = (*Service)(nil)

// Controls are the dimensions and the options of the logs of a type of resource.
// The provider puts them in the Dimensions and Options of the descriptor of its logs signal. Both are copies, and both
// are nil for a type that was not registered.
//
// They are of one type, and a descriptor applies to every type of its targets: types whose controls differ need a
// descriptor each, with targets of their own and either ids or sources (ProviderID) of their own, because a catalog
// holds one descriptor of an id and a source.
func (l *Service) Controls(resourceType string) ([]signals.Dimension, []signals.LogOption) {
	res, registered := l.resources[resourceType]
	if !registered {
		return nil, nil
	}
	var dimensions []signals.Dimension
	for _, d := range res.Dimensions {
		dimensions = append(dimensions, signals.Dimension{Key: d.Key, Label: d.Label})
	}
	return dimensions, slices.Clone(res.Options)
}

// NewService makes the logs of a provider, or refuses a registration that cannot work (ErrBadOptions).
func NewService(opts ProviderOptions) (*Service, error) {
	if err := validateOptions(&opts); err != nil {
		return nil, err
	}
	l := &Service{
		resources: opts.Resources, kinds: opts.Kinds, clock: opts.Clock, permits: make(chan struct{}, maxResolvers),
	}
	if l.clock == nil {
		l.clock = RealClock{}
	}
	return l, nil
}
