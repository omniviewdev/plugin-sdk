package check

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

// fixes checks the fixes of the check.
func (x *checker) fixes() {
	if len(x.c.Fixes) > MaxFixes {
		x.fail("fixes", fmt.Sprintf("a check has at most %d fixes", MaxFixes))
	}
	seen := make(map[string]struct{}, len(x.c.Fixes))
	for i := range x.c.Fixes[:min(len(x.c.Fixes), MaxFixes)] {
		x.fix("fixes["+strconv.Itoa(i)+"]", &x.c.Fixes[i], seen)
	}
}

func (x *checker) fix(where string, f *Fix, seen map[string]struct{}) {
	x.fixID(where+".id", f.ID, seen)
	if f.Title != "" {
		x.failText(where+".title", "the title of a fix", f.Title, 0, MaxTitleBytes, textLine)
	}
	if (f.Action != nil) == (f.Steps != "") {
		x.fail(where, "a fix has exactly one of action or steps")
	}
	if f.Action != nil {
		x.actionFix(where, f)
	} else {
		x.manualFix(where, f)
	}
	if f.Steps != "" {
		x.path(where+".steps", f.Steps, ".md",
			"the steps of a fix are a path of a Markdown file in the plugin's folder, ending in .md")
	}
}

// failText reports the problem of text that a person or an agent reads, as a refusal. It is for the members that the
// format of the first release did not have.
func (x *checker) failText(field, noun, text string, minBytes, maxBytes int, mode textMode) {
	if problem := textProblem(noun, text, minBytes, maxBytes, mode); problem != "" {
		x.fail(field, problem)
	}
}

func (x *checker) fixID(field, id string, seen map[string]struct{}) {
	switch {
	case len(id) > MaxFixIDBytes:
		x.fail(field, fmt.Sprintf("the id of a fix is at most %d bytes", MaxFixIDBytes))
	case !isName(id):
		x.fail(field, "the id of a fix is "+sentenceNameForm)
	}
	if _, taken := seen[id]; taken {
		x.fail(field, "another fix of the check has this id")
	}
	seen[id] = struct{}{}
}

// actionFix checks what an action fix declares besides its id and title.
func (x *checker) actionFix(where string, f *Fix) {
	x.actionRef(where+".action", f.Action)
	x.actionTarget(where+".target", f.Target)
	x.actionParams(where+".params", f.Params)
	if f.Verify != nil {
		if d, err := time.ParseDuration(f.Verify.Within); err != nil || d <= 0 {
			x.fail(where+".verify.within", "the time a fix has to clear is a duration such as 10m")
		}
	}
	if f.Rollback != nil {
		x.rollback(where+".rollback", f.Rollback)
	}
	x.automation(where+".automation", f)
}

// automation checks the setting of a fix: never or eligible, whatever kind of fix it is.
func (x *checker) automation(field string, f *Fix) {
	switch f.Automation {
	case AutomationNever:
	case AutomationEligible:
		x.eligible(field, f)
	default:
		if !f.Automation.Valid() {
			x.fail(field, "automation is never or eligible")
		}
	}
}

// manualFix refuses what a fix that only shows steps cannot use: it runs nothing.
func (x *checker) manualFix(where string, f *Fix) {
	refuse := func(field string, declared bool) {
		if declared {
			x.fail(where+"."+field, "a manual fix has no "+field+": it only shows its steps and never runs")
		}
	}
	refuse("target", f.Target != "")
	refuse("params", len(f.Params) > 0)
	refuse("verify", f.Verify != nil)
	refuse("rollback", f.Rollback != nil)
	x.automation(where+".automation", f)
}

// actionRef checks the action that a fix or a rollback calls: an action of a plugin, or an action of the host.
func (x *checker) actionRef(where string, a *ActionRef) {
	if a.Plugin == ident.HostPlugin {
		if _, err := ident.ParseHostActionID(a.ID); err != nil {
			x.fail(where+".id", "the id of an action of the host is omniview/<area>.<verb>.v<major>")
		}
		return
	}
	if !isPluginID(a.Plugin) {
		x.fail(where+".plugin", "the plugin of an action is the id of a plugin, or omniview for an action of the host")
	}
	x.failText(where+".id", "the id of an action", a.ID, 1, MaxActionIDBytes, textToken)
}

// actionTarget checks where an action runs: the subject, or the objects of a related binding.
func (x *checker) actionTarget(field, target string) {
	if target != "" && target != selfName && x.kinds[target] != KindRelated {
		x.fail(field, "the target of an action is self or a related binding of the check")
	}
}

// actionParams checks the expressions that give the params of an action. The names are the action's, which the host
// reads from its descriptor.
func (x *checker) actionParams(field string, params map[string]string) {
	if len(params) > MaxFixParams {
		x.fail(field, fmt.Sprintf("a fix passes at most %d params to an action", MaxFixParams))
	}
	for _, name := range slices.Sorted(maps.Keys(params)) {
		if problem := textProblem("the name of a param", name, 1, MaxNameBytes, textToken); problem != "" {
			x.fail(field+".*", problem)
		}
	}
}

