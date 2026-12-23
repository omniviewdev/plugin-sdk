package contract_test

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

var digest = strings.Repeat("ab", 32) //nolint:gochecknoglobals // A test value.

func writerFacts() contract.Facts {
	return contract.Facts{
		Format:         contract.FactsFormat,
		Plugin:         contract.Plugin{ID: "example", Version: "1.0.0"},
		Built:          &contract.Built{SDK: "v0.65.0", Go: "go1.26.0"},
		ManifestDigest: "sha256:" + digest,
		Binaries:       []contract.Binary{{OS: "linux", Arch: "amd64", SHA256: digest}},
		Uses: []contract.Use{
			{Surface: "sdk/manifest@1", Required: 0, Items: []string{"key:id", "key:name"}},
			{Surface: "sdk/resource@5", Required: 4, Items: []string{"trait:health"}},
		},
	}
}

func TestMarshalFactsRoundTripsInOneOrder(t *testing.T) {
	require.Equal(t, "contract.json", contract.FactsFile)
	want := writerFacts()
	out, err := contract.MarshalFacts(want)
	require.NoError(t, err)
	got, err := contract.ParseFacts(out)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.True(t, strings.HasPrefix(string(out), "{\n  \"format\""), "two-space JSON: %.40s", out)
	require.True(t, strings.HasSuffix(string(out), "}\n"), "a final newline")

	other := writerFacts()
	other.Uses[0], other.Uses[1] = other.Uses[1], other.Uses[0]
	other.Uses[1].Items = []string{"key:name", "key:id"}
	again, err := contract.MarshalFacts(other)
	require.NoError(t, err)
	require.Equal(t, string(out), string(again))
	require.Equal(t, []string{"key:name", "key:id"}, other.Uses[1].Items, "the caller's facts are not reordered")
	require.Equal(t, "sdk/resource@5", other.Uses[0].Surface, "the caller's facts are not reordered")
}

func TestMarshalFactsWritesEmptyListsAndRefusesWhatTheReaderWould(t *testing.T) {
	facts := contract.Facts{
		Format: contract.FactsFormat, Plugin: contract.Plugin{ID: "example", Version: "1.0.0"},
		Uses: []contract.Use{{Surface: "sdk/theme@3"}},
	}
	for _, f := range []contract.Facts{facts, {Format: facts.Format, Plugin: facts.Plugin}} {
		out, err := contract.MarshalFacts(f)
		require.NoError(t, err)
		require.NotContains(t, string(out), "null")
		_, err = contract.ParseFacts(out)
		require.NoError(t, err)
	}

	facts.Plugin.ID = "Not An ID"
	_, err := contract.MarshalFacts(facts)
	require.ErrorIs(t, err, contract.ErrInvalid)

	large := writerFacts()
	large.Uses = []contract.Use{{Surface: "sdk/manifest@1"}}
	for i := range 2000 {
		large.Uses[0].Items = append(large.Uses[0].Items, "key:"+strings.Repeat("k", 200)+strconv.Itoa(i))
	}
	_, err = contract.MarshalFacts(large)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
}

const uiExample = "../../schema/contract/ui-facts/examples/pages.json"

func TestUIFactsExampleParses(t *testing.T) {
	data, err := os.ReadFile(uiExample)
	require.NoError(t, err)
	facts, err := contract.ParseUIFacts(data)
	require.NoError(t, err)
	require.Equal(t, contract.UIFactsFormat, facts.Format)
	require.NotEmpty(t, facts.Files)
	require.NotEmpty(t, facts.Uses)
}

