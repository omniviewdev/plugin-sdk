package contract_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// pluginsDir holds one folder per plugin fixture: facts.json (absent for a plugin built before facts), index.json (the
// host index, the SDK's own when absent), plugin.yaml (when the manifest is part of the case) and expect.json.
const pluginsDir = "testdata/plugins"

type expectation struct {
	Verdict  contract.VerifyVerdict `json:"verdict"`
	Subject  *contract.Plugin       `json:"subject"`
	Findings []struct {
		Rule     string            `json:"rule"`
		Severity contract.Severity `json:"severity"`
		Surface  string            `json:"surface"`
		Item     string            `json:"item"`
	} `json:"findings"`
}

func readOptional(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return data
}

// reportFor runs what a host runs for a fixture: the facts against the index, and the manifest through the loader.
func reportFor(t *testing.T, dir string, subject contract.Plugin) contract.VerifyReport {
	t.Helper()
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	if document := readOptional(t, dir, "index.json"); document != nil {
		index, err = contract.ParseIndex(document)
		require.NoError(t, err)
	}
	report := contract.CheckDocument(subject, readOptional(t, dir, "facts.json"), index)
	if manifest := readOptional(t, dir, "plugin.yaml"); manifest != nil {
		var meta config.PluginMeta
		if loadErr := meta.Load(bytes.NewReader(manifest)); loadErr != nil {
			report = report.Add(contract.ManifestFindings([]contract.ManifestProblem{contract.ManifestProblemOf(loadErr)})...)
		}
	}
	return report
}

func TestPluginFixtures(t *testing.T) {
	entries, err := os.ReadDir(pluginsDir)
	require.NoError(t, err)
	names := map[string]bool{}
	for _, entry := range entries {
		names[entry.Name()] = true
		t.Run(entry.Name(), func(t *testing.T) {
			dir := filepath.Join(pluginsDir, entry.Name())
			var want expectation
			require.NoError(t, json.Unmarshal(readOptional(t, dir, "expect.json"), &want))
			subject := contract.Plugin{ID: "fixture", Version: "0.0.0"}
			if want.Subject != nil {
				subject = *want.Subject
			}
			report := reportFor(t, dir, subject)

			require.Equal(t, want.Verdict, report.Verdict)
			require.Len(t, report.Findings, len(want.Findings), "%+v", report.Findings)
			for i, finding := range want.Findings {
				got := report.Findings[i]
				require.Equal(t, finding.Rule, got.Rule)
				require.Equal(t, finding.Severity, got.Severity)
				require.Equal(t, finding.Surface, got.Surface)
				require.Equal(t, finding.Item, got.Item)
			}
			validateAgainstSchema(t, report)
		})
	}
	for _, name := range []string{
		"ok-minimal", "old-resource-wire", "missing-item", "needs-newer-host", "no-facts", "retired-manifest-key",
	} {
		require.True(t, names[name], "the fixture %s is part of the brief", name)
	}
}

var verifySchema *jsonschema.Schema //nolint:gochecknoglobals // Compiled once for the file's tests.

func compiledVerifySchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	if verifySchema != nil {
		return verifySchema
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "schema", "contract", "verify-report", "v1.json"))
	require.NoError(t, err)
	var document any
	require.NoError(t, json.Unmarshal(data, &document))
	const location = "https://omniview.dev/schema/contract/verify-report/v1.json"
	compiler := jsonschema.NewCompiler()
	require.NoError(t, compiler.AddResource(location, document))
	verifySchema, err = compiler.Compile(location)
	require.NoError(t, err)
	return verifySchema
}

// validateAgainstSchema is that the encoded report is a document of schema/contract/verify-report/v1.json.
func validateAgainstSchema(t *testing.T, report contract.VerifyReport) {
	t.Helper()
	data, err := contract.MarshalReport(report)
	require.NoError(t, err)
	var document any
	require.NoError(t, json.Unmarshal(data, &document))
	require.NoError(t, compiledVerifySchema(t).Validate(document), string(data))
}

