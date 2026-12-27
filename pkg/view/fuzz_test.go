package view_test

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

// Decode reads files that nothing trusts: whatever the bytes are, it returns, and with a bounded number of issues. A
// view without an issue can be read against any sample. The seeds run with every test run.
func FuzzDecode(f *testing.F) {
	for _, folder := range []string{"good", "bad"} {
		for _, file := range corpus(f, folder) {
			f.Add(file.Data, []byte("{spec: {a: [1, {b: 2}]}, kind: Secret}"))
		}
	}
	for _, data := range hostile() {
		if len(data) <= view.MaxFileBytes {
			f.Add([]byte(data), []byte(data))
		}
	}
	f.Fuzz(func(t *testing.T, data, sample []byte) {
		read, issues := view.Decode(data)
		if len(issues) > view.MaxIssues+1 {
			t.Fatal("more issues than the limit")
		}
		view.ParseDuration(string(sample))
		view.ParseAmount(string(sample), unit.Seconds)
		object, err := view.ParseObject(sample)
		if err != nil {
			return
		}
		object.Unfit(read, object.Read(read))
	})
}
