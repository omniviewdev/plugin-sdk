package action_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

// The fuzz target runs its seeds as an ordinary test. A longer run is by hand, in a container of two CPUs:
//
//	go test ./pkg/action -run '^$' -fuzz '^FuzzPreviewJSON$' -fuzztime 60s

func previewFixture() action.Preview {
	return action.Preview{
		Changes: []action.Change{
			{Path: "/spec/replicas", Op: action.ChangeReplace, Before: "3", After: "5"},
			{Path: "/metadata/annotations/example.test~1restartedAt", Op: action.ChangeAdd, After: `"2026-12-15T09:30:00Z"`},
			{Path: "/spec/paused", Op: action.ChangeRemove, Before: "true"},
			{Path: "/data", Op: action.ChangeReplace},
		},
		Warnings: []string{"Pods are replaced one at a time."},
		Blockers: []string{},
	}
}

// jsonText is the JSON text of a string, n bytes long (n is at least 2).
func jsonText(n int) string { return `"` + strings.Repeat("v", n-2) + `"` }

func TestPreviewWireGolden(t *testing.T) {
	golden, err := os.ReadFile("testdata/preview.json")
	require.NoError(t, err)
	golden = bytes.TrimSpace(golden)

	var decoded action.Preview
	require.NoError(t, json.Unmarshal(golden, &decoded))
	require.Equal(t, previewFixture(), decoded)
	require.NoError(t, decoded.Validate())

	encoded, err := json.Marshal(previewFixture())
	require.NoError(t, err)
	require.Equal(t, string(golden), string(encoded))

	// The encoding is allocated once, at its exact size: the size the bound is checked against is the size sent.
	direct, err := previewFixture().MarshalJSON()
	require.NoError(t, err)
	require.Equal(t, len(direct), cap(direct))
}

func TestPreviewEmptyEncodesEveryList(t *testing.T) {
	for _, p := range []action.Preview{{}, {Changes: []action.Change{}, Warnings: []string{}, Blockers: []string{}}} {
		encoded, err := json.Marshal(p)
		require.NoError(t, err)
		require.JSONEq(t, `{"changes":[],"warnings":[],"blockers":[]}`, string(encoded))
		require.NoError(t, p.Validate())
	}
	var back action.Preview
	require.NoError(t, json.Unmarshal([]byte(`{"changes":[],"warnings":[],"blockers":[]}`), &back))
	require.Empty(t, back.Changes)
	require.Empty(t, back.Warnings)
	require.Empty(t, back.Blockers)
}

func TestPreviewEscapesWhatAHostPage(t *testing.T) {
	p := action.Preview{Warnings: []string{"a <b> & c\u2028d"}, Blockers: []string{"quote \" and slash \\"}}
	encoded, err := json.Marshal(p)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "<")
	var back action.Preview
	require.NoError(t, json.Unmarshal(encoded, &back))
	require.Equal(t, p.Warnings, back.Warnings)
	require.Equal(t, p.Blockers, back.Blockers)
}