func TestUIFactsReaderIsBoundedAndValueFree(t *testing.T) {
	const canary = "c4n4ry-Secret"
	document := func(edit func(d map[string]any)) []byte {
		d := map[string]any{
			"format": contract.UIFactsFormat, "pluginId": "example", "built": map[string]any{"kit": "1.0.0"},
			"files": []any{map[string]any{"path": "assets/views.js", "sha256": digest}},
			"uses":  []any{map[string]any{"surface": "host/kit@0", "required": 0, "items": []any{"export:Stack"}}},
		}
		edit(d)
		out, err := json.Marshal(d)
		require.NoError(t, err)
		return out
	}
	file := func(path, sum string) func(map[string]any) {
		return func(d map[string]any) { d["files"] = []any{map[string]any{"path": path, "sha256": sum}} }
	}
	_, err := contract.ParseUIFacts(document(func(map[string]any) {}))
	require.NoError(t, err, "the unchanged document")

	cases := map[string][]byte{
		"an unknown member":   document(func(d map[string]any) { d[canary] = true }),
		"another format":      document(func(d map[string]any) { d["format"] = canary }),
		"a plugin id":         document(func(d map[string]any) { d["pluginId"] = canary + " x" }),
		"a build version":     document(func(d map[string]any) { d["built"] = map[string]any{"kit": canary + "\n"} }),
		"a path out":          document(file("assets/../"+canary, digest)),
		"a path elsewhere":    document(file(canary+"/a.js", digest)),
		"an absolute path":    document(file("/assets/"+canary, digest)),
		"a control character": document(file("assets/"+canary+"\x1b", digest)),
		"a long path":         document(file("assets/"+canary+strings.Repeat("a", 600), digest)),
		"a digest":            document(file("assets/a.js", canary)),
		"a file twice": document(func(d map[string]any) {
			files, ok := d["files"].([]any)
			require.True(t, ok)
			d["files"] = append(files, files[0])
		}),
		"a surface": document(func(d map[string]any) {
			d["uses"] = []any{map[string]any{"surface": canary, "required": 0, "items": []any{}}}
		}),
		"an item": document(func(d map[string]any) {
			d["uses"] = []any{map[string]any{"surface": "host/kit@0", "required": 0, "items": []any{canary}}}
		}),
		"too many files": document(func(d map[string]any) {
			files := make([]any, contract.MaxUIFiles+1)
			for i := range files {
				files[i] = map[string]any{"path": "assets/" + strconv.Itoa(i), "sha256": digest}
			}
			d["files"] = files
		}),
		"two documents": append(document(func(map[string]any) {}), `{"a":"`+canary+`"}`...),
		"over size": document(func(d map[string]any) {
			d["pluginId"] = strings.Repeat(canary, contract.MaxUIFactsBytes/len(canary)+1)
		}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			facts, refused := contract.ParseUIFacts(data)
			require.Error(t, refused)
			require.NotContains(t, refused.Error(), "c4n4ry")
			require.Empty(t, facts.Format)
		})
	}
}

func TestNewFindings(t *testing.T) {
	for _, id := range []string{"K005", "K006", "K010", contract.RuleNoHost} {
		rule, ok := contract.LookupRule(id)
		require.True(t, ok, id)
		require.True(t, rule.Emitted, id)
	}
	base := contract.VerifyReport{Verdict: contract.VerifyPass}

	mismatch := contract.FactsMismatch("built.sdk")
	require.Equal(t, "K005", mismatch.Rule)
	require.Equal(t, "The plugin's files do not match its build record.", mismatch.Message)
	require.Equal(t, "contract.json", mismatch.File)
	require.Equal(t, "built.sdk disagrees with the archive.", mismatch.Hint)
	require.Empty(t, contract.FactsMismatch("c4n4ry\nsecret").Hint)
	require.Equal(t, contract.VerifyFail, base.Add(mismatch).Verdict)

	capability := contract.CapabilityMismatch("log.v2")
	require.Equal(t, "K006", capability.Rule)
	require.Equal(t, "Declares log.v2 but does not serve it, or the reverse.", capability.Message)
	require.Equal(t, "capability:log.v2", capability.Item)
	bad := contract.CapabilityMismatch("c4n4ry secret")
	require.Equal(t, "Declares a capability but does not serve it, or the reverse.", bad.Message)
	require.Empty(t, bad.Item)

	data := contract.DataFileInvalid("checks/pack.yaml", "checks[2].id", "is not a check id.")
	require.Equal(t, "K010", data.Rule)
	require.Equal(t, contract.SeverityError, data.Severity)
	require.Equal(t, "checks/pack.yaml", data.File)
	require.Equal(t, "checks/pack.yaml: checks[2].id: is not a check id.", data.Message)
	require.Equal(t, "themes/a.json: is not JSON.", contract.DataFileInvalid("themes/a.json", "", "is not JSON.").Message)

	const generic = "checks/pack.yaml: the file does not match its format."
	for name, got := range map[string]contract.Finding{
		"a sentence of two lines": contract.DataFileInvalid("checks/pack.yaml", "id", "yaml: c4n4ry\n  secret"),
		"a long sentence":         contract.DataFileInvalid("checks/pack.yaml", "id", "c4n4ry"+strings.Repeat("a", 300)),
		"a path with a value":     contract.DataFileInvalid("checks/pack.yaml", "id: c4n4ry", "is not a check id."),
	} {
		require.Equal(t, generic, got.Message, name)
	}
	unfit := contract.DataFileInvalid("../c4n4ry", "id", "is not a check id.")
	require.Empty(t, unfit.File)
	require.Equal(t, "A data file does not match its format.", unfit.Message)

	absent := contract.NoHost()
	require.Equal(t, contract.SeverityInfo, absent.Severity)
	require.Equal(t, "No host was given, so the surfaces were not checked.", absent.Message)
	require.Equal(t, contract.VerifyUnverified, base.Add(absent).Verdict)
}
