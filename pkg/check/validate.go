package check

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The limits that Validate holds a set of packs to.
const (
	// MaxIDBytes is the most bytes a check id has. It is the bound of the journal's record of the check of a fix run, so a
	// valid pack never gives a fix run an origin that the journal refuses.
	MaxIDBytes = 128
	// MaxVersionBytes is the most bytes a version has, as the journal's record of a fix run has it.
	MaxVersionBytes = 32
	// MaxFixIDBytes is the most bytes a fix id has, as the journal's record of a fix run has it.
	MaxFixIDBytes = 128
	// MaxTitleBytes is the most bytes a title has.
	MaxTitleBytes = 128
	// MaxDescriptionBytes is the most bytes a description has.
	MaxDescriptionBytes = 2048
	// MaxMessageBytes is the most bytes the message of a check, and the reason of a link, has. A finding's message is cut
	// to it.
	MaxMessageBytes = 512
	// MaxClassBytes is the most bytes a class has.
	MaxClassBytes = 128
	// MaxTypeBytes is the most bytes the type of a target has, and the type of a hop of a related binding.
	MaxTypeBytes = 256
	// MaxNameBytes is the most bytes the name of a param, of an evidence value, of a binding or of a detector has, and the
	// most that a word of a filter has.
	MaxNameBytes = 64
	// MaxEvidenceItems is the most values a check may name in Check.Evidence.
	MaxEvidenceItems = 8
	// MinClockStep is the shortest step of Check.Clock. A check that is judged again at every step wakes the engine at
	// that cadence, so a step below a second would keep it busy for the sake of one check.
	MinClockStep = time.Second
	// MaxParamDefaultBytes is the most bytes the default of a param has.
	MaxParamDefaultBytes = 4096

	// MaxBindings is the most bindings a check has.
	MaxBindings = 16
	// MaxRelatedHops is the most hops a related binding follows.
	MaxRelatedHops = 3
	// MaxRelatedNodes is the most nodes that a related binding may ask for.
	MaxRelatedNodes = 250
	// MaxWindow is the longest window of a metric binding and of an events binding.
	MaxWindow = time.Hour
	// MaxFilterItems is the most words in one list of a binding: the reasons, the severities, the classes and the checks
	// that it filters by.
	MaxFilterItems = 16

	// MaxFixes is the most fixes a check has.
	MaxFixes = 8
	// MaxFixParams is the most params that the call of an action has.
	MaxFixParams = 32
	// MaxActionIDBytes is the most bytes the id of an action of a plugin has.
	MaxActionIDBytes = 128
	// MaxRollbackReasonBytes is the most bytes the reason that a fix cannot be undone has.
	MaxRollbackReasonBytes = 256

	// MaxExplains is the most links of cause that a check declares.
	MaxExplains = 8
	// MaxSameAs is the most classes that a check says mean the same problem.
	MaxSameAs = 8
	// MaxControls is the most controls that a check maps to.
	MaxControls = 16
	// MaxTestFiles is the most fixture files in one list of the tests of a check.
	MaxTestFiles = 16
	// MaxSkillBytes is the most bytes the key of a skill has.
	MaxSkillBytes = 128
	// MaxPathBytes is the most bytes a path of a file of a pack has: the docs, the steps of a fix and a fixture.
	MaxPathBytes = 256
)

const (
	// userOwner is the owner of a check that a person wrote.
	userOwner = "user"
	// selfName is the variable of the subject of a check, and the value of the members that name where something is read
	// when it is the subject.
	selfName = "self"
)

// The sentences that are used by more than one rule.
const (
	sentenceIdentifier = "a plain name: letters, digits and underscores, not starting with a digit"
	sentenceNameForm   = "lower case letters, digits, dots and hyphens, and starts with a letter or digit"
)

// Validate checks a set of packs that one owner ships and returns every problem at once, so that an author fixes a pack
// in one pass. owner is the plugin that ships the packs, or user for packs that a person wrote, and the owner of every
// check id must be it.
//
// It checks everything that needs no CEL: the identity, the classification and the bounds of each check, its params,
// bindings, fixes and links, and the rules that join the checks of the set, such as the uniqueness of ids, the links of
// cause and the levels of findings. It never parses an expression, reads a file or knows the types of a provider: the
// compiler of expressions adds the rules that need them.
//
// The issues come in the order of the packs, then of the checks of a pack, then of the fields of a check, and the
// fields in the order of Check. A name that the pack chose is read in sorted order. An issue never holds text that a
// pack wrote: see Issue. At most MaxIssues are returned, and a last issue counts the rest. It returns nil when there is
// no issue. A pack that has more than MaxChecksPerPack checks has its first MaxChecksPerPack checked, and the set has
// its first config.MaxCheckPacks packs checked.
func Validate(owner string, packs ...Pack) []Issue { return ValidateWith(owner, nil, packs...) }

