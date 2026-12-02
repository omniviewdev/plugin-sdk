package logsv2

import (
	"testing"
	"time"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func lineOf(n uint32, size int) LogLine { return LogLine{N: n, Content: make([]byte, size)} }

func TestABatchGoesWhenItHoldsOneHundredLines(t *testing.T) {
	var b batcher
	for i := 1; i < MaxBatchLines; i++ {
		if out := b.add(lineOf(1, 10), lineCredit(10), nil, epoch); len(out) != 0 {
			t.Fatalf("a batch went with %d lines", i)
		}
	}
	out := b.add(lineOf(1, 10), lineCredit(10), nil, epoch)
	if len(out) != 1 || len(out[0].batch.Lines) != MaxBatchLines {
		t.Fatalf("the hundredth line completed %d batches", len(out))
	}
	if _, ok := b.deadline(); ok {
		t.Fatal("a sent batch still has a deadline")
	}
	if _, ok := b.take(); ok {
		t.Fatal("nothing should be left to take")
	}
}

func TestABatchGoesBeforeALineThatWouldTakeItPastOneMebibyte(t *testing.T) {
	var b batcher
	const size = 400 << 10
	for i := range 2 {
		if out := b.add(lineOf(1, size), lineCredit(size), nil, epoch); len(out) != 0 {
			t.Fatalf("line %d completed a batch", i)
		}
	}
	out := b.add(lineOf(1, size), lineCredit(size), nil, epoch)
	if len(out) != 1 || len(out[0].batch.Lines) != 2 {
		t.Fatalf("the third line completed %d batches", len(out))
	}
	rest, ok := b.take()
	if !ok || len(rest.batch.Lines) != 1 {
		t.Fatalf("the third line did not start the next batch: %v %v", ok, rest)
	}
}

func TestAnOversizedLineTravelsAlone(t *testing.T) {
	var b batcher
	b.add(lineOf(1, 10), lineCredit(10), nil, epoch)
	out := b.add(lineOf(2, MaxBatchBytes), lineCredit(MaxBatchBytes), nil, epoch)
	if len(out) != 2 {
		t.Fatalf("the oversized line completed %d batches, want the one before it and itself", len(out))
	}
	if len(out[0].batch.Lines) != 1 || out[0].batch.Lines[0].N != 1 {
		t.Fatalf("the batch before the oversized line: %v", out[0].batch.Lines)
	}
	if len(out[1].batch.Lines) != 1 || out[1].batch.Lines[0].N != 2 {
		t.Fatalf("the oversized line did not travel alone: %v", out[1].batch.Lines)
	}
	if _, ok := b.take(); ok {
		t.Fatal("a batch is left after the oversized line")
	}
}

func TestABatchWaitsAtMostTwentyMillisecondsForItsFirstLine(t *testing.T) {
	var b batcher
	if _, ok := b.deadline(); ok {
		t.Fatal("an empty batcher has a deadline")
	}
	b.add(lineOf(1, 10), lineCredit(10), nil, epoch)
	b.add(lineOf(1, 10), lineCredit(10), nil, epoch.Add(15*time.Millisecond))
	at, ok := b.deadline()
	if !ok || !at.Equal(epoch.Add(BatchDelay)) {
		t.Fatalf("deadline %v %v, want %v", at, ok, epoch.Add(BatchDelay))
	}
	batch, ok := b.take()
	if !ok || len(batch.batch.Lines) != 2 {
		t.Fatalf("take: %v %v", ok, batch)
	}
	if _, ok := b.deadline(); ok {
		t.Fatal("a taken batch still has a deadline")
	}
}

func TestATableEntryTravelsWithTheBatchOfTheFirstLineThatUsesIt(t *testing.T) {
	var b batcher
	const size = 600 << 10
	b.add(lineOf(1, size), lineCredit(size), &SourceEntry{N: 1}, epoch)
	out := b.add(lineOf(2, size), lineCredit(size), &SourceEntry{N: 2}, epoch)
	if len(out) != 1 || len(out[0].batch.Sources) != 1 || out[0].batch.Sources[0].N != 1 {
		t.Fatalf("the completed batch carries the entries %v", out)
	}
	rest, ok := b.take()
	if !ok || len(rest.batch.Sources) != 1 || rest.batch.Sources[0].N != 2 {
		t.Fatalf("the next batch carries the entries %v", rest.batch.Sources)
	}
}

func TestABatchHoldsTheFlowCreditItsLinesBroughtAndAnUncreditedLineBringsNone(t *testing.T) {
	var b batcher
	b.add(lineOf(1, 10), lineCredit(10), nil, epoch)
	b.add(lineOf(1, 30), lineCredit(30), nil, epoch)
	b.add(lineOf(1, 50), 0, nil, epoch) // a line the scheduler wrote itself
	batch, _ := b.take()
	if want := lineCredit(10) + lineCredit(30); batch.credit != want {
		t.Fatalf("credit %d, want %d", batch.credit, want)
	}
}
