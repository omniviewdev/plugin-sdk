package signals_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The golden files are in testdata/golden, and each frame has three. <name>.pb is the deterministic protobuf message
// of the frame, <name>.json is the window JSON that the host writes, and <name>.values.json is a plain listing of the
// frame as a window shows it: the names and types of its fields, its rows as arrays, nulls as null, a time as an
// integer with a grid expanded and an enum as its word. The listing is written by listing below from the frame in
// memory, and not by the window's encoder, so that a reader of the window JSON in another language compares what it
// decoded with a file that does not depend on this package's encoder. UPDATE_GOLDEN=1 go test ./pkg/signals -run
// Golden writes the files.
const (
	goldenDir      = "testdata/golden"
	updateGolden   = "UPDATE_GOLDEN"
	goldenFileMode = 0o644
	goldenDirMode  = 0o755
)

// marshal returns the bytes of a message, which are the same for the same message on every run.
func marshal(t testing.TB, msg proto.Message) []byte {
	t.Helper()
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
	require.NoError(t, err)
	return data
}

// windowView returns the frame as a window sees it: the bytes of a string value that are not UTF-8 are one U+FFFD each,
// and the truncation has the cause utf8. It is made with a range over the text, and not with the encoder.
func windowView(f signals.Frame) signals.Frame {
	changed := false
	for i := range f.Fields {
		field := &f.Fields[i]
		for row := 0; field.Type == signals.TypeString && row < f.Rows && !changed; row++ {
			changed = !utf8.Valid(field.Bytes(row))
		}
	}
	if !changed {
		return f
	}
	fields := slices.Clone(f.Fields)
	for i := range fields {
		field := &fields[i]
		if field.Type != signals.TypeString {
			continue
		}
		var blob []byte
		offsets := []uint32{0}
		for row := range f.Rows {
			blob = append(blob, string([]rune(string(field.Bytes(row))))...)
			offsets = append(offsets, uint32(len(blob)))
		}
		field.Blob, field.Offsets = blob, offsets
		if len(blob) == 0 {
			field.Blob = nil
		}
	}
	f.Fields = fields
	f.Meta.Truncated = signals.Cut(append(slices.Clone(f.Meta.Truncated.Causes), signals.CauseUTF8)...)
	return f
}

type listedField struct {
	Name    string      `json:"name"`
	Display string      `json:"display,omitempty"`
	Type    string      `json:"type"`
	Unit    string      `json:"unit,omitempty"`
	Labels  [][2]string `json:"labels,omitempty"`
}

type listedSubject struct {
	N          uint32 `json:"n"`
	PluginID   string `json:"pluginId"`
	Connection string `json:"connection"`
	Address    string `json:"address,omitempty"`
	Part       string `json:"part,omitempty"`
	AddressKey string `json:"addressKey,omitempty"`
}

type listedSource struct {
	N              uint32      `json:"n"`
	ID             string      `json:"id"`
	Subject        uint32      `json:"subject"`
	Labels         [][2]string `json:"labels,omitempty"`
	TimesAreSource bool        `json:"timesAreSource"`
}

type listedWindow struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
	Step int64 `json:"step,omitempty"`
}

// listedSourceOfData is where the data came from, in a listing.
type listedSourceOfData struct {
	PluginID       string `json:"pluginId,omitempty"`
	ConnectionID   string `json:"connectionId,omitempty"`
	ProviderID     string `json:"providerId,omitempty"`
	DatasourceUID  string `json:"datasourceUid,omitempty"`
	DatasourceKind string `json:"datasourceKind,omitempty"`
	Native         bool   `json:"native,omitempty"`
}

// listMember is a member of a listing. A list is written with one element on each line, and anything else on one line.
type listMember struct {
	key   string
	value any
}

