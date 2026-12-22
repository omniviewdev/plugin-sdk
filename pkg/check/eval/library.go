package eval

import (
	"slices"
	"strings"
	"time"

	"cel.dev/cel-go/cel"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// Env is what a check is compiled against: one resource type. The zero value is a type of which nothing is known, whose
// body reads as dyn.
type Env struct {
	// Facts types self.facts by what the resource type declares, and is nil for a type whose declarations are
	// not known: its facts read as map(string, dyn).
	Facts *Facts
	// Body types the body of the subjects of the type, and is nil for a type without a schema.
	Body *Body
}

// Body is the CEL declarations of the body of a resource type.
type Body struct {
	// Options extend the environment of package celprofile so that it declares the variable resource with the type of the
	// body.
	Options []cel.EnvOption
	// ContentKey names the declarations by their content and is not empty. Programs are cached by it, so two bodies that
	// declare differently must not share one.
	ContentKey string
}

// Check is a compiled check: its data, what it reads, and the programs it has compiled so far. Everything but
// the programs is fixed when it compiles, so any number of goroutines may share it. The slices and maps that
// its methods return are its own, and a caller must not change them.
type Check struct {
	data check.Check
	// label is what an issue of the check calls it.
	label     string
	owner     string
	major     int
	step      time.Duration
	needsBody bool
	params    *paramSet
	// evidence holds the evidence expressions, ordered by name.
	evidence []evidenceSource
	// template is the parsed message.
	template []templatePart
	// facts holds every fact that any expression reads, ordered by name.
	facts    []Fact
	bindings []declaredBinding
	// factReads are the facts that each field of the check reads, those of its fixes aside, to be held against
	// the declarations of a type.
	factReads []fieldFact
	// explained are the facts that the sentences of explains read, which no verdict needs.
	explained []string
	// keyOfSubject says that the key of an element of each is read from data of the subject.
	keyOfSubject bool
	anchors      []Anchor
	programs     programCache
}

type evidenceSource struct {
	name       string
	expression string
}

// Data returns the check as its pack wrote it. It is a copy that the caller of Compile cannot change.
func (c *Check) Data() check.Check { return c.data }

// Owner is the first element of the id: the plugin that ships the check, or user. It is the plugin of the
// fingerprint of a finding.
func (c *Check) Owner() string { return c.owner }

// Major is the major version of the check, the number whose change gives every finding of it a new fingerprint.
func (c *Check) Major() int { return c.major }

// ClockStep is Check.Clock as a duration, and zero for a check that does not read the time.
func (c *Check) ClockStep() time.Duration { return c.step }

// NeedsBody reports whether the check reads the body of its subject.
func (c *Check) NeedsBody() bool { return c.needsBody }

// Facts returns every fact that an expression of the check reads, ordered by name.
func (c *Check) Facts() []Fact { return c.facts }

// Anchors returns the tests of facts that the predicate of a check that judges the subject whole cannot pass without.
func (c *Check) Anchors() []Anchor { return c.anchors }

// Matches reports whether the target of the check covers a type of a provider.
func (c *Check) Matches(provider, typ string) bool {
	target := c.data.Target
	if target.Provider != provider {
		return false
	}
	switch {
	case target.Type == "*":
		return true
	case strings.HasSuffix(target.Type, "/*"):
		return strings.HasPrefix(typ, strings.TrimSuffix(target.Type, "*"))
	}
	return target.Type == typ
}

// Library is the checks of a set of packs that compiled. It does not change once built.
type Library struct {
	// checks is ordered by id.
	checks []*Check
}

// Checks returns every check, ordered by id. The slice is the caller's.
func (l *Library) Checks() []*Check { return slices.Clone(l.checks) }

// Check returns the check with the id, or false.
func (l *Library) Check(id string) (*Check, bool) {
	at, found := slices.BinarySearchFunc(l.checks, id, func(c *Check, id string) int {
		return strings.Compare(c.data.ID, id)
	})
	if !found {
		return nil, false
	}
	return l.checks[at], true
}

// Compile compiles the packs that one owner ships and returns every problem at once: those of check.Validate
// and those of the expressions, in the order of the packs, then of the checks of a pack, with the bound of
// check.MaxIssues. A check with a refusal is left out of the library and never stops the others. A check that
// breaks only rules that an author fixes (check.Issue.AuthorOnly) is in it. The library is never nil.
//
// Expressions are compiled against the zero Env: a body reads as dyn until Check.Program compiles the check for a type.
func Compile(owner string, packs ...check.Pack) (*Library, []check.Issue) {
	lib := &Library{checks: nil}
	rule := func(
		label string, data *check.Check, fail, advise func(field, message string), omit func(refusals, advised int),
	) {
		compiled, found, advice := compileCheck(label, data)
		for _, problem := range found.kept {
			fail(problem.Field, problem.Message)
		}
		for _, problem := range advice.kept {
			advise(problem.Field, problem.Message)
		}
		omit(found.left, advice.left)
		if compiled != nil {
			lib.checks = append(lib.checks, compiled)
		}
	}
	issues := check.ValidateWith(owner, rule, packs...)
	slices.SortFunc(lib.checks, func(a, b *Check) int { return strings.Compare(a.data.ID, b.data.ID) })
	return lib, issues
}
