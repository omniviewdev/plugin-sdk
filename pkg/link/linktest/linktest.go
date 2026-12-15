// Package linktest holds what a plugin, the host and a history of resources share to check how keys join: a check
// of the declarations of a plugin that runs in its own tests, and the cases that every join must give the same
// links for.
//
// A plugin calls [Validate] on its catalog, and [Keys] on bodies shaped like the records it lists, to see the keys
// that the host would read from them. A join (the history's, and the host's over what it holds live) runs [Run] with
// a way to load a scenario and read the links it makes, and fails when it makes other links than [Cases] says.
// [Evaluate] is the reference of the cases: it joins a scenario by the rules in force, so that the cases are proved
// against it, and a plugin can see what its rules would make with no host.
package linktest

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Validate fails t for each fault that [Check] finds in what a plugin's catalog declares of keys.
func Validate(t testing.TB, catalog resourcev2.Catalog) {
	t.Helper()
	for _, fault := range Check(catalog) {
		t.Errorf("%v", fault)
	}
}

// Check returns the faults in what a catalog declares of keys: what [resourcev2.ValidateKeys] refuses, and a
// relationship of the plugin's own that is not named under its name, which the host checks when it admits the
// plugin.
func Check(catalog resourcev2.Catalog) []error {
	var faults []error
	if err := resourcev2.ValidateKeys(catalog); err != nil {
		faults = append(faults, fmt.Errorf("the key declarations of %q are not valid: %w", catalog.Provider, err))
	}
	for i := range catalog.Types {
		for j, field := range catalog.Types[i].Keys {
			relationship := resourcev2.RelationshipType(field.Relationship)
			if field.Relationship != "" && !relationship.Core() &&
				!strings.HasPrefix(field.Relationship, catalog.Provider+".") {
				faults = append(faults, fmt.Errorf(
					"key %d of the type %q refers under %q, which is no relationship of the vocabulary and not named %s.<name>",
					j, catalog.Types[i].Type, field.Relationship, catalog.Provider,
				))
			}
		}
	}
	return faults
}

// Keys returns the keys that the declarations of a type read from the body of a record, as the host reads them. It
// fails t for a type the catalog does not declare, and for a declaration that is not valid.
func Keys(t testing.TB, catalog resourcev2.Catalog, typeName string, body []byte) []link.Key {
	t.Helper()
	table, err := link.Declarations{Owner: catalog.Provider, Kinds: catalog.KeyKinds}.Table()
	if err != nil {
		t.Fatalf("the kinds of %q are not valid: %v", catalog.Provider, err)
	}
	for i := range catalog.Types {
		if catalog.Types[i].Type != typeName {
			continue
		}
		extractor, extractErr := link.NewExtractor(table, catalog.Types[i].Keys)
		if extractErr != nil {
			t.Fatalf("the keys of the type %q are not valid: %v", typeName, extractErr)
		}
		return extractor.Extract(body, nil, nil)
	}
	t.Fatalf("the catalog of %q declares no type %q", catalog.Provider, typeName)
	return nil
}

// Join names a join that a case runs against.
type Join string

// The joins. The history joins the keys of the resources it records, and a read that reaches a resource that is
// only live, which the history does not hold, joins it from the keys that the host holds of what is live.
const (
	// JoinStore is the join over recorded resources, which the history makes when it reads.
	JoinStore Join = "store"
	// JoinHub is the join of a read over what is recorded and what is live. It makes the links of a pair with an end
	// that is live only, and leaves the pair that both ends of are recorded to the join of the history: one link for a
	// pair, never two.
	JoinHub Join = "hub"
)

// RuleJoin says what a rule joins.
type RuleJoin string

// The joins of a rule.
const (
	// RuleReference joins a reference to the holders of the value it refers to.
	RuleReference RuleJoin = "reference"
	// RuleHolders joins two holders of one value of an exclusive kind: one thing seen twice.
	RuleHolders RuleJoin = "holders"
	// RulePair joins two holders of one value of each of two kinds, and only when both match.
	RulePair RuleJoin = "pair"
)

// Sense says which way a link reads, as an edge does.
type Sense string

// The senses.
const (
	// SenseForward reads from the resource that refers to the value to the resource that holds it.
	SenseForward Sense = "forward"
	// SenseInverse reads from the holder to the resource that refers.
	SenseInverse Sense = "inverse"
	// SenseSymmetric reads both ways.
	SenseSymmetric Sense = "symmetric"
)

