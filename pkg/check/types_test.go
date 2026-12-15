package check_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// A finding is not a log line: of the six steps of the scale a check has the four that say how bad a problem is.
func TestValidSeverityAdmitsTheFourStepsOfAProblem(t *testing.T) {
	want := map[severity.Severity]bool{
		severity.Trace:   false,
		severity.Debug:   false,
		severity.Info:    true,
		severity.Warning: true,
		severity.Error:   true,
		severity.Fatal:   true,
	}
	require.Len(t, want, len(severity.All()), "a step of the scale that this test does not decide")

	const sentence = "a check's severity is info, warning, error or fatal: a finding is not a log line"
	for _, step := range severity.All() {
		t.Run(string(step), func(t *testing.T) {
			err := check.ValidSeverity(step)
			if want[step] {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, sentence)
		})
	}
}

func TestValidSeverityRefusesWhatIsNotAStep(t *testing.T) {
	const sentence = "a check's severity is info, warning, error or fatal: a finding is not a log line"
	for _, tc := range []struct {
		name string
		step severity.Severity
	}{
		{"the zero value", ""},
		{"logs v2's spelling of warning", "warn"},
		{"the resource API's normal", "normal"},
		{"a step in upper case", "ERROR"},
		{"a step in title case", "Info"},
		{"a step with a trailing space", "info "},
		{"a rank as text", "3"},
		{"an unknown word", "critical"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The sentence is fixed words: it never carries the text it refuses.
			require.EqualError(t, check.ValidSeverity(tc.step), sentence)
		})
	}
}

func TestCategoriesAreTheClosedSet(t *testing.T) {
	require.Equal(t, []check.Category{
		"availability", "reliability", "security", "performance", "efficiency", "configuration", "hygiene",
	}, check.Categories())
	require.Equal(t, []check.Category{
		check.CategoryAvailability, check.CategoryReliability, check.CategorySecurity, check.CategoryPerformance,
		check.CategoryEfficiency, check.CategoryConfiguration, check.CategoryHygiene,
	}, check.Categories())
	for _, category := range check.Categories() {
		require.True(t, category.Valid(), string(category))
	}
	for _, text := range []string{
		"", " ", "Security", "SECURITY", "security ", "compliance", "availability\n", "perf", "config",
	} {
		require.False(t, check.Category(text).Valid(), "category %q", text)
	}

	// A caller may keep and change what Categories returns, so the next caller must not see the change.
	categories := check.Categories()
	categories[0] = ""
	require.Equal(t, check.CategoryAvailability, check.Categories()[0])
}

func TestMaturitiesAreTheClosedSet(t *testing.T) {
	require.Equal(t, []check.Maturity{"stable", "incubating", "sandbox"}, check.Maturities())
	require.Equal(t, []check.Maturity{
		check.MaturityStable, check.MaturityIncubating, check.MaturitySandbox,
	}, check.Maturities())
	for _, maturity := range check.Maturities() {
		require.True(t, maturity.Valid(), string(maturity))
	}
	for _, text := range []string{"", " ", "Stable", "STABLE", "stable ", "beta", "experimental", "incubator"} {
		require.False(t, check.Maturity(text).Valid(), "maturity %q", text)
	}

	maturities := check.Maturities()
	maturities[0] = ""
	require.Equal(t, check.MaturityStable, check.Maturities()[0])
}

// The name and the kind of the part of an element have defaults, and every reader of a check must apply the same ones.
func TestEachHasDefaultsForTheNameAndTheKindOfAPart(t *testing.T) {
	each := check.Each{In: "self.body.spec.containers", As: "c"}
	require.Equal(t, "c.name", each.KeyExpression())
	require.Equal(t, "c", each.PartKind())

	each.Key, each.Part = "c.id", "container"
	require.Equal(t, "c.id", each.KeyExpression())
	require.Equal(t, "container", each.PartKind())
}

func TestBodyIsTheOneNeed(t *testing.T) {
	require.Equal(t, "body", string(check.NeedBody))
	require.True(t, check.NeedBody.Valid())
	for _, text := range []string{"", "Body", "body ", "facts", "related", "history"} {
		require.False(t, check.Need(text).Valid(), "need %q", text)
	}
}

