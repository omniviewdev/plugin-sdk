package check_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

const (
	// owner is the plugin that ships testdata/valid.yaml.
	owner = "example"
	// The checks of testdata/valid.yaml, by position.
	nodeCheck     = 0
	podCheck      = 1
	workloadCheck = 2
)

// validPack is testdata/valid.yaml: three checks that use every member of the format and break no rule.
func validPack(t *testing.T) check.Pack {
	t.Helper()
	pack, err := check.DecodePack(readTestdata(t, "valid.yaml"))
	require.NoError(t, err)
	return pack
}

func fields(issues []check.Issue) []string {
	names := make([]string, 0, len(issues))
	for _, issue := range issues {
		names = append(names, issue.Field)
	}
	return names
}

func TestTheValidPackBreaksNoRule(t *testing.T) {
	require.Empty(t, check.Validate(owner, validPack(t)))
}

func TestTheValidPackOfAPersonIsOwnedByUser(t *testing.T) {
	pack := validPack(t)
	for i := range pack.Checks {
		pack.Checks[i].ID = "user/" + strings.TrimPrefix(pack.Checks[i].ID, "example/")
	}
	require.Empty(t, check.Validate("user", pack))

	issues := check.Validate(owner, pack)
	require.NotEmpty(t, issues)
	require.Equal(t, "id", issues[0].Field)
	require.Contains(t, issues[0].Message, "the plugin that ships it, example")
}

func TestAnOwnerThatIsNoPluginIsRefusedOnce(t *testing.T) {
	issues := check.Validate("Bad_Owner", validPack(t))
	require.Len(t, issues, 1)
	require.Equal(t, check.Issue{
		Check: "", Field: "owner", Message: "the owner is the id of a plugin, or user", AuthorOnly: false,
	}, issues[0])
}

// refusal is a change to one check of the valid pack and the issue that it must give. The issue is the only one that
// the change gives, unless also lists the fields of the others, in order after it.
type refusal struct {
	name   string
	at     int
	change func(c *check.Check)
	// label is the Check of the issue. It is the id of the check before the change when empty.
	label  string
	field  string
	text   string
	author bool
	also   []string
}

// unnamedNode is what an issue calls the node check of the valid pack when its id is not well formed.
const unnamedNode = "packs[0].checks[0]"

func repeat(unit string, n int) string { return strings.Repeat(unit, n) }

func related(hops int) *check.Related {
	follow := make([]check.Hop, hops)
	for i := range follow {
		follow[i] = check.Hop{Rel: "owns", Dir: check.DirectionIn, Type: ""}
	}
	return &check.Related{Follow: follow, Max: 0}
}

func relatedBinding(c *check.Check, name string) {
	c.Bind[name] = check.Binding{Related: related(1)}
}