func (x *checker) rollback(where string, r *Rollback) {
	hasAction := r.Action != nil
	if hasAction == r.None {
		x.fail(where, "a rollback is an action, or none with a reason")
	}
	switch {
	case r.None && r.Reason == "":
		x.fail(where+".reason", "none says why the fix cannot be undone")
	case r.None:
		x.failText(where+".reason", "a reason", r.Reason, 1, MaxRollbackReasonBytes, textLine)
	case r.Reason != "":
		x.fail(where+".reason", "a reason is given only with none")
	}
	if hasAction {
		x.actionRef(where+".action", r.Action)
	}
	if r.None {
		if r.Target != "" {
			x.fail(where+".target", "none has no target: it runs no action")
		}
		if len(r.Params) > 0 {
			x.fail(where+".params", "none has no params: it runs no action")
		}
		return
	}
	x.actionTarget(where+".target", r.Target)
	x.actionParams(where+".params", r.Params)
}

// eligible checks whether a person may allow the fix to run on its own: only an action fix of a stable check, with a
// rollback that undoes it.
func (x *checker) eligible(field string, f *Fix) {
	if f.Action == nil {
		x.fail(field, "a manual fix has no automation: it only shows its steps and never runs")
		return
	}
	if f.Rollback == nil || f.Rollback.Action == nil || f.Rollback.None {
		x.fail(field, "an automatic fix has a rollback that undoes it")
	}
	if x.c.Maturity != MaturityStable {
		x.fail(field, "only a stable check can offer an automatic fix")
	}
}

// path checks a path of a file of the pack, that ends in suffix.
func (x *checker) path(field, path, suffix, sentence string) {
	if len(path) > MaxPathBytes || !config.ValidCheckPackPath(path) || !strings.HasSuffix(path, suffix) {
		x.fail(field, sentence)
	}
}

// explains checks the links of cause of the check, against the set.
func (x *checker) explains() {
	explains := x.c.Explains
	if len(explains) > MaxExplains {
		x.fail("explains", fmt.Sprintf("a check declares at most %d links of cause", MaxExplains))
	}
	for i := range explains[:min(len(explains), MaxExplains)] {
		where := "explains[" + strconv.Itoa(i) + "]"
		e := &explains[i]
		switch {
		case len(e.Class) > MaxClassBytes || !isClassPattern(e.Class):
			x.fail(where+".class", "the class of a link is a class, or a prefix that ends in .*")
		case !x.skipped && len(x.v.set.matching(e.Class)) == 0:
			x.fail(where+".class", "no check of the set has a class that this class names")
		case x.v.set.cyclic[linkKey{at: x.at, explain: i}]:
			x.fail(where+".class", "this link is part of a cycle of causes: a cause of its own effect")
		}
		if x.kinds[e.Via] != KindRelated {
			x.fail(where+".via", "a link names a related binding of the check")
		}
		if problem := textProblem("a reason", e.Reason, 1, MaxMessageBytes, textLine); problem != "" {
			x.fail(where+".reason", problem)
		} else if problem = templateProblem(e.Reason, x.evidence, x.eachVariable()); problem != "" {
			x.fail(where+".reason", problem)
		}
	}
}

// sameAs checks the classes that mean the same problem as the check's.
func (x *checker) sameAs() {
	classes := x.c.SameAs
	if len(classes) > MaxSameAs {
		x.fail("same_as", fmt.Sprintf("a check says at most %d classes mean the same problem", MaxSameAs))
	}
	for i, class := range classes[:min(len(classes), MaxSameAs)] {
		field := "same_as[" + strconv.Itoa(i) + "]"
		switch {
		case len(class) > MaxClassBytes || !isClass(class):
			x.fail(field, "a class that means the same problem is a class, not a prefix")
		case class == x.c.Class:
			x.fail(field, "a class that means the same problem is not the class of the check itself")
		case slices.Contains(classes[:i], class):
			x.fail(field, "a class is named twice")
		}
	}
}

// controls checks the controls of published frameworks that the check maps to.
func (x *checker) controls() {
	controls := x.c.Controls
	if len(controls) > MaxControls {
		x.fail("controls", fmt.Sprintf("a check maps to at most %d controls", MaxControls))
	}
	for i, control := range controls[:min(len(controls), MaxControls)] {
		where := "controls[" + strconv.Itoa(i) + "]"
		if len(control.Framework) > MaxNameBytes || !isName(control.Framework) {
			x.fail(where+".framework", "the name of a framework is "+sentenceNameForm+", at most 64 bytes")
		}
		x.failText(where+".id", "the id of a control", control.ID, 1, MaxNameBytes, textToken)
	}
}

// docs checks the skill, the docs page and the tests of the check, which name things that are not in the pack's YAML.
func (x *checker) docs() {
	if skill := x.c.Skill; skill != "" && (len(skill) > MaxSkillBytes || !isName(skill)) {
		x.fail("skill", "the key of a skill is "+sentenceNameForm+", at most 128 bytes")
	}
	if x.c.Docs != "" {
		x.path("docs", x.c.Docs, ".md",
			"the docs of a check are a path of a Markdown file in the plugin's folder, ending in .md")
	}
}

// tests checks the fixtures that the check names.
func (x *checker) tests() {
	t := x.c.Tests
	if t == nil {
		return
	}
	x.fixtures("tests.fires", t.Fires)
	x.fixtures("tests.clears", t.Clears)
	x.fixtures("tests.unknown", t.Unknown)
}

func (x *checker) fixtures(field string, paths []string) {
	if len(paths) > MaxTestFiles {
		x.fail(field, fmt.Sprintf("a check has at most %d fixtures of one kind", MaxTestFiles))
	}
	for i, path := range paths[:min(len(paths), MaxTestFiles)] {
		x.path(field+"["+strconv.Itoa(i)+"]", path, ".yaml",
			"a fixture is a path of a YAML file in the pack, ending in .yaml")
	}
}