func TestPreviewValidate(t *testing.T) {
	replace := func(path string) action.Change { return action.Change{Path: path, Op: action.ChangeReplace} }
	many := func(n int) []action.Change {
		out := make([]action.Change, n)
		for i := range out {
			out[i] = replace("/a")
		}
		return out
	}
	texts := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "text"
		}
		return out
	}
	with := func(c action.Change) action.Preview { return action.Preview{Changes: []action.Change{c}} }
	deep := strings.Repeat("[", 17) + strings.Repeat("]", 17)
	for _, tc := range []struct {
		name    string
		preview action.Preview
		valid   bool
		limit   bool // The refusal is a bound, not a malformed member.
	}{
		{"nothing", action.Preview{}, true, false},
		{"fixture", previewFixture(), true, false},

		{"64 changes", action.Preview{Changes: many(64)}, true, false},
		{"65 changes", action.Preview{Changes: many(65)}, false, true},
		{"8 warnings", action.Preview{Warnings: texts(8)}, true, false},
		{"9 warnings", action.Preview{Warnings: texts(9)}, false, true},
		{"8 blockers", action.Preview{Blockers: texts(8)}, true, false},
		{"9 blockers", action.Preview{Blockers: texts(9)}, false, true},

		{"the object itself", with(replace("")), true, false},
		{"root key", with(replace("/")), true, false},
		{"escapes", with(replace("/a~0b/c~1d/0")), true, false},
		{"multibyte path", with(replace("/ключ/键")), true, false},
		{"path of 256 bytes", with(replace("/" + strings.Repeat("p", 255))), true, false},
		{"path of 257 bytes", with(replace("/" + strings.Repeat("p", 256))), false, true},
		{"path with no slash", with(replace("spec/replicas")), false, false},
		{"dangling escape", with(replace("/a~")), false, false},
		{"unknown escape", with(replace("/a~2")), false, false},
		{"path with a newline", with(replace("/a\nb")), false, false},
		{"path with a NUL", with(replace("/a\x00b")), false, false},
		{"path with a C1 control", with(replace("/a\u0085b")), false, false},
		{"path that is not UTF-8", with(replace("/\xff")), false, false},

		{"no operation", with(action.Change{Path: "/a"}), false, false},
		{"unknown operation", with(action.Change{Path: "/a", Op: "move"}), false, false},
		{"case of the operation", with(action.Change{Path: "/a", Op: "Replace"}), false, false},
		{"add", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: "1"}), true, false},
		{"add with no value", with(action.Change{Path: "/a", Op: action.ChangeAdd}), true, false},
		{
			"add with a value before",
			with(action.Change{Path: "/a", Op: action.ChangeAdd, Before: "1", After: "2"}), false, false,
		},
		{"remove", with(action.Change{Path: "/a", Op: action.ChangeRemove, Before: "1"}), true, false},
		{"remove with no value", with(action.Change{Path: "/a", Op: action.ChangeRemove}), true, false},
		{"remove with a value after", with(action.Change{Path: "/a", Op: action.ChangeRemove, Before: "1", After: "2"}), false, false},
		{"replace", with(action.Change{Path: "/a", Op: action.ChangeReplace, Before: "1", After: "2"}), true, false},

		{"object value", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: `{"a":[1,2.5e3,null,true,"x"]}`}), true, false},
		{"string value", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: `"text"`}), true, false},
		{"value of 512 bytes", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: jsonText(512)}), true, false},
		{"value of 513 bytes", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: jsonText(513)}), false, true},
		{"value nested 16 deep", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: strings.Repeat("[", 15) + strings.Repeat("]", 15)}), true, false},
		{"value nested 17 deep", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: deep}), false, true},
		{"value that is not JSON", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: "nope"}), false, false},
		{"unterminated value", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: `{"a":`}), false, false},
		{"two values", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: "1 2"}), false, false},
		{"duplicate member in a value", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: `{"a":1,"a":2}`}), false, false},
		{"value with an unpaired surrogate", with(action.Change{Path: "/a", Op: action.ChangeAdd, After: `"\ud800"`}), false, false},
		{"value before that is not JSON", with(action.Change{Path: "/a", Op: action.ChangeRemove, Before: "{"}), false, false},

		{"warning of 256 bytes", action.Preview{Warnings: []string{strings.Repeat("w", 256)}}, true, false},
		{"warning of 257 bytes", action.Preview{Warnings: []string{strings.Repeat("w", 257)}}, false, true},
		{"blocker of 257 bytes", action.Preview{Blockers: []string{strings.Repeat("b", 257)}}, false, true},
		{"empty warning", action.Preview{Warnings: []string{""}}, false, false},
		{"empty blocker", action.Preview{Blockers: []string{""}}, false, false},
		{"warning with a newline", action.Preview{Warnings: []string{"a\nb"}}, false, false},
		{"blocker with a tab", action.Preview{Blockers: []string{"a\tb"}}, false, false},
		{"warning that is not UTF-8", action.Preview{Warnings: []string{"\xff"}}, false, false},
		{"multibyte warning", action.Preview{Warnings: []string{"два предупреждения 警告"}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.preview.Validate()
			if tc.valid {
				require.NoError(t, err)
				encoded, marshalErr := json.Marshal(tc.preview)
				require.NoError(t, marshalErr)
				var back action.Preview
				require.NoError(t, json.Unmarshal(encoded, &back))
				require.NoError(t, back.Validate())
				return
			}
			require.Error(t, err)
			require.Equal(t, tc.limit, errors.Is(err, action.ErrLimit), "%v", err)
			_, marshalErr := json.Marshal(tc.preview)
			require.Error(t, marshalErr, "a preview that Validate refuses is not encoded")
		})
	}
}