// listing writes the .values.json of a frame, as a window sees it: its meta, its fields and its rows.
func listing(t testing.TB, f signals.Frame) []byte {
	t.Helper()
	m := &f.Meta
	members := []listMember{
		{"kind", string(m.Kind)}, {"version", [2]int{m.Version.Major, m.Version.Minor}}, {"status", string(m.Status)},
	}
	add := func(key string, value any, present bool) {
		if present {
			members = append(members, listMember{key, value})
		}
	}
	add("message", m.Message, m.Message != "")
	add("identityScope", string(m.IdentityScope), m.IdentityScope != "")
	add("source", listedSourceOfData{
		PluginID: m.Source.PluginID, ConnectionID: m.Source.ConnectionID, ProviderID: m.Source.ProviderID,
		DatasourceUID: m.Source.DatasourceUID, DatasourceKind: m.Source.DatasourceKind, Native: m.Source.Native,
	}, m.Source != (signals.Source{}))
	if w := m.Window; w != nil {
		add("window", listedWindow{From: w.From, To: w.To, Step: w.Step}, true)
	}
	add("observedAt", m.ObservedAt, m.ObservedAt != nil)
	add("seq", m.Seq, m.Seq != nil)
	causes := make([]string, len(m.Truncated.Causes))
	for i, cause := range m.Truncated.Causes {
		causes[i] = string(cause)
	}
	add("truncated", causes, len(causes) > 0)
	add("subjects", listedSubjects(m.Subjects), len(m.Subjects) > 0)
	add("sources", listedSources(m.Sources), len(m.Sources) > 0)
	fields := make([]any, len(f.Fields))
	for i := range f.Fields {
		field := &f.Fields[i]
		fields[i] = listedField{
			Name: field.Name, Display: field.Display, Type: string(field.Type), Unit: string(field.Unit),
			Labels: pairs(field.Labels),
		}
	}
	rows := make([]any, f.Rows)
	for row := range rows {
		cells := make([]any, len(f.Fields))
		for i := range f.Fields {
			cells[i] = listedCell(&f.Fields[i], row)
		}
		rows[row] = cells
	}
	members = append(members, listMember{"fields", fields}, listMember{"rows", rows})

	var out strings.Builder
	out.WriteString("{")
	for i, member := range members {
		if i > 0 {
			out.WriteString(",")
		}
		out.WriteString("\n  " + compact(t, member.key) + ": " + renderListed(t, member.value))
	}
	out.WriteString("\n}\n")
	return []byte(out.String())
}

func listedSubjects(entries []signals.SubjectEntry) []any {
	out := make([]any, len(entries))
	for i, e := range entries {
		entry := listedSubject{
			N: e.N, PluginID: e.PluginID, Connection: e.Subject.Route.Connection, AddressKey: e.AddressKey,
		}
		if ref := e.Subject.Reference; ref != nil {
			entry.Address = ref.Address.Type + "/" + ref.Address.ID
		}
		if part := e.Subject.Part; part != nil {
			entry.Part = part.Kind + "/" + part.Name
		}
		out[i] = entry
	}
	return out
}

func listedSources(entries []signals.SourceEntry) []any {
	out := make([]any, len(entries))
	for i, e := range entries {
		out[i] = listedSource{
			N: e.N, ID: e.ID, Subject: e.Subject, Labels: pairs(e.Labels), TimesAreSource: e.TimesAreSource,
		}
	}
	return out
}

// renderListed writes the value of a member: a list one element to a line, and anything else on one line.
func renderListed(t testing.TB, value any) string {
	t.Helper()
	items, isList := value.([]any)
	if !isList {
		return compact(t, value)
	}
	if len(items) == 0 {
		return "[]"
	}
	var out strings.Builder
	out.WriteString("[")
	for i, item := range items {
		if i > 0 {
			out.WriteString(",")
		}
		out.WriteString("\n    " + compact(t, item))
	}
	out.WriteString("\n  ]")
	return out.String()
}

// compact writes a value as JSON on one line, as it is, with no escape for <, > and &.
func compact(t testing.TB, value any) string {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	require.NoError(t, encoder.Encode(value))
	return strings.TrimSuffix(out.String(), "\n")
}

func pairs(labels []signals.Label) [][2]string {
	var out [][2]string
	for _, label := range labels {
		out = append(out, [2]string{label.Key, label.Value})
	}
	return out
}

// listedCell returns the value of a row of a field as a listing shows it.
func listedCell(f *signals.Field, row int) any {
	if f.IsNull(row) {
		return nil
	}
	switch f.Type {
	case signals.TypeTime:
		return f.TimeAt(row)
	case signals.TypeNumber:
		return f.Numbers[row]
	case signals.TypeInt:
		return f.Ints[row]
	case signals.TypeString:
		return string(f.Bytes(row))
	case signals.TypeBool:
		return f.Bool(row)
	case signals.TypeEnum:
		return enumWord(f.Name, int(f.Codes[row]))
	case signals.TypeSubject, signals.TypeSource:
		return f.Refs[row]
	}
	return nil
}