func TestMajorReadsTheMajorNumberOfASemanticVersion(t *testing.T) {
	for _, tc := range []struct {
		version string
		major   int
	}{
		{"1.0.0", 1},
		{"0.1.0", 0},
		{"0.0.0", 0},
		{"12.3.4", 12},
		{"10.20.30", 10},
		{"1.2.3-rc.1", 1},
		{"2.0.0+build.5", 2},
		{"2.0.0+001", 2},
		{"1.0.0-alpha-1+b-1", 1},
		{"1.0.0-0.3.7", 1},
		{"3.1.4-x.7.z.92", 3},
		{"1.0.0-0A.is.legal", 1},
	} {
		t.Run(tc.version, func(t *testing.T) {
			major, err := check.Check{Version: tc.version}.Major()
			require.NoError(t, err)
			require.Equal(t, tc.major, major)
		})
	}
}

// A check whose version cannot be read has no major version, and so no fingerprint.
func TestMajorRefusesWhatIsNotASemanticVersion(t *testing.T) {
	const sentence = "a check's version is a semantic version such as 1.0.0"
	for _, version := range []string{
		"", " ", "1", "1.0", "1.0.0.0", "v1.0.0", "01.0.0", "1.00.0", "1.0.00", "1.0.0-", "1.0.0+", "1.0.0-+",
		"1.0.0-01", "1.0.0-rc..1", "1.0.0-rc.", "1.0.0-rc_1", "1.0.0-rc.01", "1.0.0 ", " 1.0.0", "-1.0.0", "1.-1.0",
		"+1.0.0", "1.x.0", "1.0.0-é", "1.0.0+a+b", "١.٠.٠", "99999999999999999999.0.0", "1.0.0\n",
	} {
		t.Run(version, func(t *testing.T) {
			major, err := check.Check{Version: version}.Major()
			require.EqualError(t, err, sentence, "the error is fixed words that never carry the version")
			require.Zero(t, major)
		})
	}
}

// YAML reads an unquoted 1.0 or 2 as a number. The version keeps the text that was written, and that text is not a
// semantic version, so the check has no major version and the author learns it at once.
func TestAVersionWrittenAsANumberIsRefused(t *testing.T) {
	for _, text := range []string{"1.0", "2", "1.10"} {
		var c check.Check
		require.NoError(t, yaml.Unmarshal([]byte("version: "+text+"\n"), &c))
		require.Equal(t, text, c.Version)
		_, err := c.Major()
		require.Error(t, err, text)
	}
}

func samplePack() check.Pack {
	return check.Pack{
		Schema: check.PackSchema,
		Checks: []check.Check{
			{
				ID:          "kubernetes/pod.restarting",
				Version:     "1.2.0",
				Title:       "A container keeps restarting",
				Description: "A container restarted more often than the threshold allows.",
				Category:    check.CategoryReliability,
				Class:       "workloads.restarts",
				Severity:    severity.Warning,
				Maturity:    check.MaturityStable,
				Target:      check.Target{Provider: "kubernetes", Type: "core::v1::Pod"},
				Params: map[string]check.Param{
					"restarts": {
						Schema:  action.SchemaProperty{Type: action.SchemaInteger, Minimum: action.Number("1")},
						Default: json.RawMessage(`5`),
					},
					"namespaces": {
						Schema: action.SchemaProperty{
							Type:  action.SchemaArray,
							Items: &action.SchemaProperty{Type: action.SchemaString, MinLength: new(uint64(1))},
						},
						Default: json.RawMessage(`["default","prod"]`),
					},
					"window": {
						Schema: action.SchemaProperty{
							Type: action.SchemaString, Description: "How far back to look", Enum: []string{"1h", "24h"},
						},
						Default: json.RawMessage(`"24h"`),
					},
				},
				Needs: []check.Need{check.NeedBody},
				Each: &check.Each{
					In: "self.body.status.containerStatuses", As: "c", Key: "c.name", Part: "container",
				},
				Clock:    "1m",
				When:     "c.restartCount > params.restarts",
				Evidence: map[string]string{"count": "c.restartCount", "image": "c.image"},
				Message:  "{c.name} restarted {evidence.count} times",
			},
			{
				ID:       "user/node.cordoned",
				Version:  "1.0.0-rc.1",
				Title:    "Node is cordoned",
				Category: check.CategoryAvailability,
				Severity: severity.Info,
				Maturity: check.MaturityIncubating,
				Target:   check.Target{Provider: "kubernetes", Type: "*"},
				When:     "self.facts.unschedulable",
			},
		},
	}
}

