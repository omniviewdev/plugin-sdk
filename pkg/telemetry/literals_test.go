package telemetry_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
)

func TestLiteralSetDedupAndBounds(t *testing.T) {
	s := telemetry.NewLiteralSet()
	s.Add(telemetry.LiteralContext, "prod-eu")
	s.Add(telemetry.LiteralContext, " prod-eu ")
	s.Add(telemetry.LiteralServer, "prod-eu") // same value, other kind: kept
	s.Add(telemetry.LiteralOther, "")
	s.Add(telemetry.LiteralOther, "   ")
	got, truncated := s.Snapshot()
	if len(got) != 2 || truncated {
		t.Fatalf("got %v truncated=%v", got, truncated)
	}

	s.Add(telemetry.LiteralOther, strings.Repeat("a", telemetry.MaxSensitiveLiteralBytes))
	if got, truncated = s.Snapshot(); len(got) != 3 || truncated {
		t.Fatalf("256-byte value must fit: %d %v", len(got), truncated)
	}
	s.Add(telemetry.LiteralOther, strings.Repeat("a", telemetry.MaxSensitiveLiteralBytes+1))
	if got, truncated = s.Snapshot(); len(got) != 3 || !truncated {
		t.Fatalf("oversize value must be dropped and flagged: %d %v", len(got), truncated)
	}
}

func TestLiteralSetCountBound(t *testing.T) {
	s := telemetry.NewLiteralSet()
	for i := 0; i < telemetry.MaxSensitiveLiterals+10; i++ {
		s.Add(telemetry.LiteralNamespace, fmt.Sprintf("ns-%d", i))
	}
	got, truncated := s.Snapshot()
	if len(got) != telemetry.MaxSensitiveLiterals || !truncated {
		t.Fatalf("len=%d truncated=%v", len(got), truncated)
	}
	got[0].Value = "mutated"
	if again, _ := s.Snapshot(); again[0].Value != "ns-0" {
		t.Fatal("snapshot must be a copy")
	}
}

func TestLiteralSetRejectsInvalidUTF8(t *testing.T) {
	s := telemetry.NewLiteralSet()
	s.Add(telemetry.LiteralOther, "bad\xff")
	if got, truncated := s.Snapshot(); len(got) != 0 || !truncated {
		t.Fatalf("%v %v", got, truncated)
	}
}