// enumWord returns the word of a code of the enum field of that name, and the code itself for one that has no word.
func enumWord(field string, code int) any {
	var word string
	switch field {
	case "status":
		word = string(signals.StatusFromCode(code))
	case "origin":
		word = string(signals.LogOriginFromCode(code))
	case "severity":
		if all := severity.All(); code >= 1 && code <= len(all) {
			word = string(all[code-1])
		}
	}
	if word == "" {
		return code
	}
	return word
}

func readGolden(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(goldenDir, name))
	require.NoError(t, err, "a golden file is missing: run %s=1 go test ./pkg/signals -run Golden", updateGolden)
	return data
}

func TestGoldenFilesAreWhatTheCodecsWrite(t *testing.T) {
	update := os.Getenv(updateGolden) != ""
	if update {
		require.NoError(t, os.MkdirAll(goldenDir, goldenDirMode))
	}
	for _, tc := range goldenCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, tc.frame.Validate(tc.tables), "a golden frame is a valid frame")
			window, err := tc.frame.AppendJSON(nil)
			require.NoError(t, err)
			files := map[string][]byte{
				tc.name + ".pb":          marshal(t, tc.frame.ToProto()),
				tc.name + ".json":        window,
				tc.name + ".values.json": listing(t, windowView(tc.frame)),
			}
			for name, got := range files {
				if update {
					require.NoError(t, os.WriteFile(filepath.Join(goldenDir, name), got, goldenFileMode))
					continue
				}
				require.Equal(t, string(readGolden(t, name)), string(got), "%s changed: run %s=1 to write it", name, updateGolden)
			}
		})
	}
}

// Every golden file belongs to a case, so that a case that is deleted does not leave its files behind.
func TestEveryGoldenFileBelongsToACase(t *testing.T) {
	want := make(map[string]bool)
	for _, tc := range goldenCases(t) {
		for _, suffix := range []string{".pb", ".json", ".values.json"} {
			want[tc.name+suffix] = true
		}
	}
	entries, err := os.ReadDir(goldenDir)
	require.NoError(t, err)
	for _, entry := range entries {
		require.True(t, want[entry.Name()], "%s belongs to no case", entry.Name())
		delete(want, entry.Name())
	}
	require.Empty(t, want, "a case has no golden file")
}

// The golden files go from Go to protobuf and back, and to JSON and back, with the values and the nulls unchanged, and
// the frames that come out are the frames that go in. The bytes that are written again are the golden bytes.
func TestGoldenFilesRoundTrip(t *testing.T) {
	for _, tc := range goldenCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			golden := readGolden(t, tc.name+".pb")
			var msg signalspb.Frame
			require.NoError(t, proto.Unmarshal(golden, &msg))
			back, err := signals.FromProto(&msg)
			require.NoError(t, err)
			require.NoError(t, back.Validate(tc.tables))
			require.Equal(t, tc.frame, back, "the frame that the protobuf holds is the frame that was written")
			require.Equal(t, golden, marshal(t, back.ToProto()), "the protobuf is written again with the same bytes")

			window, err := back.AppendJSON(nil)
			require.NoError(t, err)
			require.Equal(t, string(readGolden(t, tc.name+".json")), string(window))
			decoded, err := signals.FromJSON(window)
			require.NoError(t, err)
			require.NoError(t, decoded.Validate(tc.tables))
			view := windowView(tc.frame)
			require.Equal(t, view, decoded, "the frame that the window JSON holds is the frame as a window sees it")
			again, err := decoded.AppendJSON(nil)
			require.NoError(t, err)
			require.Equal(t, string(window), string(again), "the window JSON is written again with the same bytes")
			require.Equal(t, marshal(t, view.ToProto()), marshal(t, decoded.ToProto()))

			values := string(readGolden(t, tc.name+".values.json"))
			require.Equal(t, values, string(listing(t, windowView(back))), "protobuf side")
			require.Equal(t, values, string(listing(t, decoded)), "JSON side")
		})
	}
}