const samplePackYAML = `
schema: omniview.checks/v1
checks:
  - id: kubernetes/pod.restarting
    version: 1.2.0
    title: A container keeps restarting
    description: >-
      A container restarted more often than the threshold allows.
    category: reliability
    class: workloads.restarts
    severity: warning
    maturity: stable
    target: { provider: kubernetes, type: core::v1::Pod }
    params:
      restarts:
        schema: { type: integer, minimum: 1 }
        default: 5
      namespaces:
        schema:
          type: array
          items: { type: string, minLength: 1 }
        default: [default, prod]
      window:
        schema: { type: string, description: How far back to look, enum: [1h, 24h] }
        default: 24h
    needs: [body]
    each: { in: self.body.status.containerStatuses, as: c, key: c.name, part: container }
    clock: 1m
    when: c.restartCount > params.restarts
    evidence:
      count: c.restartCount
      image: c.image
    message: "{c.name} restarted {evidence.count} times"
  - id: user/node.cordoned
    version: 1.0.0-rc.1
    title: Node is cordoned
    category: availability
    severity: info
    maturity: incubating
    target: { provider: kubernetes, type: "*" }
    when: self.facts.unschedulable
`

const samplePackJSON = `{
  "schema": "omniview.checks/v1",
  "checks": [
    {
      "id": "kubernetes/pod.restarting",
      "version": "1.2.0",
      "title": "A container keeps restarting",
      "description": "A container restarted more often than the threshold allows.",
      "category": "reliability",
      "class": "workloads.restarts",
      "severity": "warning",
      "maturity": "stable",
      "target": {"provider": "kubernetes", "type": "core::v1::Pod"},
      "params": {
        "restarts": {"schema": {"type": "integer", "minimum": 1}, "default": 5},
        "namespaces": {
          "schema": {"type": "array", "items": {"type": "string", "minLength": 1}},
          "default": ["default","prod"]
        },
        "window": {
          "schema": {"type": "string", "description": "How far back to look", "enum": ["1h", "24h"]},
          "default": "24h"
        }
      },
      "needs": ["body"],
      "each": {"in": "self.body.status.containerStatuses", "as": "c", "key": "c.name", "part": "container"},
      "clock": "1m",
      "when": "c.restartCount > params.restarts",
      "evidence": {"count": "c.restartCount", "image": "c.image"},
      "message": "{c.name} restarted {evidence.count} times"
    },
    {
      "id": "user/node.cordoned",
      "version": "1.0.0-rc.1",
      "title": "Node is cordoned",
      "category": "availability",
      "severity": "info",
      "maturity": "incubating",
      "target": {"provider": "kubernetes", "type": "*"},
      "when": "self.facts.unschedulable"
    }
  ]
}`

func decodeYAML(text string, out any) error {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	decoder.KnownFields(true)
	return decoder.Decode(out)
}

func decodeJSON(text string, out any) error {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}

// A pack is written by hand in YAML. Every field of every type that the engine runs is set here, so a misspelt tag
// shows as an unknown field.
func TestAPackDecodesFromYAML(t *testing.T) {
	var pack check.Pack
	require.NoError(t, decodeYAML(samplePackYAML, &pack))
	require.Equal(t, samplePack(), pack)

	major, err := pack.Checks[0].Major()
	require.NoError(t, err)
	require.Equal(t, 1, major)
}

func TestAPackDecodesFromJSON(t *testing.T) {
	var pack check.Pack
	require.NoError(t, decodeJSON(samplePackJSON, &pack))
	require.Equal(t, samplePack(), pack)
}