// The byte budget is the size of the encoding: a preview of exactly MaxPreviewBytes is admitted, and one byte more is a
// bound. The previews are made of changes at their longest, then one change that grows a byte at a time.
func TestPreviewByteBudget(t *testing.T) {
	tuned := func(n int) action.Change {
		path, before, after := min(n, 255), min(max(n-255, 0), 510), min(max(n-765, 0), 510)
		return action.Change{
			Path: "/" + strings.Repeat("t", path), Op: action.ChangeReplace, Before: jsonText(2 + before), After: jsonText(2 + after),
		}
	}
	build := func(large int, tail int) action.Preview {
		p := action.Preview{}
		for range large {
			p.Changes = append(p.Changes, largeChange())
		}
		p.Changes = append(p.Changes, tuned(tail))
		return p
	}

	// The most large changes that fit, with the least tail.
	fit := 0
	for ; fit < action.MaxPreviewChanges-1; fit++ {
		if _, err := json.Marshal(build(fit+1, 0)); err != nil {
			require.ErrorIs(t, err, action.ErrLimit)
			break
		}
	}
	require.Positive(t, fit)
	require.Less(t, fit, action.MaxPreviewChanges-1, "the bound of bytes, not of count, stops the changes")

	var last []byte
	refused := false
	for tail := 0; tail <= 1275; tail++ {
		encoded, err := json.Marshal(build(fit, tail))
		if err != nil {
			require.ErrorIs(t, err, action.ErrLimit)
			refused = true
			break
		}
		last = encoded
	}
	require.True(t, refused, "the budget is reached")
	require.Len(t, last, action.MaxPreviewBytes)

	var back action.Preview
	require.NoError(t, json.Unmarshal(last, &back))
	one := bytes.Replace(last, []byte(`],"warnings"`), []byte(`], "warnings"`), 1)
	require.Len(t, one, action.MaxPreviewBytes+1)
	var refusedBack action.Preview
	err := refusedBack.UnmarshalJSON(one)
	require.ErrorIs(t, err, action.ErrLimit, "a document of one byte more is refused before any member is read")
	require.Equal(t, action.Preview{}, refusedBack)
}

// largeChange is a change near the longest one: its encoding is about a kilobyte.
func largeChange() action.Change {
	return action.Change{
		Path: "/" + strings.Repeat("p", 255), Op: action.ChangeReplace, Before: jsonText(400), After: jsonText(400),
	}
}

