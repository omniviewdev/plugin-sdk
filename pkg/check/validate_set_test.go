package check_test

import (
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// plainCheck is a check that breaks no rule and uses none of the optional members.
func plainCheck(i int) check.Check {
	return check.Check{
		ID: "example/c" + strconv.Itoa(i), Version: "1.0.0", Title: "Plain", Description: "",
		Category: check.CategoryHygiene, Class: "", Severity: severity.Info, Maturity: check.MaturitySandbox,
		Target: check.Target{Provider: "example", Type: "*"}, Params: nil, Needs: nil, Bind: nil, Each: nil,
		Clock: "", When: "true", Evidence: nil, Message: "", Fixes: nil, Explains: nil, SameAs: nil, Controls: nil,
		Skill: "", Docs: "", Tests: nil,
	}
}

func plainPack(n int) check.Pack {
	pack := check.Pack{Schema: check.PackSchema, Checks: make([]check.Check, n)}
	for i := range pack.Checks {
		pack.Checks[i] = plainCheck(i)
	}
	return pack
}

type wantIssue struct{ check, field, text string }

// joined is a change to the whole set, and the issues that it must give, all of them and in order.
type joined struct {
	name   string
	change func(pack check.Pack) []check.Pack
	want   []wantIssue
}

func one(change func(p *check.Pack)) func(check.Pack) []check.Pack {
	return func(pack check.Pack) []check.Pack {
		change(&pack)
		return []check.Pack{pack}
	}
}

func TestValidateRefusesWhatJoinsTheChecksOfASet(t *testing.T) {
	const (
		node     = "example/node.not-ready"
		pod      = "example/pod.crash-loop"
		workload = "example/workload.at-risk"
		cycle    = "a cause of its own effect"
		levels   = "reads the findings of a check that reads findings"
	)
	findingsOfSelf := check.Binding{Findings: &check.FindingsBinding{
		Of: "self", Classes: []string{"nodes.*"}, Checks: nil, Severities: nil,
	}}
	rules := []joined{
		{"two checks that explain each other", one(func(p *check.Pack) {
			p.Checks[podCheck].Explains = []check.Explain{{Class: "nodes.condition.not-ready", Via: "owner", Reason: "x"}}
		}), []wantIssue{
			{node, "explains[0].class", cycle}, {pod, "explains[0].class", cycle},
		}},
		{"a check that explains its own class", one(func(p *check.Pack) {
			p.Checks[nodeCheck].Explains[0].Class = "nodes.*"
		}), []wantIssue{{node, "explains[0].class", cycle}}},
		{"a check that reads the findings of itself", one(func(p *check.Pack) {
			p.Checks[podCheck].Bind["risk"] = check.Binding{Findings: &check.FindingsBinding{
				Of: "self", Classes: nil, Checks: nil, Severities: nil,
			}}
		}), []wantIssue{{pod, "bind.*.findings", levels}}},
		{"a check that reads the findings of a check that reads findings", one(func(p *check.Pack) {
			p.Checks[podCheck].Bind["risk"] = findingsOfSelf
			p.Checks[workloadCheck].Bind["problems"].Findings.Checks = []string{pod}
			p.Checks[workloadCheck].Bind["problems"].Findings.Classes = nil
		}), []wantIssue{{workload, "bind.*.findings", levels}}},
		{"two checks with one id in a pack", one(func(p *check.Pack) {
			p.Checks[podCheck].ID = node
		}), []wantIssue{{node, "id", "another check of the set has this id"}}},
		{"two checks with one id in two packs", func(pack check.Pack) []check.Pack {
			return []check.Pack{pack, {Schema: check.PackSchema, Checks: []check.Check{pack.Checks[workloadCheck]}}}
		}, []wantIssue{{workload, "id", "another check of the set has this id"}}},
		{"a schema that is not the pack schema", one(func(p *check.Pack) { p.Schema = "omniview.checks/v2" }),
			[]wantIssue{{"", "packs[0].schema", "the schema of a pack is omniview.checks/v1"}}},
		{"a pack of 129 checks checks the first 128", func(check.Pack) []check.Pack {
			pack := plainPack(check.MaxChecksPerPack + 1)
			pack.Checks[check.MaxChecksPerPack].Severity = severity.Trace
			return []check.Pack{pack}
		}, []wantIssue{{"", "packs[0].checks", "at most 128 checks"}}},
		{"17 packs check the first 16", func(check.Pack) []check.Pack {
			packs := make([]check.Pack, 0, 17)
			for i := range 17 {
				pack := plainPack(1)
				pack.Checks[0].ID = "example/p" + strconv.Itoa(i)
				packs = append(packs, pack)
			}
			packs[16].Checks[0].Severity = severity.Trace
			return packs
		}, []wantIssue{{"", "packs", "at most 16 packs"}}},
		{"a pack with no check", func(check.Pack) []check.Pack {
			return []check.Pack{{Schema: check.PackSchema, Checks: nil}}
		}, []wantIssue{{"", "packs[0].checks", "at least one check"}}},
		{"a pack of another schema holds no id", func(pack check.Pack) []check.Pack {
			skipped := check.Pack{Schema: "omniview.checks/v2", Checks: []check.Check{pack.Checks[workloadCheck]}}
			return []check.Pack{skipped, pack}
		}, []wantIssue{{"", "packs[0].schema", "the schema of a pack"}}},
		{"a check of another schema is in no cycle of causes", func(pack check.Pack) []check.Pack {
			skipped := pack.Checks[podCheck]
			skipped.ID = "example/skipped"
			skipped.Explains = []check.Explain{{Class: "nodes.condition.not-ready", Via: "owner", Reason: "x"}}
			return []check.Pack{pack, {Schema: "omniview.checks/v2", Checks: []check.Check{skipped}}}
		}, []wantIssue{{"", "packs[1].schema", "the schema of a pack"}}},
		{"a check of another schema is no reader of findings", func(pack check.Pack) []check.Pack {
			skipped := pack.Checks[podCheck]
			skipped.ID = "example/skipped"
			skipped.Bind = maps.Clone(skipped.Bind)
			skipped.Bind["risk"] = findingsOfSelf
			pack.Checks[workloadCheck].Bind["problems"].Findings.Checks = []string{skipped.ID}
			pack.Checks[workloadCheck].Bind["problems"].Findings.Classes = nil
			return []check.Pack{pack, {Schema: "omniview.checks/v2", Checks: []check.Check{skipped}}}
		}, []wantIssue{{"", "packs[1].schema", "the schema of a pack"}}},
		{"a check that was refused does not hold its id", one(func(p *check.Pack) {
			p.Checks[podCheck].ID = node
			p.Checks[nodeCheck].Severity = severity.Trace
		}), []wantIssue{{node, "severity", "a finding is not a log line"}}},
		{"a findings binding of a class that a reader has with another severity", one(func(p *check.Pack) {
			p.Checks[podCheck].Bind["risk"] = findingsOfSelf
			p.Checks[workloadCheck].Bind["problems"].Findings.Checks = nil
			p.Checks[workloadCheck].Bind["problems"].Findings.Classes = []string{"workloads.pod.*"}
			p.Checks[workloadCheck].Bind["problems"].Findings.Severities = []severity.Severity{severity.Info}
		}), nil},
		{"a findings binding of a class that a reader has with its severity", one(func(p *check.Pack) {
			p.Checks[podCheck].Bind["risk"] = findingsOfSelf
			p.Checks[workloadCheck].Bind["problems"].Findings.Checks = nil
			p.Checks[workloadCheck].Bind["problems"].Findings.Classes = []string{"workloads.pod.*"}
			p.Checks[workloadCheck].Bind["problems"].Findings.Severities = []severity.Severity{severity.Error}
		}), []wantIssue{{workload, "bind.*.findings", levels}}},
		{"a check of the second pack that has no id", func(pack check.Pack) []check.Pack {
			second := plainPack(1)
			second.Checks[0].ID = ""
			return []check.Pack{pack, second}
		}, []wantIssue{{"packs[1].checks[0]", "id", "<owner>/<name>"}}},
	}
	for _, rule := range rules {
		t.Run(rule.name, func(t *testing.T) {
			issues := check.Validate(owner, rule.change(validPack(t))...)

			require.Len(t, issues, len(rule.want), "%v", issues)
			for i, want := range rule.want {
				require.Equal(t, want.check, issues[i].Check)
				require.Equal(t, want.field, issues[i].Field)
				require.Contains(t, issues[i].Message, want.text)
			}
		})
	}
}

//nolint:lll // one table row per line
func TestValidateAdmitsTheEdgeOfEveryLimit(t *testing.T) {
	admits := []struct {
		name   string
		at     int
		change func(c *check.Check)
	}{
		{"an id of 128 bytes", nodeCheck, func(c *check.Check) { c.ID = "example/" + repeat("a", check.MaxIDBytes-len("example/")) }},
		{"a version of 32 bytes", nodeCheck, func(c *check.Check) { c.Version = "1.0.0-" + repeat("a", check.MaxVersionBytes-len("1.0.0-")) }},
		{"a title of 128 bytes in other scripts", nodeCheck, func(c *check.Check) { c.Title = repeat("é", check.MaxTitleBytes/2) }},
		{"a description of 2048 bytes with new lines", nodeCheck, func(c *check.Check) {
			c.Description = "First line.\nSecond line." + repeat("d", check.MaxDescriptionBytes-len("First line.\nSecond line."))
		}},
		{"a message of 512 bytes", podCheck, func(c *check.Check) { c.Message = repeat("m", check.MaxMessageBytes) }},
		{"a message with doubled braces", podCheck, func(c *check.Check) { c.Message = "{{ {c.name} }} {evidence.restarts}" }},
		{"a class of 128 bytes", workloadCheck, func(c *check.Check) { c.Class = repeat("c", check.MaxClassBytes) }},
		{"a target of one exact type", workloadCheck, func(c *check.Check) { c.Target.Type = "core::v1::Pod" }},
		{"a target of a prefix", workloadCheck, func(c *check.Check) { c.Target.Type = "ec2/*" }},
		{"a clock of one second", podCheck, func(c *check.Check) { c.Clock = "1s" }},
		{"eight evidence values", podCheck, func(c *check.Check) {
			for _, name := range []string{"a", "b", "c", "d", "e", "f", "g"} {
				c.Evidence[name] = "1"
			}
		}},
		{"a param named by 64 bytes", podCheck, func(c *check.Check) { c.Params[repeat("p", check.MaxNameBytes)] = c.Params["restarts"] }},
		{"a param default of 4096 bytes", podCheck, func(c *check.Check) {
			c.Params["long"] = check.Param{
				Schema:  action.SchemaProperty{Type: action.SchemaString},
				Default: []byte(`"` + repeat("x", check.MaxParamDefaultBytes-2) + `"`),
			}
		}},
		{"sixteen bindings", podCheck, func(c *check.Check) {
			for i := range check.MaxBindings - len(c.Bind) {
				relatedBinding(c, "extra"+strconv.Itoa(i))
			}
		}},
		{"a related binding of three hops and 250 nodes", podCheck, func(c *check.Check) {
			r := related(check.MaxRelatedHops)
			r.Max = check.MaxRelatedNodes
			c.Bind["deep"] = check.Binding{Related: r}
		}},
		{"a history of the subject over a month", podCheck, func(c *check.Check) {
			c.Bind["changes"].History.Of = "self"
			c.Bind["changes"].History.Window = "720h"
		}},
		{"a metric window of an hour", podCheck, func(c *check.Check) { c.Bind["working"].Metric.Window = "1h" }},
		{"an events window of a param", podCheck, func(c *check.Check) { c.Bind["warnings"].Events.Window = "params.window" }},
		{"a findings binding of a related binding", workloadCheck, func(c *check.Check) {
			c.Bind["near"] = check.Binding{Related: related(1)}
			c.Bind["problems"].Findings.Of = "near"
		}},
		{"eight fixes", nodeCheck, func(c *check.Check) {
			for i := range check.MaxFixes - len(c.Fixes) {
				c.Fixes = append(c.Fixes, check.Fix{
					ID: "manual" + strconv.Itoa(i), Title: "", Action: nil, Target: "", Params: nil, Verify: nil,
					Rollback: nil, Automation: "", Steps: "docs/a.md",
				})
			}
		}},
		{"a fix id of 128 bytes", nodeCheck, func(c *check.Check) { c.Fixes[2].ID = repeat("f", check.MaxFixIDBytes) }},
		{"an action id of 128 bytes", nodeCheck, func(c *check.Check) { c.Fixes[0].Action.ID = repeat("a", check.MaxActionIDBytes) }},
		{"a fix of 32 params", nodeCheck, func(c *check.Check) {
			c.Fixes[0].Params = map[string]string{}
			for i := range check.MaxFixParams {
				c.Fixes[0].Params["p"+strconv.Itoa(i)] = "1"
			}
		}},
		{"a rollback reason of 256 bytes", nodeCheck, func(c *check.Check) { c.Fixes[1].Rollback.Reason = repeat("r", check.MaxRollbackReasonBytes) }},
		{"eight links of cause", nodeCheck, func(c *check.Check) {
			for range check.MaxExplains - 1 {
				c.Explains = append(c.Explains, c.Explains[0])
			}
		}},
		{"eight same_as classes", nodeCheck, func(c *check.Check) {
			c.SameAs = nil
			for i := range check.MaxSameAs {
				c.SameAs = append(c.SameAs, "alerts.a"+strconv.Itoa(i))
			}
		}},
		{"sixteen controls", nodeCheck, func(c *check.Check) {
			for range check.MaxControls - 1 {
				c.Controls = append(c.Controls, c.Controls[0])
			}
		}},
		{"sixteen fixtures of one kind", nodeCheck, func(c *check.Check) {
			c.Tests.Fires = nil
			for i := range check.MaxTestFiles {
				c.Tests.Fires = append(c.Tests.Fires, "fixtures/f"+strconv.Itoa(i)+".yaml")
			}
		}},
		{"a check with no tests, no docs and no skill", nodeCheck, func(c *check.Check) {
			c.Tests, c.Docs, c.Skill = nil, "", ""
		}},
	}
	for _, admit := range admits {
		t.Run(admit.name, func(t *testing.T) {
			pack := validPack(t)
			admit.change(&pack.Checks[admit.at])

			require.Empty(t, check.Validate(owner, pack))
		})
	}
}

// spread puts checks into packs of the most checks that a pack has.
func spread(checks []check.Check) []check.Pack {
	var packs []check.Pack
	for len(checks) > 0 {
		n := min(len(checks), check.MaxChecksPerPack)
		packs = append(packs, check.Pack{Schema: check.PackSchema, Checks: checks[:n]})
		checks = checks[n:]
	}
	return packs
}

// A set within the caps of the format is never refused for the work that its links take: the analysis of links does
// work in the size of the set and of what the filters name, and never in the product of two lists of checks.
func TestValidateAdmitsAFindingsReaderForEveryCheckThatFiltersForOneThatReadsNothing(t *testing.T) {
	checks := []check.Check{plainCheck(0)}
	checks[0].ID = "example/target"
	for i := 1; i <= 1025; i++ {
		c := plainCheck(i)
		c.Bind = map[string]check.Binding{"f": {Findings: &check.FindingsBinding{
			Of: "self", Classes: nil, Checks: []string{"example/target"}, Severities: nil,
		}}}
		checks = append(checks, c)
	}

	require.Empty(t, check.Validate(owner, spread(checks)...))
}

func TestValidateAdmitsEveryCheckOfTheLargestSetThatExplainsEveryCheckOfAnother(t *testing.T) {
	checks := make([]check.Check, 0, config.MaxCheckPacks*check.MaxChecksPerPack)
	const half = config.MaxCheckPacks * check.MaxChecksPerPack / 2
	for i := range half {
		c := plainCheck(i)
		c.Class = "a.s" + strconv.Itoa(i)
		c.Bind = map[string]check.Binding{"r": {Related: related(1)}}
		for range check.MaxExplains {
			c.Explains = append(c.Explains, check.Explain{Class: "b.*", Via: "r", Reason: "x"})
		}
		checks = append(checks, c)
	}
	for i := half; i < 2*half; i++ {
		c := plainCheck(i)
		c.Class = "b.t" + strconv.Itoa(i)
		checks = append(checks, c)
	}

	require.Empty(t, check.Validate(owner, spread(checks)...))
}

func TestValidateGivesNothingForNoPack(t *testing.T) {
	require.Nil(t, check.Validate(owner))
}

//nolint:lll // one assertion per line
func TestIssueReadsAsTheCheckTheFieldAndTheSentence(t *testing.T) {
	require.Equal(t, "example/a: severity: no", check.Issue{Check: "example/a", Field: "severity", Message: "no", AuthorOnly: false}.Error())
	require.Equal(t, "packs[0].schema: no", check.Issue{Check: "", Field: "packs[0].schema", Message: "no", AuthorOnly: false}.Error())
	require.Equal(t, "and 3 more", check.Issue{Check: "", Field: "", Message: "and 3 more", AuthorOnly: false}.Error())
}

func TestValidateKeepsTheFirstIssuesAndCountsTheRest(t *testing.T) {
	pack := plainPack(100)
	for i := range pack.Checks {
		pack.Checks[i].Severity = severity.Trace
	}

	issues := check.Validate(owner, pack)

	require.Len(t, issues, check.MaxIssues+1)
	for i, issue := range issues[:check.MaxIssues] {
		require.Equal(t, "example/c"+strconv.Itoa(i), issue.Check, "the issues come in the order of the checks")
		require.Equal(t, "severity", issue.Field)
	}
	require.Equal(t, check.Issue{Check: "", Field: "", Message: "and 36 more", AuthorOnly: false}, issues[check.MaxIssues])
}

// What a person fixes first is what refuses the check: the line that counts the issues left out is only an author's
// concern when every issue that it counts is one.
func TestTheLineThatCountsTheRestIsAuthorOnlyWhenEveryIssueItCountsIs(t *testing.T) {
	pack := plainPack(70)
	for i := range pack.Checks {
		pack.Checks[i].Title = ""
	}

	issues := check.Validate(owner, pack)

	require.Len(t, issues, check.MaxIssues+1)
	require.Equal(t, check.Issue{Check: "", Field: "", Message: "and 6 more", AuthorOnly: true}, issues[check.MaxIssues])

	pack.Checks[69].Severity = severity.Trace
	issues = check.Validate(owner, pack)

	require.Equal(t, check.Issue{Check: "", Field: "", Message: "and 7 more", AuthorOnly: false}, issues[check.MaxIssues])
}

func TestAnIssueThatOnlyAnAuthorFixesSaysSo(t *testing.T) {
	pack := validPack(t)
	pack.Checks[nodeCheck].Title = ""
	pack.Checks[podCheck].Severity = severity.Debug

	issues := check.Validate(owner, pack)

	require.Len(t, issues, 2)
	require.True(t, issues[0].AuthorOnly, "a title of no bytes was no breach of the first release")
	require.False(t, issues[1].AuthorOnly, "a severity that is not a problem always was")
}

const problemsGolden = "problems.golden"

func problemsSet(t *testing.T) []check.Pack {
	t.Helper()
	pack, err := check.DecodePack(readTestdata(t, "problems.yaml"))
	require.NoError(t, err)
	return []check.Pack{pack, {Schema: "omniview.checks/v2", Checks: nil}}
}

func render(issues []check.Issue) string {
	var text strings.Builder
	for _, issue := range issues {
		text.WriteString(issue.Error())
		if issue.AuthorOnly {
			text.WriteString("  [author only]")
		}
		text.WriteByte('\n')
	}
	return text.String()
}

// A pack with many problems gives every one of them, once and in the order of the packs, the checks and the fields.
func TestValidateGivesEveryProblemOfAPackInOrder(t *testing.T) {
	issues := check.Validate(owner, problemsSet(t)...)

	require.GreaterOrEqual(t, len(issues), 10)
	want, err := os.ReadFile(filepath.Join("testdata", problemsGolden))
	require.NoError(t, err)
	require.Equal(t, string(want), render(issues))
}

func TestValidateGivesTheSameIssuesInTheSameOrderEveryTime(t *testing.T) {
	packs := problemsSet(t)
	first := render(check.Validate(owner, packs...))
	require.NotEmpty(t, first)
	for range 25 {
		require.Equal(t, first, render(check.Validate(owner, packs...)))
	}
}

// A pack is not trusted and an issue is shown to people and written to logs: no text that a pack chose reaches one,
// not as a value and not as a name.
//
//nolint:lll // one member per line
func TestAnIssueQuotesNothingThatThePackChose(t *testing.T) {
	const sentinel = "SENTINEL"
	pack := validPack(t)
	bad := sentinel + "\u202e\x00"
	pack.Checks[podCheck] = check.Check{
		ID: sentinel + "/" + sentinel, Version: sentinel, Title: bad, Description: bad, Category: sentinel,
		Class: sentinel + " ", Severity: sentinel, Maturity: sentinel,
		Target: check.Target{Provider: bad, Type: sentinel + "*" + sentinel},
		Params: map[string]check.Param{sentinel + "-p": {Schema: action.SchemaProperty{Type: sentinel}, Default: []byte(sentinel)}},
		Needs:  []check.Need{sentinel},
		Bind: map[string]check.Binding{
			sentinel + "-a": {},
			sentinel + "_h": {History: &check.History{Of: sentinel, Field: bad, Window: sentinel, Kind: sentinel}},
			sentinel + "_m": {Metric: &check.Metric{Signal: bad, Aggregate: sentinel, Window: sentinel}},
			sentinel + "_e": {Events: &check.Events{Reasons: []string{bad}, Severities: []severity.Severity{sentinel}, Window: sentinel}},
			sentinel + "_f": {Findings: &check.FindingsBinding{
				Of: sentinel, Classes: []string{sentinel}, Checks: []string{sentinel}, Severities: []severity.Severity{sentinel},
			}},
			sentinel + "_d": {Detector: &check.Detector{Name: bad}},
			sentinel + "_r": {Related: &check.Related{
				Follow: []check.Hop{{Rel: bad, Dir: sentinel, Type: bad}}, Max: -1,
			}},
		},
		Each:     &check.Each{In: "x", As: sentinel + "-", Key: "", Part: bad},
		Clock:    sentinel,
		When:     "",
		Evidence: map[string]string{sentinel + "-e": "1"},
		Message:  "{" + sentinel + "} }",
		Fixes: []check.Fix{{
			ID: bad, Title: bad, Action: &check.ActionRef{Plugin: sentinel, ID: bad}, Target: sentinel,
			Params: map[string]string{bad: "1"}, Verify: &check.Verify{Within: sentinel},
			Rollback: &check.Rollback{
				Action: &check.ActionRef{Plugin: "omniview", ID: sentinel}, Target: sentinel, Params: nil, None: true, Reason: bad,
			},
			Automation: sentinel, Steps: sentinel,
		}},
		Explains: []check.Explain{{Class: sentinel + "*", Via: sentinel, Reason: bad}},
		SameAs:   []string{sentinel + " "},
		Controls: []check.Control{{Framework: bad, ID: bad}},
		Skill:    bad, Docs: sentinel, Tests: &check.Tests{Fires: []string{sentinel}, Clears: []string{bad}, Unknown: nil},
	}

	for _, ownerArgument := range []string{owner, sentinel} {
		issues := check.Validate(ownerArgument, pack)

		require.Greater(t, len(issues), 40, "the pack breaks many rules")
		require.LessOrEqual(t, len(issues), check.MaxIssues, "no issue is left out of what this test reads")
		for _, issue := range issues {
			text := strings.ToLower(issue.Error())
			require.NotContains(t, text, "sentinel", issue.Field)
			require.NotContains(t, text, "\u202e")
			require.NotContains(t, text, "\x00")
		}
	}
}