func TestAPackRoundTripsThroughYAML(t *testing.T) {
	data, err := yaml.Marshal(samplePack())
	require.NoError(t, err)
	text := string(data)

	// The schema keeps the spelling of its dialect, which a pack author copies from the action contract.
	require.Contains(t, text, "minLength: 1")
	require.NotContains(t, text, "minlength")
	// A check writes only the members it has.
	require.Equal(t, 1, strings.Count(text, "each:"))
	require.Equal(t, 1, strings.Count(text, "clock:"))
	require.Equal(t, 1, strings.Count(text, "needs:"))

	var again check.Pack
	require.NoError(t, decodeYAML(text, &again))
	require.Equal(t, samplePack(), again)
}

func TestAPackRoundTripsThroughJSON(t *testing.T) {
	data, err := json.Marshal(samplePack())
	require.NoError(t, err)

	var again check.Pack
	require.NoError(t, decodeJSON(string(data), &again))
	require.Equal(t, samplePack(), again)

	// The same pack in the two formats is one pack, down to the bytes of its values.
	var fromJSON check.Pack
	require.NoError(t, decodeJSON(samplePackJSON, &fromJSON))
	var fromYAML check.Pack
	require.NoError(t, decodeYAML(samplePackYAML, &fromYAML))
	require.Equal(t, fromJSON, fromYAML)
}

// A check that sets only what it must writes only that.
func TestACheckWritesOnlyTheMembersItHas(t *testing.T) {
	data, err := json.Marshal(samplePack().Checks[1])
	require.NoError(t, err)
	require.JSONEq(t, `{
		"id": "user/node.cordoned", "version": "1.0.0-rc.1", "title": "Node is cordoned",
		"category": "availability", "severity": "info", "maturity": "incubating",
		"target": {"provider": "kubernetes", "type": "*"}, "when": "self.facts.unschedulable"
	}`, string(data))

	data, err = yaml.Marshal(samplePack().Checks[1])
	require.NoError(t, err)
	for _, member := range []string{
		"description:", "class:", "params:", "needs:", "each:", "clock:", "evidence:", "message:",
	} {
		require.NotContains(t, string(data), member)
	}
}

// The params of a check are the properties of one object, so one compiled schema validates the overrides that a person
// gives for a connection, and a default is a value of its own property.
func TestTheParamsOfACheckCompileAsOneActionSchema(t *testing.T) {
	params := samplePack().Checks[0].Params
	properties := make(map[string]action.SchemaProperty, len(params))
	defaults := make(map[string]json.RawMessage, len(params))
	for name, param := range params {
		properties[name] = param.Schema
		defaults[name] = param.Default
	}
	validator, err := action.CompileSchema(action.Schema{Properties: properties, AdditionalProperties: new(false)})
	require.NoError(t, err)

	data, err := json.Marshal(defaults)
	require.NoError(t, err)
	require.NoError(t, validator.ValidateJSON(data), "the defaults satisfy their schemas")
	require.NoError(t, validator.ValidateJSON([]byte(`{"restarts": 12}`)), "an override gives some of the params")

	for name, override := range map[string]string{
		"a value below its minimum":     `{"restarts": 0}`,
		"a value of another type":       `{"restarts": "many"}`,
		"a value outside its enum":      `{"window": "7d"}`,
		"an element below its length":   `{"namespaces": [""]}`,
		"a param the check has not":     `{"threshold": 3}`,
		"a param that is not an object": `[]`,
	} {
		require.Error(t, validator.ValidateJSON([]byte(override)), name)
	}
}