func TestPreviewDecodeRefusals(t *testing.T) {
	const empty = `"changes":[],"warnings":[],"blockers":[]`
	change := func(body string) string {
		return `{"changes":[{` + body + `}],"warnings":[],"blockers":[]}`
	}
	texts := func(list string) string {
		return `{"changes":[],"warnings":[` + list + `],"blockers":[]}`
	}
	for _, tc := range []struct{ name, raw string }{
		{"null", `null`},
		{"array", `[]`},
		{"string", `"private-marker"`},
		{"number", `1`},
		{"empty object", `{}`},
		{"missing changes", `{"warnings":[],"blockers":[]}`},
		{"missing warnings", `{"changes":[],"blockers":[]}`},
		{"missing blockers", `{"changes":[],"warnings":[]}`},
		{"null changes", `{"changes":null,"warnings":[],"blockers":[]}`},
		{"null warnings", `{"changes":[],"warnings":null,"blockers":[]}`},
		{"null blockers", `{"changes":[],"warnings":[],"blockers":null}`},
		{"unknown member", `{` + empty + `,"private-marker":[]}`},
		{"case of a member", `{"Changes":[],"warnings":[],"blockers":[]}`},
		{"duplicate member", `{` + empty + `,"changes":[]}`},
		{"duplicate escaped member", `{` + empty + `,"chang\u0065s":[]}`},
		{"changes that are not a list", `{"changes":{},"warnings":[],"blockers":[]}`},
		{"change that is not an object", `{"changes":["private-marker"],"warnings":[],"blockers":[]}`},
		{"null change", `{"changes":[null],"warnings":[],"blockers":[]}`},
		{"missing path", change(`"op":"replace"`)},
		{"missing operation", change(`"path":"/a"`)},
		{"null path", change(`"path":null,"op":"replace"`)},
		{"null operation", change(`"path":"/a","op":null`)},
		{"null before", change(`"path":"/a","op":"replace","before":null`)},
		{"null after", change(`"path":"/a","op":"replace","after":null`)},
		{"empty before", change(`"path":"/a","op":"replace","before":""`)},
		{"empty after", change(`"path":"/a","op":"replace","after":""`)},
		{"numeric path", change(`"path":1,"op":"replace"`)},
		{"numeric operation", change(`"path":"/a","op":1`)},
		{"value that is not text", change(`"path":"/a","op":"replace","before":1`)},
		{"object value", change(`"path":"/a","op":"replace","before":{}`)},
		{"unknown change member", change(`"path":"/a","op":"replace","private-marker":1`)},
		{"case of a change member", change(`"Path":"/a","op":"replace"`)},
		{"duplicate change member", change(`"path":"/a","op":"replace","path":"/b"`)},
		{"unknown operation", change(`"path":"/a","op":"private-marker"`)},
		{"path that is not a pointer", change(`"path":"private-marker","op":"replace"`)},
		{"value that is not JSON", change(`"path":"/a","op":"replace","before":"private-marker"`)},
		{"add with a value before", change(`"path":"/a","op":"add","before":"1"`)},
		{"remove with a value after", change(`"path":"/a","op":"remove","after":"1"`)},
		{"too many changes", `{"changes":[` + strings.Repeat(`{"path":"/a","op":"replace"},`, 64) + `{"path":"/a","op":"replace"}],"warnings":[],"blockers":[]}`},
		{"warning that is null", texts(`null`)},
		{"warning that is a number", texts(`1`)},
		{"warning that is empty", texts(`""`)},
		{"warning with a newline", texts(`"private-marker\n"`)},
		{"warning with a NUL", texts(`"private-marker\u0000"`)},
		{"warning with an unpaired surrogate", texts(`"private-marker\ud800"`)},
		{"warning that is not UTF-8", "{\"changes\":[],\"warnings\":[\"\xff\"],\"blockers\":[]}"},
		{"too many warnings", texts(strings.Repeat(`"w",`, 8) + `"w"`)},
		{"nested too deep", `{"changes":[[[[[]]]]],"warnings":[],"blockers":[]}`},
		{"trailing data", `{` + empty + `} {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p action.Preview
			err := p.UnmarshalJSON([]byte(tc.raw))
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-marker")
			require.Equal(t, action.Preview{}, p, "a refused document leaves the preview as it was")
		})
	}
}

func TestPreviewDecodeKeepsWhatItHolds(t *testing.T) {
	p := previewFixture()
	require.Error(t, p.UnmarshalJSON([]byte(`{"changes":[{"path":"/a"}],"warnings":[],"blockers":[]}`)))
	require.Equal(t, previewFixture(), p)
}

func FuzzPreviewJSON(f *testing.F) {
	golden, readErr := os.ReadFile("testdata/preview.json")
	require.NoError(f, readErr)
	for _, seed := range [][]byte{
		bytes.TrimSpace(golden),
		[]byte(`{"changes":[],"warnings":[],"blockers":[]}`),
		[]byte(`{"changes":[{"path":"","op":"remove","before":"{\"a\":[1,2]}"}],"warnings":["w"],"blockers":["b"]}`),
		[]byte(`{"changes":[{"path":"/a~0b","op":"add","after":"\"\\u003c\""}],"warnings":["\u2028"],"blockers":[]}`),
		[]byte(`{"changes":[{"path":"/a","op":"replace","before":"1","before":"2"}],"warnings":[],"blockers":[]}`),
		[]byte(`{"changes":null,"warnings":[],"blockers":[]}`),
		[]byte(`{"changes":[[[[[]]]]],"warnings":[],"blockers":[]}`),
		[]byte("{\"changes\":[],\"warnings\":[\"\xff\"],\"blockers\":[]}"),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var p action.Preview
		if decodeErr := p.UnmarshalJSON(data); decodeErr != nil {
			require.Equal(t, action.Preview{}, p, "a refused document leaves the preview as it was")
			return
		}
		require.NoError(t, p.Validate())
		encoded, err := p.MarshalJSON()
		require.NoError(t, err)
		require.Equal(t, len(encoded), cap(encoded), "the encoding is allocated once, at its exact size")
		require.LessOrEqual(t, len(encoded), action.MaxPreviewBytes)

		var again action.Preview
		require.NoError(t, again.UnmarshalJSON(encoded))
		require.Equal(t, p, again, "an admitted preview goes out and comes back as the same preview")
		second, err := again.MarshalJSON()
		require.NoError(t, err)
		require.Equal(t, encoded, second, "the encoding is canonical")
	})
}