// Rule is a further rule on one check that the rules of Validate do not refuse, such as the rules of its
// expressions. It reports each problem through fail, with the field in the words of the pack and a sentence
// that holds no text of the pack, as an Issue does. advise reports a problem that only the author of the pack
// mends: it is AuthorOnly, and the check is admitted. A rule that stops collecting at MaxIssues problems
// reports the number that it left out through omit, the refusals and the others. label is what an issue of the
// check calls it.
type Rule func(
	label string, c *Check, fail, advise func(field, message string), omit func(refusals, advised int),
)

// ValidateWith is Validate with one further rule, whose problems are refusals in the same list: they are merged with
// the problems of their check in the order of its fields, under the same cap, and a check that the rule refuses does
// not hold its id. The rule is run once for each check of a pack of the right schema that has no other refusal, and
// never when the owner is not well formed. So a caller that runs it learns the checks that are admitted.
func ValidateWith(owner string, rule Rule, packs ...Pack) []Issue {
	var out issues
	v := &validation{
		out: &out, owner: owner, ownerOK: owner == userOwner || ident.CheckPluginID(owner) == nil, set: nil,
		seen: make(map[string]struct{}), rule: rule,
	}
	if !v.ownerOK {
		out.add(Issue{Check: "", Field: "owner", Message: "the owner is the id of a plugin, or user", AuthorOnly: false})
	}
	if len(packs) > config.MaxCheckPacks {
		v.fail("packs", fmt.Sprintf("a set has at most %d packs", config.MaxCheckPacks))
		packs = packs[:config.MaxCheckPacks]
	}
	v.set = indexSet(packs)
	v.set.analyze()
	n := 0
	for i := range packs {
		n = v.pack(i, &packs[i], n)
	}
	return out.list()
}

// validation is the state of one call of Validate.
type validation struct {
	out     *issues
	owner   string
	ownerOK bool
	set     *setIndex
	// seen holds the ids of the checks that have been validated with no refusal, to find an id that is used twice.
	seen map[string]struct{}
	rule Rule
}

// fail reports a refusal of the set: a problem that no one check owns.
func (v *validation) fail(field, message string) {
	v.out.add(Issue{Check: "", Field: field, Message: message, AuthorOnly: false})
}

// pack validates one pack, whose checks are the entries of the set from first on, and returns where the next pack's
// entries begin.
func (v *validation) pack(i int, pack *Pack, first int) int {
	where := "packs[" + strconv.Itoa(i) + "]"
	if pack.Schema != PackSchema {
		v.fail(where+".schema", "the schema of a pack is "+PackSchema)
	}
	count := len(pack.Checks)
	switch {
	case count == 0:
		v.fail(where+".checks", "a pack has at least one check")
	case count > MaxChecksPerPack:
		v.fail(where+".checks", fmt.Sprintf("a pack has at most %d checks", MaxChecksPerPack))
		count = MaxChecksPerPack
	}
	for j := range count {
		x := newChecker(v, first+j)
		if v.ownerOK && !x.skipped {
			x.rule = v.rule
		}
		x.validate()
	}
	return first + count
}

// checker validates one check of the set.
type checker struct {
	v *validation
	// at is the position of the check among the checks of the set.
	at int
	c  *Check
	// label is what an issue of the check calls it.
	label string
	// kinds is the kind of each binding that declares exactly one, by name.
	kinds map[string]Kind
	// evidence is the names of the evidence values that are plain names.
	evidence map[string]struct{}
	// rule is the further rule of the check, or nil when none runs for it.
	rule Rule
	// skipped says the check is of a pack of another schema, which a host skips whole: it is validated, and it
	// takes no part in what joins the checks of the set.
	skipped bool
}