func TestAParamReadsTheSchemaDialectAsJSONDoes(t *testing.T) {
	const text = `
settings:
  schema:
    type: object
    description: Limits of a container
    required: [memory]
    additionalProperties: false
    properties:
      memory: { type: integer, minimum: 0, maximum: 1024 }
      names:
        type: array
        items: { type: string, minLength: 2, enum: [aa, bb] }
  default: { memory: 512, names: [aa] }
`
	var params map[string]check.Param
	require.NoError(t, decodeYAML(text, &params))
	require.Equal(t, map[string]check.Param{"settings": {
		Schema: action.SchemaProperty{
			Type:                 action.SchemaObject,
			Description:          "Limits of a container",
			Required:             []string{"memory"},
			AdditionalProperties: new(false),
			Properties: map[string]action.SchemaProperty{
				"memory": {Type: action.SchemaInteger, Minimum: action.Number("0"), Maximum: action.Number("1024")},
				"names": {
					Type: action.SchemaArray,
					Items: &action.SchemaProperty{
						Type: action.SchemaString, MinLength: new(uint64(2)), Enum: []string{"aa", "bb"},
					},
				},
			},
		},
		Default: json.RawMessage(`{"memory":512,"names":["aa"]}`),
	}}, params)

	// Another document of the same params, in JSON, is the same value.
	data, err := json.Marshal(params)
	require.NoError(t, err)
	var fromJSON map[string]check.Param
	require.NoError(t, decodeJSON(string(data), &fromJSON))
	require.Equal(t, params, fromJSON)
}

func TestAParamRefusesWhatItsSchemaDialectRefuses(t *testing.T) {
	for name, text := range map[string]string{
		"a keyword that the dialect does not have": "x:\n  schema: { type: integer, pattern: a }\n",
		"a type that the dialect does not have":    "x:\n  schema: { type: duration }\n",
		"a schema that is not a mapping":           "x:\n  schema: integer\n",
		"an enum of numbers":                       "x:\n  schema: { type: integer, enum: [1, 2] }\n",
		"a schema with no type":                    "x:\n  schema: {}\n",
		"a bound that is not a number":             "x:\n  schema: { type: integer, minimum: abc }\n",
	} {
		t.Run(name, func(t *testing.T) {
			var params map[string]check.Param
			err := decodeYAML(text, &params)
			require.ErrorContains(t, err, "line 2: the schema of a param: ")
			require.Empty(t, params)
		})
	}
}

func TestAParamRefusesAMemberItDoesNotHave(t *testing.T) {
	var params map[string]check.Param
	err := decodeYAML("x:\n  schema: { type: integer }\n  defualt: 1\n  other: 2\n", &params)
	require.EqualError(t, err, `line 3: a param has a schema and a default, and no member "defualt"`)

	err = decodeYAML("x: 5\n", &params)
	require.Error(t, err, "a param is a mapping")
}