// The schema catches an encoder that is wrong: a verdict that is a pass beside an error, a finding with no message, a
// member the format does not have, a surface that is not an id, a null list. A report that is right passes.
func TestTheSchemaCatchesAWrongEncoder(t *testing.T) {
	right := contract.Check(factsOf(use("sdk/y@1", 0)), hostIndex(contract.Both))
	validateAgainstSchema(t, right)

	wrongEncoders := map[string]func(contract.VerifyReport) []byte{
		"a pass beside an error": func(r contract.VerifyReport) []byte {
			r.Verdict = contract.VerifyPass
			return encodeWith(t, r, nil)
		},
		"a finding with no message": func(r contract.VerifyReport) []byte {
			r.Findings = append([]contract.Finding{}, r.Findings...)
			r.Findings[0].Message = ""
			return encodeWith(t, r, nil)
		},
		"a member the format does not have": func(r contract.VerifyReport) []byte {
			return encodeWith(t, r, func(m map[string]any) { m["extra"] = 1 })
		},
		"a surface that is not an id": func(r contract.VerifyReport) []byte {
			r.Findings = append([]contract.Finding{}, r.Findings...)
			r.Findings[0].Surface = "not an id"
			return encodeWith(t, r, nil)
		},
		"a null list of findings": func(r contract.VerifyReport) []byte {
			return encodeWith(t, r, func(m map[string]any) { m["findings"] = nil })
		},
		"a tier that is not one": func(r contract.VerifyReport) []byte {
			r.Tier = 4
			return encodeWith(t, r, nil)
		},
	}
	for name, encode := range wrongEncoders {
		var document any
		require.NoError(t, json.Unmarshal(encode(right), &document), name)
		require.Error(t, compiledVerifySchema(t).Validate(document), name)
	}
}

func encodeWith(t *testing.T, report contract.VerifyReport, change func(map[string]any)) []byte {
	t.Helper()
	data, err := json.Marshal(report)
	require.NoError(t, err)
	if change == nil {
		return data
	}
	var document map[string]any
	require.NoError(t, json.Unmarshal(data, &document))
	change(document)
	out, err := json.Marshal(document)
	require.NoError(t, err)
	return out
}

// A report that is written is the same report that is read: the encoder is deterministic, has no escaped markup, and
// ends in a line feed.
func TestMarshalReport(t *testing.T) {
	report := contract.Check(factsOf(use("sdk/y@1", 0, "rpc:a<b>")), hostIndex(contract.Both))
	first, err := contract.MarshalReport(report)
	require.NoError(t, err)
	second, err := contract.MarshalReport(report)
	require.NoError(t, err)
	require.Equal(t, first, second)
	require.True(t, strings.HasSuffix(string(first), "}\n"))
	require.NotContains(t, string(first), `\u003c`)
	var back contract.VerifyReport
	require.NoError(t, json.Unmarshal(first, &back))
	report.Reason = "" // Not part of the format.
	require.Equal(t, report, back)

	empty := contract.VerifyReport{Format: contract.VerifyFormat}
	data, err := contract.MarshalReport(empty)
	require.NoError(t, err)
	require.Contains(t, string(data), `"findings": []`)
}

// Plugins that were built before facts existed have none, and an installed plugin that works today is never refused for
// it. Kubernetes and AWS at their current commits are such plugins: their archives hold no contract.json, so the real
// state that Check sees for them is no document at all.
func TestPluginsBuiltBeforeFactsAreNotRefused(t *testing.T) {
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	for _, plugin := range []contract.Plugin{
		{ID: "kubernetes", Version: "0.21.2"}, {ID: "aws", Version: "0.9.0"},
	} {
		report := contract.CheckDocument(plugin, nil, index)
		require.False(t, report.Refused(), plugin.ID)
		require.Equal(t, contract.VerifyUnverified, report.Verdict, plugin.ID)
		require.Equal(t, plugin, report.Subject)
		require.Equal(t, "sdk", report.Target.Owner)
		for _, finding := range report.Findings {
			require.NotEqual(t, contract.SeverityError, finding.Severity)
		}
		validateAgainstSchema(t, report)
	}
}