// Mode says which links a read follows.
type Mode string

// The modes.
const (
	// ModeAll follows every link, weak ones included. It is the zero value of an expectation.
	ModeAll Mode = ""
	// ModeStrong follows only strong links.
	ModeStrong Mode = "strong"
)

// MaxLinksPerReference is the most holders that one reference joins.
const MaxLinksPerReference = 8

// Rule is a rule in force: it says which keys make a link, and what the link is.
type Rule struct {
	Name string
	Join RuleJoin
	Kind string
	// With is the second kind of a pair rule, and is empty for the others.
	With string
	// Relationship is the relationship of the link, and of the references that a reference rule joins.
	Relationship string
	Sense        Sense
	Strength     link.Strength
}

// Key is a key that a resource carries from one tick to another.
type Key struct {
	link.Key
	// From is the tick the key begins to be carried.
	From int
	// Until is the tick it stops, which is no longer carried at: 0 says it is carried for good.
	Until int
}

// Active reports whether the key is carried at the tick.
func (k Key) Active(tick int) bool { return k.From <= tick && (k.Until == 0 || tick < k.Until) }

// Resource is a resource of a scenario, by a name that is the scenario's own.
type Resource struct {
	ID          string
	Plugin      string
	Environment string
	Type        string
	Name        string
	Keys        []Key
	// Live says that the resource is never recorded: only what is live holds it.
	Live bool
	// RecordedFrom, for a live resource, is the tick it begins to be recorded at: it is live only before it.
	RecordedFrom int
	// Outside says that the resource is outside the reach of the caller.
	Outside bool
}

// LiveAt reports whether the resource is live only at the tick.
func (r Resource) LiveAt(tick int) bool {
	return r.Live && (r.RecordedFrom == 0 || tick < r.RecordedFrom)
}

func (r Resource) ref() string {
	return strings.Join([]string{r.Plugin, r.Environment, r.Type, r.Name}, "/")
}

// Via says why a link exists: the key that joined the two resources.
type Via struct {
	Kind     string
	Value    string
	Rule     string
	Strength link.Strength
	// With is the second key of a pair rule.
	With *link.Key
	// Withheld says that a read must not return Value: the kind is sensitive, or the far end is outside the reach.
	Withheld bool
}

// Link is a link the keys make, from one resource of the scenario to another.
type Link struct {
	From         string
	To           string
	Relationship string
	Sense        Sense
	Via          Via
	// Conflict says that the two holders of an exclusive identity disagree on another exclusive key.
	Conflict bool
	// Stub says that the far end is outside the reach: a read says only its plugin and its type.
	Stub bool
}

// Cut says that a reference joined more holders than a read returns.
type Cut struct {
	Rule  string
	Count int
}

// Carried says how many keys a resource carries after the cap of keys.
type Carried struct {
	Resource string
	Keys     int
}

// Expectation is what a read at a tick must say of the links of a scenario.
type Expectation struct {
	// At is the tick of the read.
	At   int
	Mode Mode
	// Root, when it is not empty, is the resource the read starts from: its links are the ones that touch it, and a
	// reference that joins more than MaxLinksPerReference holders is cut when the root is the resource that refers.
	Root string
	// PageSize, when it is not 0, says that the read is made in pages of that many links, and none may repeat or be
	// skipped.
	PageSize int
	Links    []Link
	Cuts     []Cut
	// Carried, when it is not empty, says how many keys each resource carries: no more than MaxKeysPerResource, and
	// a link writes none.
	Carried []Carried
}

// Scenario is a world of resources over ticks, and what reads of it say.
type Scenario struct {
	Name      string
	Resources []Resource
	Expect    []Expectation
	// Joins, when it is not empty, says which joins run the scenario, in place of the joins of its case.
	Joins []Join
}

// Case is one case of the conformance of links.
type Case struct {
	Name string
	// Joins are the joins that run the case.
	Joins []Join
	// Kinds are the kinds that the plugin "acme" adds in the case.
	Kinds []link.KindSpec
	// Sensitive are the kinds that the host declares sensitive in the case: their values are stored as a keyed hash and
	// withheld from every read.
	Sensitive []string
	Rules     []Rule
	Scenarios []Scenario
}

// JoinsOf returns the joins that run a scenario of the case.
func (c Case) JoinsOf(s Scenario) []Join {
	if len(s.Joins) > 0 {
		return s.Joins
	}
	return c.Joins
}

