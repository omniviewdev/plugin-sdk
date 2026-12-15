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
	"cmp"
	"fmt"
	"maps"
	"slices"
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
	// RulePair makes one link per pair of resources that share values of both kinds. The evidence is the least
	// shared value of each kind in byte order.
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
	// ModeStrong follows only strong links. A weak rule consumes no part of a cap and contributes no counts.
	ModeStrong Mode = ""
	// ModeAll follows every link, weak ones included.
	ModeAll Mode = "all"
)

// MaxLinksPerReference limits visible holders per reference, per shared value of a holders rule and per pair
// rule at a visited resource. It does not limit the reverse read of the resources that refer to a holder.
const MaxLinksPerReference = 8

// Rule is a rule in force: it says which keys make a link, and what the link is.
type Rule struct {
	Name string
	Join RuleJoin
	Kind string
	// With is the second kind of a pair rule, and is empty for the others.
	With string
	// Agree names the exclusive kinds a holders rule checks for conflict. A change to one at either end
	// starts a new piece of the link, even when the new piece has the same conflict flag.
	Agree []string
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

// Resource is a resource of a scenario, by a name that is the scenario's own. The lesser end of a symmetric
// link and the first holders under a cap use Environment, Type, Scope, Name, in that order, each in byte order.
type Resource struct {
	ID          string
	Plugin      string
	Environment string
	Type        string
	Scope       string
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

func compareRefs(a, b *Resource) int {
	switch {
	case a.Environment != b.Environment:
		return strings.Compare(a.Environment, b.Environment)
	case a.Type != b.Type:
		return strings.Compare(a.Type, b.Type)
	case a.Scope != b.Scope:
		return strings.Compare(a.Scope, b.Scope)
	default:
		return strings.Compare(a.Name, b.Name)
	}
}

// Via says why a link exists: the key that joined the two resources.
type Via struct {
	Kind     string
	Value    string
	Rule     string
	Strength link.Strength
	// With is the second key of a pair rule.
	With *link.Key
	// Withheld says that a kind is sensitive. A read returns neither Value nor With.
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
}

// BeyondLink is all the host may disclose of an out-of-reach end. It carries no key value, resource name,
// interval or count. Identical entries are returned once under each near end.
type BeyondLink struct {
	Kind        string
	Rule        string
	Strength    link.Strength
	Environment string
	Type        string
}

// CauseFanOut says that more visible holders matched than the join returns.
const CauseFanOut = "fanOut"

// Cut counts distinct visible holders left out by a rule. A window takes the union at its two endpoints.
type Cut struct {
	Rule  string
	Count int
	Cause string
}

// Dangling counts references of a rule that have no other visible holder. A reference resolved by a
// BeyondLink is not dangling when the host has enabled Beyond.
type Dangling struct {
	Rule  string
	Count int
}

// WindowRead says how a read compares two instants.
type WindowRead string

const (
	// Changes reports each beginning and end of a link piece in (From, To].
	Changes WindowRead = "changes"
	// Diff reports the net change between From and To.
	Diff WindowRead = "diff"
)

// Window asks for changes in the union of the two endpoint neighbourhoods.
type Window struct {
	From int
	To   int
	Read WindowRead
}

// ChangeKind says whether a piece began or ended.
type ChangeKind string

const (
	// Added marks the beginning of a piece.
	Added ChangeKind = "added"
	// Removed marks the end of a piece.
	Removed ChangeKind = "removed"
)

// LinkChange is a change at At. From and Until describe the whole piece, not clipped to the window.
// Until is exclusive and zero for an open piece, as for a Key.
type LinkChange struct {
	Kind  ChangeKind
	At    int
	Link  Link
	From  int
	Until int
}

// Carried says how many keys a resource carries after the cap of keys.
type Carried struct {
	Resource string
	Keys     int
}

// Expectation is what a read at a tick or over a window must say of the links of a scenario.
type Expectation struct {
	// At is the tick of the read. Window, when set, asks instead for changes.
	At     int
	Window *Window
	Mode   Mode
	// Root restricts a read to links touching this resource. MaxNodes limits that neighbourhood, root included.
	// Zero means no node limit.
	Root     string
	MaxNodes int
	// Beyond is set only by the host, after applying reach to a neighbourhood at a tick.
	Beyond bool
	// PageSize, when it is not 0, says that the read is made in pages of that many links, and none may repeat or be
	// skipped.
	PageSize int
	Links    []Link
	// BeyondLinks is indexed by the visible near end's ID.
	BeyondLinks map[string][]BeyondLink
	Dangling    []Dangling
	Changes     []LinkChange
	// Cuts require a Root: counts from separate roots cannot distinguish overlapping sets of omitted holders.
	Cuts []Cut
	// Carried, when it is not empty, says how many keys each resource carries: no more than MaxKeysPerResource, and
	// a link writes none.
	Carried []Carried
}

func (e Expectation) cutFault() string {
	if e.Root == "" && len(e.Cuts) > 0 {
		return "Cuts require a Root: per-root counts cannot identify distinct omitted holders"
	}
	return ""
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
	Links       []Link
	BeyondLinks map[string][]BeyondLink
	Dangling    []Dangling
	Changes     []LinkChange
	Cuts        []Cut
	Carried     []Carried
}

// Evaluator loads the scenario's keys and resources at the requested tick or across the requested window.
// A neighbourhood reports links, dangling references and any allowed beyond links; a window reports changes.
// Both report cuts.
type Evaluator func(t testing.TB, c Case, s Scenario, e Expectation) Result

// Run runs every scenario of every case that join runs, and fails t on any difference from the expected read.
// A link between two resources is the same link in either order when it is symmetric.
func Run(t *testing.T, join Join, evaluate Evaluator) {
	t.Helper()
	for _, c := range Cases() {
		for _, s := range c.Scenarios {
			if !slices.Contains(c.JoinsOf(s), join) {
				continue
			}
			for i, e := range s.Expect {
				t.Run(fmt.Sprintf("%s/%s/%d", c.Name, s.Name, i), func(t *testing.T) {
					if fault := e.cutFault(); fault != "" {
						t.Fatal(fault)
					}
					got := evaluate(t, c, s, e)
					if diff := compareResult(e, got); diff != "" {
						t.Errorf("%s: %s", c.Name, diff)
					}
				})
			}
		}
	}
}

// Differences says how a result differs from an expectation, and is empty when it does not. Order does not matter;
// duplicates do. A symmetric link is the same in either direction. A withheld value must actually be absent.
func Differences(want Expectation, got Result) string {
	if fault := want.cutFault(); fault != "" {
		return fault
	}
	return compareResult(want, got)
}

func compareResult(want Expectation, got Result) string {
	var diffs []string
	if a, b := canonical(want.Links), canonical(got.Links); !slices.EqualFunc(a, b, linkEqual) {
		diffs = append(diffs, fmt.Sprintf("links: got %s, want %s", describe(b), describe(a)))
	}
	if !sameItems(want.Cuts, got.Cuts) {
		diffs = append(diffs, fmt.Sprintf("cuts: got %v, want %v", got.Cuts, want.Cuts))
	}
	if !sameItems(want.Dangling, got.Dangling) {
		diffs = append(diffs, fmt.Sprintf("dangling: got %v, want %v", got.Dangling, want.Dangling))
	}
	if !maps.EqualFunc(want.BeyondLinks, got.BeyondLinks, sameItems[BeyondLink]) {
		diffs = append(diffs, fmt.Sprintf("beyond: got %v, want %v", got.BeyondLinks, want.BeyondLinks))
	}
	if a, b := canonicalChanges(want.Changes), canonicalChanges(got.Changes); !slices.EqualFunc(a, b, changeEqual) {
		diffs = append(diffs, fmt.Sprintf("changes: got %v, want %v", b, a))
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

func sameItems[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	if slices.Equal(a, b) {
		return true
	}
	counts := make(map[T]int, len(a))
	for _, x := range a {
		counts[x]++
	}
	for _, x := range b {
		if counts[x] == 0 {
			return false
		}
		counts[x]--
	}
	return true
}

func linkEqual(a, b Link) bool {
	withA, withB := a.Via.With, b.Via.With
	a.Via.With, b.Via.With = nil, nil
	return a == b && (withA == nil) == (withB == nil) && (withA == nil || *withA == *withB)
}

func orient(l *Link) {
	if l.Sense == SenseSymmetric && l.From > l.To {
		l.From, l.To = l.To, l.From
	}
}

func compareLinks(a, b Link) int {
	return cmp.Or(strings.Compare(a.From, b.From), strings.Compare(a.To, b.To),
		strings.Compare(a.Via.Rule, b.Via.Rule), strings.Compare(a.Via.Value, b.Via.Value))
}

func canonical(links []Link) []Link {
	out := slices.Clone(links)
	for i := range out {
		orient(&out[i])
	}
	slices.SortFunc(out, compareLinks)
	return out
}

func changeEqual(a, b LinkChange) bool {
	return a.Kind == b.Kind && a.At == b.At && a.From == b.From && a.Until == b.Until && linkEqual(a.Link, b.Link)
}

func canonicalChanges(changes []LinkChange) []LinkChange {
	out := slices.Clone(changes)
	for i := range out {
		orient(&out[i].Link)
	}
	slices.SortFunc(out, compareChanges)
	return out
}

func compareChanges(a, b LinkChange) int {
	return cmp.Or(cmp.Compare(a.At, b.At), cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.From, b.From), cmp.Compare(a.Until, b.Until), compareLinks(a.Link, b.Link))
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
		if l.Via.With != nil {
			parts[i] += fmt.Sprintf(" with %s=%q", l.Via.With.Kind, l.Via.With.Value)
		}
	}
	return "[" + strings.Join(parts, "; ") + "]"
}