//nolint:lll // one table row per line
func TestValidateRefusesEveryRule(t *testing.T) {
	const noText = ""
	rules := []refusal{
		// Identity.
		{"id without an owner", nodeCheck, func(c *check.Check) { c.ID = "widget" }, unnamedNode, "id", "<owner>/<name>", false, nil},
		{"id with no name", nodeCheck, func(c *check.Check) { c.ID = "example/" }, unnamedNode, "id", "<owner>/<name>", false, nil},
		{"id of another owner", nodeCheck, func(c *check.Check) { c.ID = "other/widget" }, "other/widget", "id", "the plugin that ships it, example", false, nil},
		{"id name in upper case", nodeCheck, func(c *check.Check) { c.ID = "example/Widget" }, unnamedNode, "id", "lower case letters, digits, dots and hyphens", true, nil},
		{"id of 129 bytes", nodeCheck, func(c *check.Check) { c.ID = "example/" + repeat("a", check.MaxIDBytes-len("example/")+1) }, unnamedNode, "id", "at most 128 bytes", true, nil},
		{"version that is not semver", nodeCheck, func(c *check.Check) { c.Version = "1" }, noText, "version", "semantic version", false, nil},
		{"version of 33 bytes", nodeCheck, func(c *check.Check) { c.Version = "1.0.0-" + repeat("a", check.MaxVersionBytes-len("1.0.0-")+1) }, noText, "version", "at most 32 bytes", true, nil},
		{"title that is empty", nodeCheck, func(c *check.Check) { c.Title = "" }, noText, "title", "1 to 128 bytes", true, nil},
		{"title of 129 bytes", nodeCheck, func(c *check.Check) { c.Title = repeat("t", check.MaxTitleBytes+1) }, noText, "title", "1 to 128 bytes", true, nil},
		{"title with a control character", nodeCheck, func(c *check.Check) { c.Title = "Node\x07 down" }, noText, "title", "no control or format character", true, nil},
		{"title with a bidirectional override", nodeCheck, func(c *check.Check) { c.Title = "Node \u202edown" }, noText, "title", "no control or format character", true, nil},
		{"title that is not UTF-8", nodeCheck, func(c *check.Check) { c.Title = "Node \xff" }, noText, "title", "valid UTF-8", true, nil},
		{"description of 2049 bytes", nodeCheck, func(c *check.Check) { c.Description = repeat("d", check.MaxDescriptionBytes+1) }, noText, "description", "at most 2048 bytes", true, nil},
		{"description with a zero-width joiner", nodeCheck, func(c *check.Check) { c.Description = "a\u200db" }, noText, "description", "no control or format character", true, nil},
		{"category", nodeCheck, func(c *check.Check) { c.Category = "cost" }, noText, "category", "the category of a check is one of", false, nil},
		{"severity trace", nodeCheck, func(c *check.Check) { c.Severity = severity.Trace }, noText, "severity", "a finding is not a log line", false, nil},
		{"severity debug", nodeCheck, func(c *check.Check) { c.Severity = severity.Debug }, noText, "severity", "a finding is not a log line", false, nil},
		{"severity unset", nodeCheck, func(c *check.Check) { c.Severity = "" }, noText, "severity", "info, warning, error or fatal", false, nil},
		{"maturity", nodeCheck, func(c *check.Check) { c.Maturity = "beta" }, noText, "maturity", "the maturity of a check is one of", false, []string{"fixes[0].automation"}},
		{"class in upper case", workloadCheck, func(c *check.Check) { c.Class = "Workloads.Risk" }, noText, "class", "lower case letters, digits and hyphens", true, nil},
		{"class with an empty word", workloadCheck, func(c *check.Check) { c.Class = "workloads..risk" }, noText, "class", "lower case letters, digits and hyphens", true, nil},
		{"class of 129 bytes", workloadCheck, func(c *check.Check) { c.Class = repeat("c", check.MaxClassBytes+1) }, noText, "class", "at most 128 bytes", true, nil},
		{"target without a provider", workloadCheck, func(c *check.Check) { c.Target.Provider = "" }, noText, "target", "a provider and a type", false, nil},
		{"target with a glob in the middle", workloadCheck, func(c *check.Check) { c.Target.Type = "a*b" }, noText, "target", "a provider and a type", false, nil},
		{"target glob without a prefix", workloadCheck, func(c *check.Check) { c.Target.Type = "/*" }, noText, "target", "a provider and a type", false, nil},
		{"target provider with a control character", workloadCheck, func(c *check.Check) { c.Target.Provider = "exa\nmple" }, noText, "target.provider", "no space, control or format character", true, nil},
		{"target type of 257 bytes", workloadCheck, func(c *check.Check) { c.Target.Type = repeat("t", check.MaxTypeBytes+1) }, noText, "target.type", "1 to 256 bytes", true, nil},

		// Params.
		{"param name", podCheck, func(c *check.Check) { c.Params["max-count"] = c.Params["restarts"] }, noText, "params.*", "a plain name", false, nil},
		{"param name of 65 bytes", podCheck, func(c *check.Check) { c.Params[repeat("p", check.MaxNameBytes+1)] = c.Params["restarts"] }, noText, "params.*", "at most 64 bytes", true, nil},
		{"param with no schema", podCheck, func(c *check.Check) { c.Params["bare"] = check.Param{} }, noText, "params.*.schema", "a param has a schema", false, nil},
		{"param schema of an unknown type", podCheck, func(c *check.Check) {
			c.Params["odd"] = check.Param{Schema: action.SchemaProperty{Type: "tuple"}, Default: nil}
		}, noText, "params.*.schema", "not valid in the schema dialect", false, nil},
		{"param schema with a title", podCheck, func(c *check.Check) {
			p := c.Params["restarts"]
			p.Schema.Title = "Restarts"
			c.Params["restarts"] = p
		}, noText, "params.*.schema", "no title or default", false, nil},
		{"param default of the wrong type", podCheck, func(c *check.Check) {
			p := c.Params["restarts"]
			p.Default = []byte(`"three"`)
			c.Params["restarts"] = p
		}, noText, "params.*.default", "satisfy its schema", false, nil},
		{"param default below its minimum", podCheck, func(c *check.Check) {
			p := c.Params["restarts"]
			p.Default = []byte("0")
			c.Params["restarts"] = p
		}, noText, "params.*.default", "satisfy its schema", false, nil},
		{"param default that is not JSON", podCheck, func(c *check.Check) {
			p := c.Params["restarts"]
			p.Default = []byte("{")
			c.Params["restarts"] = p
		}, noText, "params.*.default", "satisfy its schema", false, nil},
		{"param default of 4097 bytes", podCheck, func(c *check.Check) {
			c.Params["long"] = check.Param{
				Schema:  action.SchemaProperty{Type: action.SchemaString},
				Default: []byte(`"` + repeat("x", check.MaxParamDefaultBytes) + `"`),
			}
		}, noText, "params.*.default", "at most 4096 bytes", true, nil},
		{"param default of 4097 bytes that does not satisfy its schema", podCheck, func(c *check.Check) {
			c.Params["long"] = check.Param{
				Schema:  action.SchemaProperty{Type: action.SchemaInteger},
				Default: []byte(`"` + repeat("x", check.MaxParamDefaultBytes) + `"`),
			}
		}, noText, "params.*.default", "at most 4096 bytes", true, []string{"params.*.default"}},

		// Needs, each, clock.
		{"need that is no input", workloadCheck, func(c *check.Check) { c.Needs = []check.Need{"related"} }, noText, "needs", "the one input", false, nil},
		{"each variable named self", podCheck, func(c *check.Check) { c.Each.As = "self" }, noText, "each.as", "a plain name other than self, params, now and evidence", false, []string{"message"}},
		{"each variable named evidence", podCheck, func(c *check.Check) { c.Each.As = "evidence" }, noText, "each.as", "a plain name other than self, params, now and evidence", false, []string{"message"}},
		{"each variable that is no name", podCheck, func(c *check.Check) { c.Each.As = "1c" }, noText, "each.as", "a plain name", false, []string{"message"}},
		{"each part of 257 bytes", podCheck, func(c *check.Check) { c.Each.Part = repeat("p", 257) }, noText, "each.part", "at most 256 bytes", false, nil},
		{"clock that is not a duration", podCheck, func(c *check.Check) { c.Clock = "soon" }, noText, "clock", "a clock is a duration", false, nil},
		{"clock under a second", podCheck, func(c *check.Check) { c.Clock = "999ms" }, noText, "clock", "a clock is at least 1s", false, nil},

		// Evidence and message.
		{"nine evidence values", podCheck, func(c *check.Check) {
			for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
				c.Evidence[name] = "1"
			}
		}, noText, "evidence", "at most 8 evidence values", false, nil},
		{"evidence name", podCheck, func(c *check.Check) { c.Evidence["a-b"] = "1" }, noText, "evidence.*", "a plain name", false, nil},
		{"message names no evidence", podCheck, func(c *check.Check) { c.Message = "{evidence.nope}" }, noText, "message", "evidence value that the check does not have", false, nil},
		{"message evidence path", podCheck, func(c *check.Check) { c.Message = "{evidence.restarts.x}" }, noText, "message", "names one value", false, nil},
		{"message root", podCheck, func(c *check.Check) { c.Message = "{params.restarts}" }, noText, "message", "reads evidence, self or the variable of each", false, nil},
		{"message path", podCheck, func(c *check.Check) { c.Message = "{self.facts[0]}" }, noText, "message", "a path of names separated by dots", false, nil},
		{"message not closed", podCheck, func(c *check.Check) { c.Message = "a {evidence.restarts" }, noText, "message", "is not closed", false, nil},
		{"message stray brace", podCheck, func(c *check.Check) { c.Message = "a } b" }, noText, "message", "has no { before it", false, nil},
		{"message of 513 bytes", podCheck, func(c *check.Check) { c.Message = repeat("m", check.MaxMessageBytes+1) }, noText, "message", "at most 512 bytes", true, nil},
		{"message with a control character", podCheck, func(c *check.Check) { c.Message = "a\tb" }, noText, "message", "no control or format character", true, nil},

		// Bindings.
		{"seventeen bindings", podCheck, func(c *check.Check) {
			for i := range check.MaxBindings {
				relatedBinding(c, "extra"+strconv.Itoa(i))
			}
		}, noText, "bind", "at most 16 bindings", false, nil},
		{"binding named self", podCheck, func(c *check.Check) { relatedBinding(c, "self") }, noText, "bind.*", "a plain name other than", false, nil},
		{"binding named params", podCheck, func(c *check.Check) { relatedBinding(c, "params") }, noText, "bind.*", "a plain name other than", false, nil},
		{"binding named now", podCheck, func(c *check.Check) { relatedBinding(c, "now") }, noText, "bind.*", "a plain name other than", false, nil},
		{"binding named evidence", podCheck, func(c *check.Check) { relatedBinding(c, "evidence") }, noText, "bind.*", "a plain name other than", false, nil},
		{"binding named as the each variable", podCheck, func(c *check.Check) { relatedBinding(c, "c") }, noText, "bind.*", "a plain name other than", false, nil},
		{"binding named with a dash", podCheck, func(c *check.Check) { relatedBinding(c, "a-b") }, noText, "bind.*", "a plain name", false, nil},
		{"binding named as a CEL word", podCheck, func(c *check.Check) { relatedBinding(c, "true") }, noText, "bind.*", "not a word that CEL keeps", false, nil},
		{"binding name of 65 bytes", podCheck, func(c *check.Check) { relatedBinding(c, repeat("b", check.MaxNameBytes+1)) }, noText, "bind.*", "at most 64 bytes", false, nil},
		{"a second history binding", podCheck, func(c *check.Check) {
			c.Bind["more"] = check.Binding{History: &check.History{Of: "self", Field: "spec.x", Window: "1h", Kind: check.HistoryCount}}
		}, noText, "bind.*.history", "one history binding", false, nil},
		{"binding that declares nothing", podCheck, func(c *check.Check) { c.Bind["empty"] = check.Binding{} }, noText, "bind.*", "exactly one of", false, nil},
		{"binding that declares two kinds", podCheck, func(c *check.Check) {
			c.Bind["two"] = check.Binding{Related: related(1), Detector: &check.Detector{Name: "x"}}
		}, noText, "bind.*", "exactly one of", false, nil},

		{"related with no hop", podCheck, func(c *check.Check) { c.Bind["r"] = check.Binding{Related: related(0)} }, noText, "bind.*.related.follow", "1 to 3 hops", false, nil},
		{"related with four hops", podCheck, func(c *check.Check) { c.Bind["r"] = check.Binding{Related: related(check.MaxRelatedHops + 1)} }, noText, "bind.*.related.follow", "1 to 3 hops", false, nil},
		{"related hop with no relationship", podCheck, func(c *check.Check) {
			r := related(1)
			r.Follow[0].Rel = ""
			c.Bind["r"] = check.Binding{Related: r}
		}, noText, "bind.*.related.follow[0].rel", "a relationship type", false, nil},
		{"related hop with a bad direction", podCheck, func(c *check.Check) {
			r := related(1)
			r.Follow[0].Dir = "sideways"
			c.Bind["r"] = check.Binding{Related: r}
		}, noText, "bind.*.related.follow[0].dir", "in or out", false, nil},
		{"related hop with a type that holds a space", podCheck, func(c *check.Check) {
			r := related(1)
			r.Follow[0].Type = "a b"
			c.Bind["r"] = check.Binding{Related: r}
		}, noText, "bind.*.related.follow[0].type", "no space, control or format character", false, nil},
		{"related of 251 nodes", podCheck, func(c *check.Check) {
			r := related(1)
			r.Max = check.MaxRelatedNodes + 1
			c.Bind["r"] = check.Binding{Related: r}
		}, noText, "bind.*.related.max", "at most 250 nodes", false, nil},
		{"related of negative size", podCheck, func(c *check.Check) {
			r := related(1)
			r.Max = -1
			c.Bind["r"] = check.Binding{Related: r}
		}, noText, "bind.*.related.max", "at most 250 nodes", false, nil},

		{"history of nothing", podCheck, func(c *check.Check) { c.Bind["changes"].History.Of = "missing" }, noText, "bind.*.history.of", "self or a related binding", false, nil},
		{"history of a binding that is not related", podCheck, func(c *check.Check) { c.Bind["changes"].History.Of = "working" }, noText, "bind.*.history.of", "self or a related binding", false, nil},
		{"history with no field", podCheck, func(c *check.Check) { c.Bind["changes"].History.Field = "" }, noText, "bind.*.history.field", "a path of the body", false, nil},
		{"history field with a control character", podCheck, func(c *check.Check) { c.Bind["changes"].History.Field = "spec\x00" }, noText, "bind.*.history.field", "a path of the body", false, nil},
		{"history window that is no duration", podCheck, func(c *check.Check) { c.Bind["changes"].History.Window = "soon" }, noText, "bind.*.history.window", "a duration such as 24h, or params.<name>", false, nil},
		{"history window of zero", podCheck, func(c *check.Check) { c.Bind["changes"].History.Window = "0s" }, noText, "bind.*.history.window", "a duration such as 24h, or params.<name>", false, nil},
		{"history window of a param that is missing", podCheck, func(c *check.Check) { c.Bind["changes"].History.Window = "params.nope" }, noText, "bind.*.history.window", "a param of the check that is a string", false, nil},
		{"history window of a param that is no string", podCheck, func(c *check.Check) { c.Bind["changes"].History.Window = "params.restarts" }, noText, "bind.*.history.window", "a param of the check that is a string", false, nil},
		{"history kind", podCheck, func(c *check.Check) { c.Bind["changes"].History.Kind = "diff" }, noText, "bind.*.history.kind", "changes, count or versions", false, nil},

		{"metric with no signal", podCheck, func(c *check.Check) { c.Bind["working"].Metric.Signal = "" }, noText, "bind.*.metric.signal", "the name of a signal", false, nil},
		{"metric signal with a space", podCheck, func(c *check.Check) { c.Bind["working"].Metric.Signal = "a b" }, noText, "bind.*.metric.signal", "the name of a signal", false, nil},
		{"metric aggregate", podCheck, func(c *check.Check) { c.Bind["working"].Metric.Aggregate = "median" }, noText, "bind.*.metric.aggregate", "current, last, min, max, avg or rate", false, nil},
		{"metric window of two hours", podCheck, func(c *check.Check) { c.Bind["working"].Metric.Window = "2h" }, noText, "bind.*.metric.window", "at most 1h0m0s", false, nil},
		{"metric window that is no duration", podCheck, func(c *check.Check) { c.Bind["working"].Metric.Window = "x" }, noText, "bind.*.metric.window", "a duration such as 15m, or params.<name>", false, nil},
		{"metric window of a param whose default is two hours", podCheck, func(c *check.Check) {
			c.Params["window"] = check.Param{Schema: action.SchemaProperty{Type: action.SchemaString}, Default: []byte(`"2h"`)}
			c.Bind["working"].Metric.Window = "params.window"
		}, noText, "bind.*.metric.window", "at most 1h0m0s", false, nil},
		{"current value with a window", podCheck, func(c *check.Check) { c.Bind["now_value"].Metric.Window = "5m" }, noText, "bind.*.metric.window", "the current value has no window", false, nil},
		{"aggregate with no window", podCheck, func(c *check.Check) { c.Bind["working"].Metric.Window = "" }, noText, "bind.*.metric.window", "needs a window", false, nil},

		{"events with no window", podCheck, func(c *check.Check) { c.Bind["warnings"].Events.Window = "" }, noText, "bind.*.events.window", "a duration such as 15m, or params.<name>", false, nil},
		{"events window of two hours", podCheck, func(c *check.Check) { c.Bind["warnings"].Events.Window = "2h" }, noText, "bind.*.events.window", "at most 1h0m0s", false, nil},
		{"events severity", podCheck, func(c *check.Check) { c.Bind["warnings"].Events.Severities = []severity.Severity{"loud"} }, noText, "bind.*.events.severities", "a step of the severity scale", false, nil},
		{"events reason with a space", podCheck, func(c *check.Check) { c.Bind["warnings"].Events.Reasons = []string{"Back Off"} }, noText, "bind.*.events.reasons", "no space, control or format character", false, nil},
		{"events with 17 reasons", podCheck, func(c *check.Check) {
			c.Bind["warnings"].Events.Reasons = make([]string, check.MaxFilterItems+1)
			for i := range c.Bind["warnings"].Events.Reasons {
				c.Bind["warnings"].Events.Reasons[i] = "R" + strconv.Itoa(i)
			}
		}, noText, "bind.*.events.reasons", "at most 16", false, nil},

		{"findings of nothing", workloadCheck, func(c *check.Check) { c.Bind["problems"].Findings.Of = "missing" }, noText, "bind.*.findings.of", "self or a related binding", false, nil},
		{"findings class that is a bad pattern", workloadCheck, func(c *check.Check) { c.Bind["problems"].Findings.Classes = []string{"Nodes.*"} }, noText, "bind.*.findings.classes", "a class, or a prefix that ends in .*", false, nil},
		{"findings check id that is bad", workloadCheck, func(c *check.Check) { c.Bind["problems"].Findings.Checks = []string{"nobody"} }, noText, "bind.*.findings.checks", "the id of a check", false, nil},
		{"findings severity", workloadCheck, func(c *check.Check) { c.Bind["problems"].Findings.Severities = []severity.Severity{"loud"} }, noText, "bind.*.findings.severities", "a step of the severity scale", false, nil},
		{"detector with no name", nodeCheck, func(c *check.Check) { c.Bind["drift"].Detector.Name = "" }, noText, "bind.*.detector.name", "the name of a detector", false, nil},
		{"detector name in upper case", nodeCheck, func(c *check.Check) { c.Bind["drift"].Detector.Name = "Drift" }, noText, "bind.*.detector.name", "the name of a detector", false, nil},
	}
	rules = append(rules, fixRefusals()...)
	rules = append(rules, linkRefusals()...)
	for _, rule := range rules {
		t.Run(rule.name, func(t *testing.T) {
			pack := validPack(t)
			id := pack.Checks[rule.at].ID
			rule.change(&pack.Checks[rule.at])
			label := rule.label
			if label == "" {
				label = id
			}

			issues := check.Validate(owner, pack)

			require.Equal(t, append([]string{rule.field}, rule.also...), fields(issues), "%v", issues)
			require.Equal(t, label, issues[0].Check)
			require.Contains(t, issues[0].Message, rule.text)
			require.Equal(t, rule.author, issues[0].AuthorOnly, "AuthorOnly")
		})
	}
}