// Table returns the kinds of the case: the core kinds, and the kinds the case adds.
func (c Case) Table() (*link.Table, error) {
	return link.Declarations{Owner: "acme", Kinds: c.Kinds}.Table()
}

// Result is what a join says of a read.
type Result struct {
	Links   []Link
	Cuts    []Cut
	Carried []Carried
}

// Evaluator loads a scenario and says what a read of it at a tick makes of its links. The scenario is loaded as it
// is at the tick: the keys that are carried then, the resources that are recorded then and the ones that are live.
type Evaluator func(t testing.TB, c Case, s Scenario, e Expectation) Result

// Run runs every scenario of every case that join runs, and fails t when a read says other links, cuts or keys
// carried than its expectation does. A link between two resources is the same link in either order when it is
// symmetric.
func Run(t *testing.T, join Join, evaluate Evaluator) {
	t.Helper()
	for _, c := range Cases() {
		for _, s := range c.Scenarios {
			if !slices.Contains(c.JoinsOf(s), join) {
				continue
			}
			for i, e := range s.Expect {
				t.Run(fmt.Sprintf("%s/%s/%d", c.Name, s.Name, i), func(t *testing.T) {
					got := evaluate(t, c, s, e)
					if diff := Differences(e, got); diff != "" {
						t.Errorf("%s: %s", c.Name, diff)
					}
				})
			}
		}
	}
}

// Differences says how a result differs from an expectation, and is empty when it does not. Links are compared in a
// stable order, and a symmetric link is the same in either order. A link whose value is withheld is the same whatever
// value it says, for a read that withholds a value says none.
func Differences(want Expectation, got Result) string {
	var diffs []string
	if a, b := canonical(want.Links), canonical(got.Links); !slices.EqualFunc(a, b, linkEqual) {
		diffs = append(diffs, fmt.Sprintf("links: got %s, want %s", describe(b), describe(a)))
	}
	if a, b := sortedCuts(want.Cuts), sortedCuts(got.Cuts); !slices.Equal(a, b) {
		diffs = append(diffs, fmt.Sprintf("cuts: got %v, want %v", b, a))
	}
	if len(want.Carried) > 0 {
		a, b := slices.Clone(want.Carried), slices.Clone(got.Carried)
		b = slices.DeleteFunc(b, func(c Carried) bool {
			return !slices.ContainsFunc(a, func(w Carried) bool { return w.Resource == c.Resource })
		})
		less := func(x, y Carried) int { return strings.Compare(x.Resource, y.Resource) }
		slices.SortFunc(a, less)
		slices.SortFunc(b, less)
		if !slices.Equal(a, b) {
			diffs = append(diffs, fmt.Sprintf("keys carried: got %v, want %v", b, a))
		}
	}
	return strings.Join(diffs, "; ")
}

func linkEqual(a, b Link) bool {
	if a.Via.Withheld && b.Via.Withheld {
		a.Via.Value, b.Via.Value, a.Via.With, b.Via.With = "", "", nil, nil
	}
	withA, withB := a.Via.With, b.Via.With
	a.Via.With, b.Via.With = nil, nil
	return a == b && (withA == nil) == (withB == nil) && (withA == nil || *withA == *withB)
}

// canonical writes the links in a stable order, with the ends of a symmetric link in the order of their names.
func canonical(links []Link) []Link {
	out := slices.Clone(links)
	for i := range out {
		if out[i].Sense == SenseSymmetric && out[i].From > out[i].To {
			out[i].From, out[i].To = out[i].To, out[i].From
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.From+"\x00"+a.To+"\x00"+a.Via.Rule < b.From+"\x00"+b.To+"\x00"+b.Via.Rule
	})
	return out
}

func sortedCuts(cuts []Cut) []Cut {
	out := slices.Clone(cuts)
	slices.SortFunc(out, func(a, b Cut) int { return strings.Compare(a.Rule, b.Rule) })
	return out
}

func describe(links []Link) string {
	parts := make([]string, len(links))
	for i, l := range links {
		parts[i] = fmt.Sprintf(
			"%s -%s-> %s via %s (%s, %s)",
			l.From,
			l.Relationship,
			l.To,
			l.Via.Kind,
			l.Via.Rule,
			l.Via.Strength,
		)
		if l.Conflict {
			parts[i] += " conflict"
		}
		if l.Stub {
			parts[i] += " stub"
		}
	}
	return "[" + strings.Join(parts, "; ") + "]"
}