func newChecker(v *validation, at int) *checker {
	e := &v.set.entries[at]
	x := &checker{
		v: v, at: at, c: e.check, label: e.label, skipped: e.skipped,
		kinds: make(map[string]Kind, len(e.check.Bind)), evidence: make(map[string]struct{}, len(e.check.Evidence)),
	}
	for name, b := range e.check.Bind {
		if kind, ok := b.Kind(); ok {
			x.kinds[name] = kind
		}
	}
	for name := range e.check.Evidence {
		if isIdentifier(name) {
			x.evidence[name] = struct{}{}
		}
	}
	return x
}

// fail reports a refusal of a field of the check.
func (x *checker) fail(field, message string) {
	x.v.out.add(Issue{Check: x.label, Field: field, Message: message, AuthorOnly: false})
}

// advise reports a breach of a rule that only an author fixes.
func (x *checker) advise(field, message string) {
	x.v.out.add(Issue{Check: x.label, Field: field, Message: message, AuthorOnly: true})
}

// validate checks every field of the check, in the order of Check. A check that has no refusal reserves its id, so
// that a later check with the same id is refused. A check that is refused reserves none, as the host's loader leaves
// a refused check out of what it loads: the next one is judged on its own.
func (x *checker) validate() {
	refused, mark := x.v.out.refusals, len(x.v.out.kept)
	defer func() {
		if !x.skipped && x.v.out.refusals == refused {
			x.v.seen[x.c.ID] = struct{}{}
		}
	}()
	x.identity()
	x.version()
	x.text("title", "a title", x.c.Title, 1, MaxTitleBytes, textLine)
	if x.c.Description != "" {
		x.text("description", "a description", x.c.Description, 0, MaxDescriptionBytes, textParagraph)
	}
	x.classification()
	x.target()
	x.params()
	x.needs()
	x.bindings()
	x.each()
	x.clock()
	x.evidenceValues()
	x.message()
	x.fixes()
	x.explains()
	x.sameAs()
	x.controls()
	x.docs()
	x.tests()
	if x.rule != nil && x.v.out.refusals == refused {
		x.further(mark)
	}
}

// further runs the further rule of the check, whose issues begin at mark.
func (x *checker) further(mark int) {
	var found []Issue
	left, leftRefusals := 0, 0
	report := func(authorOnly bool) func(field, message string) {
		return func(field, message string) {
			// A refusal is kept before an advice, so that the cap never hides why a check is left out.
			if len(found) == MaxIssues {
				left++
				if !authorOnly {
					leftRefusals++
				}
				return
			}
			found = append(found, Issue{Check: x.label, Field: field, Message: message, AuthorOnly: authorOnly})
		}
	}
	x.rule(x.label, x.c, report(false), report(true), func(refusals, advised int) {
		left += refusals + advised
		leftRefusals += refusals
	})
	x.v.out.merge(mark, found, left, leftRefusals)
}

// text reports, as a rule that only an author fixes, the problem of text that a person or an agent reads.
func (x *checker) text(field, noun, text string, minBytes, maxBytes int, mode textMode) {
	if problem := textProblem(noun, text, minBytes, maxBytes, mode); problem != "" {
		x.advise(field, problem)
	}
}

func (x *checker) identity() {
	id := x.c.ID
	owner, name, ok := strings.Cut(id, "/")
	switch {
	case !ok || owner == "" || name == "":
		x.fail("id", "the id of a check is <owner>/<name>")
	case x.v.ownerOK && owner != x.v.owner:
		x.fail("id", ownerSentence(x.v.owner))
	case !isName(name):
		x.advise("id", "the name of a check is "+sentenceNameForm)
	}
	if len(id) > MaxIDBytes {
		x.advise("id", fmt.Sprintf("an id is at most %d bytes", MaxIDBytes))
	}
	if _, taken := x.v.seen[id]; taken {
		x.fail("id", "another check of the set has this id")
	}
}

func ownerSentence(owner string) string {
	if owner == userOwner {
		return "the owner of a check that a person wrote is " + userOwner
	}
	return "the owner of a check is the plugin that ships it, " + owner
}

func (x *checker) version() {
	if _, err := x.c.Major(); err != nil {
		x.fail("version", err.Error())
	}
	if len(x.c.Version) > MaxVersionBytes {
		x.advise("version", fmt.Sprintf("a version is at most %d bytes", MaxVersionBytes))
	}
}

