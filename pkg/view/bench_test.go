package view_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

// The budget of Check of a file at its limits is 5 ms: 16 sections of 32 rows, padded to 64 KiB.
func BenchmarkCheckAFileAtItsLimits(b *testing.B) {
	data := minimal(repeat(view.MaxSections, func(i int) string {
		return "  - id: s" + strconv.Itoa(i) + "\n    kind: facts\n    title: State\n    rows:\n" +
			repeat(view.MaxRows, func(j int) string { return row("r"+strconv.Itoa(j), ", cell: number") })
	})) + "#"
	data += strings.Repeat("x", view.MaxFileBytes-len(data))
	files := []view.File{{Name: "a.yaml", Data: []byte(data)}}
	b.ReportAllocs()
	for b.Loop() {
		if _, issues := view.Check("", files); len(issues) > 0 {
			b.Fatal(issues)
		}
	}
}
