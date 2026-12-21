package check_test

import (
	"strconv"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// fixRefusals are the rules of fixes. The valid pack's node check has three fixes: an action fix that is eligible for
// automation with a rollback (0), an action fix of a host action with no rollback (1) and a manual fix (2).
//
//nolint:lll // one table row per line
func fixRefusals() []refusal {
	const noText = ""
	fix := func(c *check.Check, i int) *check.Fix { return &c.Fixes[i] }
	manualFix := func(id string) check.Fix {
		return check.Fix{
			ID: id, Title: "", Action: nil, Target: "", Params: nil, Verify: nil, Rollback: nil, Automation: "",
			Steps: "docs/node-not-ready.md",
		}
	}
	return []refusal{
		{"nine fixes", nodeCheck, func(c *check.Check) {
			for i := range check.MaxFixes {
				c.Fixes = append(c.Fixes, manualFix("manual"+strconv.Itoa(i)))
			}
		}, noText, "fixes", "at most 8 fixes", false, nil},
		{"fix with no id", nodeCheck, func(c *check.Check) { fix(c, 2).ID = "" }, noText, "fixes[2].id", "the id of a fix", false, nil},
		{"fix id in upper case", nodeCheck, func(c *check.Check) { fix(c, 2).ID = "Read" }, noText, "fixes[2].id", "the id of a fix", false, nil},
		{"fix id of 129 bytes", nodeCheck, func(c *check.Check) { fix(c, 2).ID = repeat("f", check.MaxFixIDBytes+1) }, noText, "fixes[2].id", "at most 128 bytes", false, nil},
		{"fix id that another fix has", nodeCheck, func(c *check.Check) { fix(c, 2).ID = "cordon" }, noText, "fixes[2].id", "another fix of the check has this id", false, nil},
		{"fix title of 129 bytes", nodeCheck, func(c *check.Check) { fix(c, 2).Title = repeat("t", check.MaxTitleBytes+1) }, noText, "fixes[2].title", "at most 128 bytes", false, nil},
		{"fix title with a control character", nodeCheck, func(c *check.Check) { fix(c, 2).Title = "a\x1bb" }, noText, "fixes[2].title", "no control or format character", false, nil},
		{"fix with an action and steps", nodeCheck, func(c *check.Check) { fix(c, 0).Steps = "docs/node-not-ready.md" }, noText, "fixes[0]", "exactly one of action or steps", false, nil},
		{"fix with neither", nodeCheck, func(c *check.Check) { fix(c, 2).Steps = "" }, noText, "fixes[2]", "exactly one of action or steps", false, nil},
		{"action with no plugin", nodeCheck, func(c *check.Check) { fix(c, 0).Action.Plugin = "" }, noText, "fixes[0].action.plugin", "the id of a plugin, or omniview", false, nil},
		{"action of a plugin id that is bad", nodeCheck, func(c *check.Check) { fix(c, 0).Action.Plugin = "Bad_Plugin" }, noText, "fixes[0].action.plugin", "the id of a plugin, or omniview", false, nil},
		{"action with no id", nodeCheck, func(c *check.Check) { fix(c, 0).Action.ID = "" }, noText, "fixes[0].action.id", "1 to 128 bytes", false, nil},
		{"action id of 129 bytes", nodeCheck, func(c *check.Check) { fix(c, 0).Action.ID = repeat("a", check.MaxActionIDBytes+1) }, noText, "fixes[0].action.id", "1 to 128 bytes", false, nil},
		{"action id with a space", nodeCheck, func(c *check.Check) { fix(c, 0).Action.ID = "node cordon" }, noText, "fixes[0].action.id", "no space, control or format character", false, nil},
		{"host action id that is no host id", nodeCheck, func(c *check.Check) { fix(c, 1).Action.ID = "omniview/nope" }, noText, "fixes[1].action.id", "omniview/<area>.<verb>.v<major>", false, nil},
		{"host action id without the prefix", nodeCheck, func(c *check.Check) { fix(c, 1).Action.ID = "resource.delete.v1" }, noText, "fixes[1].action.id", "omniview/<area>.<verb>.v<major>", false, nil},
		{"target that is no binding", nodeCheck, func(c *check.Check) { fix(c, 0).Target = "nope" }, noText, "fixes[0].target", "self or a related binding", false, nil},
		{"target that is not a related binding", nodeCheck, func(c *check.Check) { fix(c, 0).Target = "drift" }, noText, "fixes[0].target", "self or a related binding", false, nil},
		{"33 params", nodeCheck, func(c *check.Check) {
			fix(c, 0).Params = map[string]string{}
			for i := range check.MaxFixParams + 1 {
				fix(c, 0).Params["p"+strconv.Itoa(i)] = "1"
			}
		}, noText, "fixes[0].params", "at most 32 params", false, nil},
		{"param name with a space", nodeCheck, func(c *check.Check) { fix(c, 0).Params = map[string]string{"a b": "1"} }, noText, "fixes[0].params.*", "no space, control or format character", false, nil},
		{"verify that is no duration", nodeCheck, func(c *check.Check) { fix(c, 0).Verify.Within = "soon" }, noText, "fixes[0].verify.within", "a duration such as 10m", false, nil},
		{"verify of zero", nodeCheck, func(c *check.Check) { fix(c, 0).Verify.Within = "0s" }, noText, "fixes[0].verify.within", "a duration such as 10m", false, nil},
		{"rollback of an action and none", nodeCheck, func(c *check.Check) { fix(c, 0).Rollback.None = true }, noText, "fixes[0].rollback", "an action, or none with a reason", false, []string{"fixes[0].rollback.reason", "fixes[0].automation"}},
		{"rollback of neither", nodeCheck, func(c *check.Check) { fix(c, 0).Rollback.Action = nil }, noText, "fixes[0].rollback", "an action, or none with a reason", false, []string{"fixes[0].automation"}},
		{"rollback of none with no reason", nodeCheck, func(c *check.Check) { fix(c, 1).Rollback.Reason = "" }, noText, "fixes[1].rollback.reason", "says why", false, nil},
		{"rollback reason of 257 bytes", nodeCheck, func(c *check.Check) { fix(c, 1).Rollback.Reason = repeat("r", check.MaxRollbackReasonBytes+1) }, noText, "fixes[1].rollback.reason", "1 to 256 bytes", false, nil},
		{"rollback reason with a control character", nodeCheck, func(c *check.Check) { fix(c, 1).Rollback.Reason = "gone\x00" }, noText, "fixes[1].rollback.reason", "no control or format character", false, nil},
		{"rollback of an action with a reason", nodeCheck, func(c *check.Check) { fix(c, 0).Rollback.Reason = "because" }, noText, "fixes[0].rollback.reason", "only with none", false, nil},
		{"rollback of none with an action", nodeCheck, func(c *check.Check) { fix(c, 1).Rollback.Action = fix(c, 0).Action }, noText, "fixes[1].rollback", "an action, or none with a reason", false, nil},
		{"rollback action of a bad plugin id", nodeCheck, func(c *check.Check) { fix(c, 0).Rollback.Action.Plugin = "Bad_Plugin" }, noText, "fixes[0].rollback.action.plugin", "the id of a plugin, or omniview", false, nil},
		{"rollback target that is no binding", nodeCheck, func(c *check.Check) { fix(c, 0).Rollback.Target = "nope" }, noText, "fixes[0].rollback.target", "self or a related binding", false, nil},
		{"rollback of a manual fix", nodeCheck, func(c *check.Check) { fix(c, 2).Rollback = fix(c, 0).Rollback }, noText, "fixes[2].rollback", "a manual fix", false, nil},
		{"verify of a manual fix", nodeCheck, func(c *check.Check) { fix(c, 2).Verify = fix(c, 0).Verify }, noText, "fixes[2].verify", "a manual fix", false, nil},
		{"target of a manual fix", nodeCheck, func(c *check.Check) { fix(c, 2).Target = "self" }, noText, "fixes[2].target", "a manual fix", false, nil},
		{"params of a manual fix", nodeCheck, func(c *check.Check) { fix(c, 2).Params = map[string]string{"a": "1"} }, noText, "fixes[2].params", "a manual fix", false, nil},
		{"automation of a manual fix", nodeCheck, func(c *check.Check) { fix(c, 2).Automation = check.AutomationEligible }, noText, "fixes[2].automation", "a manual fix", false, nil},
		{"automation of a manual fix that is no setting", nodeCheck, func(c *check.Check) { fix(c, 2).Automation = "sometimes" }, noText, "fixes[2].automation", "never or eligible", false, nil},
		{"rollback of none with a target", nodeCheck, func(c *check.Check) { fix(c, 1).Rollback.Target = "self" }, noText, "fixes[1].rollback.target", "none has no target", false, nil},
		{"rollback of none with params", nodeCheck, func(c *check.Check) { fix(c, 1).Rollback.Params = map[string]string{"a": "1"} }, noText, "fixes[1].rollback.params", "none has no", false, nil},
		{"automation that is neither", nodeCheck, func(c *check.Check) { fix(c, 0).Automation = "sometimes" }, noText, "fixes[0].automation", "never or eligible", false, nil},
		{"automation with no rollback", nodeCheck, func(c *check.Check) { fix(c, 0).Rollback = nil }, noText, "fixes[0].automation", "a rollback that undoes it", false, nil},
		{"automation with a rollback of none", nodeCheck, func(c *check.Check) { fix(c, 1).Automation = check.AutomationEligible }, noText, "fixes[1].automation", "a rollback that undoes it", false, nil},
		{"automation on an incubating check", podCheck, func(c *check.Check) {
			c.Fixes[0].Automation = check.AutomationEligible
		}, noText, "fixes[0].automation", "stable check", false, nil},
		{"steps that leave the pack", nodeCheck, func(c *check.Check) { fix(c, 2).Steps = "../steps.md" }, noText, "fixes[2].steps", "a path of a Markdown file", false, nil},
		{"steps that are no Markdown", nodeCheck, func(c *check.Check) { fix(c, 2).Steps = "docs/steps.txt" }, noText, "fixes[2].steps", "a path of a Markdown file", false, nil},
	}
}

// linkRefusals are the rules of the links and the labels of a check.
//
//nolint:lll // one table row per line
func linkRefusals() []refusal {
	const noText = ""
	return []refusal{
		{"nine links of cause", nodeCheck, func(c *check.Check) {
			for range check.MaxExplains {
				c.Explains = append(c.Explains, c.Explains[0])
			}
		}, noText, "explains", "at most 8 links", false, nil},
		{"explains class in upper case", nodeCheck, func(c *check.Check) { c.Explains[0].Class = "Workloads.*" }, noText, "explains[0].class", "a class, or a prefix that ends in .*", false, nil},
		{"explains class of no check", nodeCheck, func(c *check.Check) { c.Explains[0].Class = "nothing.*" }, noText, "explains[0].class", "no check of the set has", false, nil},
		{"explains via a binding that is missing", nodeCheck, func(c *check.Check) { c.Explains[0].Via = "nope" }, noText, "explains[0].via", "a related binding of the check", false, nil},
		{"explains via a binding that is not related", nodeCheck, func(c *check.Check) { c.Explains[0].Via = "drift" }, noText, "explains[0].via", "a related binding of the check", false, nil},
		{"explains with no reason", nodeCheck, func(c *check.Check) { c.Explains[0].Reason = "" }, noText, "explains[0].reason", "1 to 512 bytes", false, nil},
		{"explains reason that reads a param", nodeCheck, func(c *check.Check) { c.Explains[0].Reason = "{params.x}" }, noText, "explains[0].reason", "reads evidence, self or the variable of each", false, nil},
		{"explains reason with a control character", nodeCheck, func(c *check.Check) { c.Explains[0].Reason = "a\x00" }, noText, "explains[0].reason", "no control or format character", false, nil},
		{"explains from a check with no class", nodeCheck, func(c *check.Check) { c.Class = "" }, noText, "class", "a check that explains or says same_as has a class", false, nil},
		{"same_as class that is bad", nodeCheck, func(c *check.Check) { c.SameAs = []string{"Alerts"} }, noText, "same_as[0]", "a class", false, nil},
		{"same_as class that is a prefix", nodeCheck, func(c *check.Check) { c.SameAs = []string{"alerts.*"} }, noText, "same_as[0]", "a class", false, nil},
		{"same_as the class of the check itself", nodeCheck, func(c *check.Check) { c.SameAs = []string{c.Class} }, noText, "same_as[0]", "not the class of the check itself", false, nil},
		{"same_as a class twice", nodeCheck, func(c *check.Check) { c.SameAs = []string{"alerts.a", "alerts.a"} }, noText, "same_as[1]", "twice", false, nil},
		{"nine same_as classes", nodeCheck, func(c *check.Check) {
			c.SameAs = nil
			for i := range check.MaxSameAs + 1 {
				c.SameAs = append(c.SameAs, "alerts.a"+strconv.Itoa(i))
			}
		}, noText, "same_as", "at most 8 classes", false, nil},
		{"control with no framework", nodeCheck, func(c *check.Check) { c.Controls[0].Framework = "" }, noText, "controls[0].framework", "the name of a framework", false, nil},
		{"control framework with a space", nodeCheck, func(c *check.Check) { c.Controls[0].Framework = "cis 1" }, noText, "controls[0].framework", "the name of a framework", false, nil},
		{"control with no id", nodeCheck, func(c *check.Check) { c.Controls[0].ID = "" }, noText, "controls[0].id", "the id of a control", false, nil},
		{"seventeen controls", nodeCheck, func(c *check.Check) {
			for range check.MaxControls {
				c.Controls = append(c.Controls, c.Controls[0])
			}
		}, noText, "controls", "at most 16 controls", false, nil},
		{"skill that is bad", nodeCheck, func(c *check.Check) { c.Skill = "Bad Skill" }, noText, "skill", "the key of a skill", false, nil},
		{"docs that are no Markdown", nodeCheck, func(c *check.Check) { c.Docs = "docs/a.txt" }, noText, "docs", "a path of a Markdown file", false, nil},
		{"docs that leave the pack", nodeCheck, func(c *check.Check) { c.Docs = "../a.md" }, noText, "docs", "a path of a Markdown file", false, nil},
		{"tests that are no YAML", nodeCheck, func(c *check.Check) { c.Tests.Fires = []string{"fixtures/a.md"} }, noText, "tests.fires[0]", "a path of a YAML file", false, nil},
		{"tests that leave the pack", nodeCheck, func(c *check.Check) { c.Tests.Clears = []string{"/fixtures/a.yaml"} }, noText, "tests.clears[0]", "a path of a YAML file", false, nil},
		{"seventeen fixtures that cannot tell", nodeCheck, func(c *check.Check) {
			c.Tests.Unknown = nil
			for i := range check.MaxTestFiles + 1 {
				c.Tests.Unknown = append(c.Tests.Unknown, "fixtures/u"+strconv.Itoa(i)+".yaml")
			}
		}, noText, "tests.unknown", "at most 16 fixtures", false, nil},
	}
}