// JSON has no dates, so a default that YAML would read as a timestamp is the text that was written.
func TestAParamDefaultIsTheValueThatWasWritten(t *testing.T) {
	for _, tc := range []struct{ name, yaml, json string }{
		{"a number", "default: 5", `5`},
		{"a number written as text", `default: "5"`, `"5"`},
		{"a decimal", "default: 0.25", `0.25`},
		{"a boolean", "default: true", `true`},
		{"a word that YAML 1.1 reads as a boolean", "default: yes", `"yes"`},
		{"a date", "default: 2024-01-01", `"2024-01-01"`},
		{"a date and time", "default: 2024-01-01T10:00:00Z", `"2024-01-01T10:00:00Z"`},
		{"a duration", "default: 24h", `"24h"`},
		{"a list that has a date", "default: [a, 2024-01-01, 3]", `["a","2024-01-01",3]`},
		{"a mapping that has a date", "default: {since: 2024-01-01}", `{"since":"2024-01-01"}`},
		{"an empty list", "default: []", `[]`},
		{"a null", "default: null", `null`},
		{"text with HTML characters", `default: "<a&b>"`, `"<a&b>"`},
		{"text with a line break", `default: "a\nb"`, `"a\nb"`},
		{"an anchored list", "default: &d [1, 2]", `[1,2]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var param check.Param
			require.NoError(t, yaml.Unmarshal([]byte("schema: { type: string }\n"+tc.yaml+"\n"), &param))
			require.Equal(t, tc.json, string(param.Default))

			// Written as YAML again, it is read back as the same value: a string that looks like a number stays a string.
			data, err := yaml.Marshal(param)
			require.NoError(t, err)
			var again check.Param
			require.NoError(t, yaml.Unmarshal(data, &again))
			require.Equal(t, param, again)
		})
	}
}

// YAML can say what JSON cannot. The param is refused with the line, and a list that contains itself ends the read.
func TestAParamRefusesAValueThatJSONCannotHold(t *testing.T) {
	for name, text := range map[string]string{
		"an infinity":                  "schema: { type: number }\ndefault: .inf\n",
		"a list that contains itself":  "schema: { type: array }\ndefault: &a [*a]\n",
		"a mapping with a list as key": "schema: { type: object }\ndefault: { [a]: 1 }\n",
	} {
		t.Run(name, func(t *testing.T) {
			var param check.Param
			require.ErrorContains(t, yaml.Unmarshal([]byte(text), &param), "line 2: the default of a param: ")
			require.Zero(t, param)
		})
	}
}

// What cannot be a JSON document cannot be written as YAML either, and nothing is written in its place.
func TestAParamThatIsNotJSONCannotBeWrittenAsYAML(t *testing.T) {
	for name, param := range map[string]check.Param{
		"no schema": {},
		"a default that is not JSON": {
			Schema:  action.SchemaProperty{Type: action.SchemaString},
			Default: json.RawMessage(`{"a":`),
		},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := yaml.Marshal(param)
			require.Error(t, err)
			require.Empty(t, data)
		})
	}
}

// FuzzParamRoundTripsThroughYAML reads any text as a param. A param that is read and has a schema is written and read
// again as the same param, and nothing panics, whatever the YAML: anchors, merges, dates, numbers and nesting.
func FuzzParamRoundTripsThroughYAML(f *testing.F) {
	for _, seed := range []string{
		"schema: { type: integer, minimum: 1 }\ndefault: 5\n",
		"schema: { type: array, items: { type: string, minLength: 1 } }\ndefault: [a, 2024-01-01, 3, '4']\n",
		"schema: { type: object, properties: { a: { type: string } }, required: [a], additionalProperties: false }\n" +
			"default: { a: x }\n",
		"schema: { type: string, description: '', enum: [a, b] }\ndefault: a\n",
		"schema: { type: number, minimum: 0.10, maximum: 1e3 }\ndefault: 0.5\n",
		"schema: { type: string }\ndefault: null\n",
		"schema: &s { type: string }\ndefault: *s\n",
		"schema: { type: string }\ndefault: &a [*a]\n",
		"<<: { schema: { type: string } }\ndefault: x\n",
		"schema: { type: string }\ndefault: 9007199254740993\n",
		"schema: { type: string }\ndefault: \"\\u2028 <&>\"\n",
		"schema: { type: string }\nfault: 1\n",
		"- schema\n",
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		var param check.Param
		if err := yaml.Unmarshal([]byte(text), &param); err != nil || param.Schema.Type == "" {
			return
		}
		data, err := yaml.Marshal(param)
		require.NoError(t, err)
		var again check.Param
		require.NoError(t, yaml.Unmarshal(data, &again), string(data))
		require.Equal(t, param, again)
	})
}

func TestAParamWithNoDefaultHasNone(t *testing.T) {
	var param check.Param
	require.NoError(t, yaml.Unmarshal([]byte("schema: { type: string }\n"), &param))
	require.Empty(t, param.Default)

	data, err := yaml.Marshal(param)
	require.NoError(t, err)
	require.NotContains(t, string(data), "default")

	data, err = json.Marshal(param)
	require.NoError(t, err)
	require.JSONEq(t, `{"schema": {"type": "string"}}`, string(data))
}

// Numbers keep the text they have, whatever their size, and are not rounded through a float.
func TestAParamKeepsTheTextOfANumber(t *testing.T) {
	var param check.Param
	require.NoError(t, yaml.Unmarshal([]byte("schema: { type: integer }\ndefault: 9007199254740993\n"), &param))
	require.Equal(t, "9007199254740993", string(param.Default))

	data, err := yaml.Marshal(param)
	require.NoError(t, err)
	require.Contains(t, string(data), "default: 9007199254740993")
	var again check.Param
	require.NoError(t, yaml.Unmarshal(data, &again))
	require.True(t, bytes.Equal(param.Default, again.Default))
}