func (x *checker) classification() {
	c := x.c
	if !c.Category.Valid() {
		x.fail("category", fmt.Sprintf("the category of a check is one of %v", Categories()))
	}
	switch class := c.Class; {
	case class == "":
		if len(c.Explains) > 0 || len(c.SameAs) > 0 {
			x.fail("class", "a check that explains or says same_as has a class")
		}
	case len(class) > MaxClassBytes:
		x.advise("class", fmt.Sprintf("a class is at most %d bytes", MaxClassBytes))
	case !isClass(class):
		x.advise("class", "a class is lower case letters, digits and hyphens in words that dots separate")
	}
	if err := ValidSeverity(c.Severity); err != nil {
		x.fail("severity", err.Error())
	}
	if !c.Maturity.Valid() {
		x.fail("maturity", fmt.Sprintf("the maturity of a check is one of %v", Maturities()))
	}
}

func (x *checker) target() {
	t := x.c.Target
	patternOK := typePattern(t.Type)
	if t.Provider == "" || !patternOK {
		x.fail("target", `a target is a provider and a type: an exact type, "<prefix>/*" or "*"`)
	}
	if t.Provider != "" {
		x.text("target.provider", "a provider", t.Provider, 1, MaxNameBytes, textToken)
	}
	if patternOK {
		x.text("target.type", "a type", t.Type, 1, MaxTypeBytes, textToken)
	}
}

// typePattern admits an exact type, a "<prefix>/*" glob or "*", the grammar of the targets of visual rules.
func typePattern(pattern string) bool {
	if pattern == "*" {
		return true
	}
	if pattern == "" {
		return false
	}
	if prefix, glob := strings.CutSuffix(pattern, "/*"); glob {
		return prefix != "" && !strings.Contains(prefix, "*")
	}
	return !strings.Contains(pattern, "*")
}

func (x *checker) needs() {
	if slices.ContainsFunc(x.c.Needs, func(n Need) bool { return !n.Valid() }) {
		x.fail("needs", "a need is body, the one input beyond the facts and the bindings")
	}
}

func (x *checker) each() {
	each := x.c.Each
	if each == nil {
		return
	}
	if !isIdentifier(each.As) || reservedVariable(each.As) {
		x.fail("each.as", "the variable of each is a plain name other than self, params, now and evidence")
	}
	kind := each.PartKind()
	if kind == "" || len(kind) > resourcev2.MaxPartTextBytes || !utf8.ValidString(kind) {
		x.fail("each.part", fmt.Sprintf("the kind of a part is text of at most %d bytes", resourcev2.MaxPartTextBytes))
	} else {
		x.text("each.part", "the kind of a part", kind, 1, resourcev2.MaxPartTextBytes, textLine)
	}
}

// reservedVariable reports whether name is a variable that every expression of a check has.
func reservedVariable(name string) bool {
	return name == selfName || name == "params" || name == "now" || name == evidenceName
}

func (x *checker) clock() {
	if x.c.Clock == "" {
		return
	}
	step, err := time.ParseDuration(x.c.Clock)
	switch {
	case err != nil:
		x.fail("clock", "a clock is a duration, such as 1m")
	case step < MinClockStep:
		x.fail("clock", "a clock is at least "+MinClockStep.String())
	}
}

func (x *checker) evidenceValues() {
	if len(x.c.Evidence) > MaxEvidenceItems {
		x.fail("evidence", fmt.Sprintf("a check names at most %d evidence values", MaxEvidenceItems))
	}
	for _, name := range slices.Sorted(maps.Keys(x.c.Evidence)) {
		switch {
		case !isIdentifier(name):
			x.fail("evidence.*", "the name of an evidence value is "+sentenceIdentifier)
		case len(name) > MaxNameBytes:
			x.advise("evidence.*", fmt.Sprintf("the name of an evidence value is at most %d bytes", MaxNameBytes))
		}
	}
}

func (x *checker) message() {
	if x.c.Message == "" {
		return
	}
	x.text("message", "a message", x.c.Message, 0, MaxMessageBytes, textLine)
	if problem := templateProblem(x.c.Message, x.evidence, x.eachVariable()); problem != "" {
		x.fail("message", problem)
	}
}

// eachVariable is the name of the variable of each, or empty for a check that has no each.
func (x *checker) eachVariable() string {
	if x.c.Each == nil {
		return ""
	}
	return x.c.Each.As
}
