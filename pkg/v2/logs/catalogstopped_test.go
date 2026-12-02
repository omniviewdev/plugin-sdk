package logsv2

import (
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// A resolver that closes its events while its session follows has given up: sources that come or
// go from then on are not seen, and nothing else says so. The summary does, so that a view can show
// that its list is no longer live.

func TestAResolverThatClosesItsEventsWhileTheSessionFollowsIsToldInTheSummary(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	if s := r.start(); s.Summary.CatalogStopped {
		t.Fatal("the catalog of a new session is stopped")
	}
	r.waitState("a", StateStreaming)
	r.waitEvent("the first summary", EventSummary, 1)

	close(r.events) // the resolver gives up
	r.pollUntil("the scheduler to see the end of the events", func() bool { return r.snapshot().Summary.CatalogStopped })

	// The summary event comes as the others do, in the window of one in every 250 ms.
	before := len(summaries(r))
	r.advance(SummaryInterval)
	r.waitEvent("a summary after the stop", EventSummary, before+1)
	if last := summaries(r)[before]; !last.CatalogStopped {
		t.Fatalf("the summary that followed the stop says the catalog goes on: %+v", last)
	}
	if r.state("a") != StateStreaming {
		t.Fatalf("the source that was streaming is %v", r.state("a"))
	}

	// The flag stays: a later summary of the session still says it.
	r.updateSelection(DefaultSelection(), 5)
	r.advance(SummaryInterval)
	r.waitEvent("a summary after the update", EventSummary, before+2)
	if last := summaries(r)[before+1]; !last.CatalogStopped || last.Limit != 5 {
		t.Fatalf("the later summary says %+v", last)
	}
}

// A resolver closes its events as its context ends, so the close of the events may be the first
// thing the scheduler sees of the end of the session. That is not a catalog that stopped. A
// session that does not follow asked for no events either.
func TestTheEventsOfAResolverThatClosedWithoutAStoppedCatalogAreNotReportedAsOne(t *testing.T) {
	t.Run("the session ended", func(t *testing.T) {
		r := newRig(t, []LogSource{src("a", 1)})
		s := r.start()
		r.waitState("a", StateStreaming)
		sched := r.sched()
		if err := sched.call(func() {
			sched.cancel(errSessionClosed)
			sched.handleEvent(SourceEvent{}, false)
		}); err != nil {
			t.Fatal(err)
		}
		r.waitEvent("the end", EventSessionEnded, 1)
		got, err := r.m.GetSession(r.pctx(), s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Summary.CatalogStopped {
			t.Fatal("the session that ended reports a catalog that stopped")
		}
		for _, summary := range summaries(r) {
			if summary.CatalogStopped {
				t.Fatal("a summary of the session that ended reports a catalog that stopped")
			}
		}
	})
	t.Run("the session does not follow", func(t *testing.T) {
		r := newRig(t, []LogSource{src("a", 1)})
		r.start(withFollow(false))
		r.waitState("a", StateStreaming)
		sched := r.sched()
		if err := sched.call(func() { sched.handleEvent(SourceEvent{}, false) }); err != nil {
			t.Fatal(err)
		}
		if r.snapshot().Summary.CatalogStopped {
			t.Fatal("a session that does not follow reports a catalog that stopped")
		}
	})
}

// The field is the next one of the summary and a plain bool: absent is false, which is what a
// plugin that does not say it means.
func TestTheSummaryCarriesTheStoppedCatalogOnTheWire(t *testing.T) {
	field := logsv2pb.File_proto_v2_logs_logs_proto.Messages().ByName("SessionSummary").Fields().ByName("catalog_stopped")
	if field == nil || field.Number() != 11 || field.Kind() != protoreflect.BoolKind || field.HasPresence() {
		t.Fatalf("the field is %v, want a plain bool with the number 11", field)
	}
	for _, stopped := range []bool{false, true} {
		if got := summaryFromProto(summaryToProto(Summary{CatalogStopped: stopped, Limit: 20})); got.CatalogStopped != stopped {
			t.Errorf("a summary with CatalogStopped %v came back as %v", stopped, got.CatalogStopped)
		}
	}
	if got := summaryFromProto(&logsv2pb.SessionSummary{Limit: 20}); got.CatalogStopped {
		t.Error("a summary that does not say reads as one with a stopped catalog")
	}
}
