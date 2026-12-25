package activity

import (
	"slices"

	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// RunKeeper is a Reporter that takes ActivityPresentation.Run out of every presentation before it records or passes
// one on: a run holds what a plugin wrote for a person's screen only. A host says so itself with this method, and no
// version of the SDK says it for the host. The runs sent to any other Reporter are dropped before it is called.
type RunKeeper interface {
	Reporter
	KeepsActivityRuns()
}

// HostFeatures are the features that a host names to a plugin when it binds reporter.
func HostFeatures(reporter Reporter) []string {
	if _, ok := reporter.(RunKeeper); !ok {
		return nil
	}
	return []string{string(resourcev2.FeatureActivityRun)}
}

// receiveRun is applied to a decoded request before it is validated: the run is as the host reads it, or left out for a
// host that keeps none.
func receiveRun(request any, keeps bool) {
	receive := func(p *resourcev2.ActivityPresentation) {
		if !keeps {
			p.Run = nil
		}
		*p = p.WithReceivedRun()
	}
	switch v := request.(type) {
	case *Spec:
		receive(&v.Presentation)
	case *BeginTaskRequest:
		receive(&v.Presentation)
	case *ReportTaskRequest:
		receive(&v.Presentation)
	case *FinishTaskRequest:
		if v.Presentation != nil {
			receive(v.Presentation)
		}
	case *AlertRequest:
		receive(&v.Presentation)
	}
}

// BindHost is Bind to a host that named what it reads.
func (b *Binding) BindHost(conn *grpc.ClientConn, features []string) error {
	if err := b.Bind(conn); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.runs = slices.Contains(features, string(resourcev2.FeatureActivityRun))
	return nil
}

func (b *Binding) sendsRuns() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.runs
}

// withRun is the request with the run of its presentation bounded, or left out for a host that would refuse the report.
func withRun(request any, sent bool) any {
	fit := resourcev2.ActivityPresentation.WithoutRun
	if sent {
		fit = resourcev2.ActivityPresentation.WithBoundedRun
	}
	switch v := request.(type) {
	case Spec:
		v.Presentation = fit(v.Presentation)
		return v
	case BeginTaskRequest:
		v.Presentation = fit(v.Presentation)
		return v
	case ReportTaskRequest:
		v.Presentation = fit(v.Presentation)
		return v
	case FinishTaskRequest:
		if v.Presentation != nil {
			v.Presentation = new(fit(*v.Presentation))
		}
		return v
	case AlertRequest:
		v.Presentation = fit(v.Presentation)
		return v
	}
	return request
}
