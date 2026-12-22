package signalstest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const (
	// probeDeadline is the deadline of the read that the kit holds past it.
	probeDeadline = 2 * time.Second
	// grace is how long past its deadline, on the clock of the bubble, a held call has to answer.
	grace = time.Second
)

// patience is how long, in real time, the kit waits for a call to return before it asks it to stop, and then again
// before it gives the call up. It decides nothing for a provider that returns: a call that returns is judged on what it
// answered. A provider whose loop never looks at its context cannot be stopped, and cannot be told from a slow one by
// anything but a wait, so this one wait is the kit's only use of the clock outside a bubble.
//
//nolint:gochecknoglobals // export_test.go shortens it, to test a call that never returns.
var patience = 30 * time.Second

// inBubble runs f in a bubble of testing/synctest, where time is the bubble's and stands still while any goroutine can
// go on. f reports through the report and not through t, so the subtest of the bubble passes.
func inBubble(t *testing.T, f func()) {
	t.Helper()
	synctest.Test(t, func(*testing.T) { f() })
}

// isEnd reports whether an error is that of a session that has ended or of a context that has: the transport's answer
// to a provider that sends late, which is not a fault of the provider.
func isEnd(err error) bool {
	return errors.Is(err, signals.ErrSessionEnded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// streamRule reports whether an error is a refusal of the stream by the transport.
func streamRule(err error) bool {
	var refusal *signals.Error
	return errors.As(err, &refusal) && refusal.Rule == signals.RuleStream
}

// deadline holds the source of the provider and asks a numeric signal past its deadline, in a bubble, so that the
// deadline passes on the clock of the bubble and nothing sleeps. A provider that honours the deadline answers with the
// frames that it has, and the status failed for the pairs that it has not: it neither waits for the source nor fails
// the call. The kit gives it a second of grace on the bubble's clock.
func (c *checker) deadline(t *testing.T, over string, provider func() (signals.Provider, func())) {
	inBubble(t, func() {
		p, done := provider()
		defer done()
		q := &queries{reporter: c.report.at(over), fx: c.fx, p: p}
		ctx := context.Background()
		if !q.describe(ctx) {
			return
		}
		numeric := q.backed(q.covered(signals.KindNumeric))
		if len(numeric) == 0 {
			return
		}
		asked := ids(numeric)
		request := c.fx.request(asked, signals.ReadWindow{Current: &signals.CurrentRead{At: c.fx.At}})
		request.Deadline = probeDeadline
		release := c.fx.Hold()
		defer release()

		type result struct {
			response signals.QueryResponse
			err      error
		}
		answered := make(chan result, 1)
		go func() {
			callCtx := ctx
			if over == inProcess { // what the glue does with the deadline of a request, which a call in the process has not
				var cancel context.CancelFunc
				callCtx, cancel = context.WithTimeout(ctx, request.Deadline)
				defer cancel()
			}
			response, err := p.Query(callCtx, request)
			answered <- result{response, err}
		}()
		wait, cancel := context.WithTimeout(ctx, request.Deadline+grace)
		<-wait.Done()
		cancel()
		select {
		case r := <-answered:
			c.held(q, r.response, r.err, numeric, asked)
		default:
			q.add(RuleDeadline, "Query did not return after its deadline, with its source held")
		}
	})
}

// backed returns the signals that the fixtures hold a value of, which are the ones that a provider answers from its
// source, in a request that is within what a request may hold. With none, it returns the signals as they are.
func (q *queries) backed(ds []signals.Descriptor) []signals.Descriptor {
	out := slices.DeleteFunc(slices.Clone(ds), func(d signals.Descriptor) bool {
		return !slices.ContainsFunc(q.fx.Numbers, func(n Number) bool { return n.Signal == d.ID })
	})
	if len(out) == 0 {
		out = ds
	}
	return out[:min(len(out), signals.MaxSignals)]
}

// held checks the answer of a call whose source was held: a value or the status failed for each pair.
func (c *checker) held(
	q *queries, response signals.QueryResponse, err error, numeric []signals.Descriptor, asked []string,
) {
	if err != nil {
		q.add(RuleDeadline, "Query failed at its deadline, where it is due to answer with failed: the host reads it as %s",
			kindOf(err))
		return
	}
	if !q.valid(response) {
		return
	}
	got := q.read(response, asked, signals.KindNumeric)
	q.pairsAnswered(numeric, got, signals.KindNumeric)
	for _, as := range got.pairs {
		for _, a := range as {
			if a.status != signals.StatusOK && a.status != signals.StatusFailed {
				q.add(RuleDeadline, "a pair is answered %s where its source was held, which is failed", a.status)
			}
		}
	}
	for _, status := range got.statuses {
		if status != signals.StatusFailed {
			q.add(RuleDeadline, "a frame says %s where the source was held, which is failed", status)
		}
	}
}
