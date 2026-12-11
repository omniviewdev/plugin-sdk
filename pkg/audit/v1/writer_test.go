package audit

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func readFixture() (*QueryRequest, *Evidence, *Coverage) {
	w := &Window{From: timestamppb.New(time.Unix(10, 0)), To: timestamppb.New(time.Unix(20, 0))}
	ref := &ResourceRef{Provider: "build", Authority: "registry", Type: "artifact", Scope: "sandbox", Id: "item", Incarnation: "digest"}
	r := &QueryRequest{Major: Major, SourceId: "records", ProfileId: "demo", ProfileRevision: "r1", Limit: 10,
		Scope: &Scope{Authority: "registry", Types: []string{"artifact"}, Scopes: []string{"sandbox"}}, Window: w,
		Selector: &QueryRequest_Resource{Resource: ref}}
	e := &Evidence{Key: "a", Time: timestamppb.New(time.Unix(11, 0)), TimePrecision: TimePrecision_SECOND,
		Stage: "receipt", Action: "publish", Phase: Phase_COMPLETION, Outcome: Outcome_SUCCEEDED, Target: proto.CloneOf(ref),
		Match: MatchPrecision_INCARNATION, Locator: &Locator{Kind: "receipt", Ref: "one"}}
	return r, e, &Coverage{Requested: w, Attested: []*Window{w}}
}

func TestAuditWriterAdmitsWholePageAndFreezesBorrowedRows(t *testing.T) {
	r, row, coverage := readFixture()
	after := bytes.Repeat([]byte{1}, 129)
	want := &Page{SourceId: r.SourceId, ProfileId: r.ProfileId, ProfileRevision: r.ProfileRevision,
		SnapshotId: "snapshot", Rows: []*Evidence{proto.CloneOf(row)}, Continuation: bytes.Clone(after), Coverage: proto.CloneOf(coverage)}
	size := proto.Size(want)
	for _, budget := range []int{size - 1, size, size + 1} {
		w := &PageWriter{ctx: t.Context(), request: r, budget: budget}
		if err := w.Begin("snapshot", coverage); err != nil {
			t.Fatal(err)
		}
		if accepted := w.Add(row, Resume(after)); accepted != (budget >= size) {
			t.Fatalf("budget %d, actual message %d: accepted %v", budget, size, accepted)
		}
		p, err := w.result()
		if budget < size {
			if p != nil || !errors.Is(err, ErrResourceLimit) {
				t.Fatalf("first-row overflow returned a usable page or wrong status: %v %v", p != nil, err)
			}
			continue
		}
		if err != nil || !proto.Equal(want, p) {
			t.Fatal("exact page changed or did not return")
		}
		row.Target.Id, after[0], coverage.Attested[0].From.Seconds = "changed", 9, 12
		if !proto.Equal(want, p) {
			t.Fatal("accepted page aliased borrowed provider input")
		}
		row.Target.Id, after[0], coverage.Attested[0].From.Seconds = "item", 1, 10
	}
}

func TestAuditWriterCapKeepsExactPositionOrReportsGap(t *testing.T) {
	for _, tc := range []struct {
		name     string
		position Position
		cursor   []byte
	}{
		{"resumable", Resume([]byte("after-a")), []byte("after-a")},
		{"unresumable", Unresumable(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, row, coverage := readFixture()
			r.Limit = 1
			w := &PageWriter{ctx: t.Context(), request: r, budget: MaxPageBytes}
			if err := w.Begin("snapshot", coverage); err != nil || !w.Add(row, tc.position) {
				t.Fatalf("first row failed: %v", err)
			}
			row.Key = "b" // Same timestamp: increasing keys break ties.
			if w.Add(row, End()) {
				t.Fatal("accepted a second row beyond the limit")
			}
			w.Finish() // Cannot turn a cap into EOF.
			p, err := w.result()
			if err != nil || len(p.Rows) != 1 || p.Rows[0].Key != "a" || !bytes.Equal(p.Continuation, tc.cursor) {
				t.Fatal("limit skipped a row or published the rejected position")
			}
			if tc.cursor == nil && (len(p.Coverage.Attested) != 0 || len(p.Coverage.Gaps) != 1 || p.Coverage.Gaps[0].Reason != GapReason_QUERY_BUDGET) {
				t.Fatal("unresumable truncation falsely attested complete coverage")
			}
		})
	}
}

func TestAuditPageRejectsWrongPredicateAndSnapshot(t *testing.T) {
	r, row, c := readFixture()
	r.SnapshotId, r.Continuation = "snapshot", []byte("before")
	w := &PageWriter{ctx: t.Context(), request: r, budget: MaxPageBytes}
	if err := w.Begin("other", c); !errors.Is(err, ErrResetRequired) {
		t.Fatalf("changed snapshot returned %v", err)
	}
	w = &PageWriter{ctx: t.Context(), request: r, budget: MaxPageBytes}
	if err := w.Begin("snapshot", c); err != nil || !w.Add(row, End()) {
		t.Fatalf("valid page failed: %v", err)
	}
	p, err := w.result()
	if err != nil || ValidatePage(r, p) != nil {
		t.Fatalf("valid page rejected: %v", err)
	}
	p.Rows[0].Target.Scope = "foreign"
	if err = ValidatePage(r, p); !errors.Is(err, ErrInvalidEvidence) {
		t.Fatalf("foreign scope returned %v", err)
	}
	p.Rows[0].Target.Scope = "sandbox"
	p.Rows[0].Time = r.Window.To
	if err = ValidatePage(r, p); !errors.Is(err, ErrInvalidEvidence) {
		t.Fatalf("exclusive upper bound returned %v", err)
	}
}

func TestAuditWriterAdvancesEmptyWithoutDeclaringEOF(t *testing.T) {
	r, _, c := readFixture()
	w := &PageWriter{ctx: t.Context(), request: r, budget: MaxPageBytes}
	if err := w.Begin("snapshot", c); err != nil {
		t.Fatal(err)
	}
	for i := byte(1); i <= 32; i++ {
		if !w.AdvanceEmpty([]byte{i}) {
			t.Fatalf("lost empty progress at position %d", i)
		}
	}
	if w.AdvanceEmpty([]byte{33}) {
		t.Fatal("read beyond the empty advance budget")
	}
	w.Finish()
	p, err := w.result()
	if err != nil || len(p.Rows) != 0 || !bytes.Equal(p.Continuation, []byte{32}) {
		t.Fatal("empty progress was treated as EOF or skipped unseen input")
	}

	w = &PageWriter{ctx: t.Context(), request: r, budget: MaxPageBytes}
	if err = w.Begin("snapshot", c); err != nil {
		t.Fatal(err)
	}
	if !w.AdvanceEmpty([]byte{1}) || !w.AdvanceEmpty([]byte{2}) || w.AdvanceEmpty([]byte{1}) {
		t.Fatal("same-call empty cursor cycle was not refused")
	}
	if p, err = w.result(); p != nil || !errors.Is(err, ErrInvalidEvidence) {
		t.Fatal("cursor cycle produced a usable reply")
	}
}
