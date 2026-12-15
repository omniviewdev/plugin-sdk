package linktest

import (
	"fmt"
	"strconv"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

// The ticks of the cases: a read is at a tick, and a key is carried from one tick until another.
const (
	tickSecond = 2
	linkedAt   = 3
	tickEnds   = 4
	tickAfter  = 5
	tickLater  = 6
)

// The values that the cases use. Every one is a value of its kind as the kind writes it, so a case need not
// normalize it.
const (
	groupA    = "sg-0123456789abcdef0"
	groupB    = "sg-0fedcba9876543210"
	instance  = "i-0123456789abcdef0"
	accountA  = "123456789012"
	accountB  = "210987654321"
	authority = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	other     = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	origin    = "https://cluster.example"
	otherHost = "https://elsewhere.example"
	hostName  = "app.example.org"
	serial    = "sn-0001"
	serialDef = "acme.serial"
)

func holds(kind, value string) Key {
	return Key{Key: link.Key{Kind: kind, Value: value, Relationship: ""}, From: 0, Until: 0}
}

func refers(relationship, kind, value string) Key {
	return Key{Key: link.Key{Kind: kind, Value: value, Relationship: relationship}, From: 0, Until: 0}
}

func (k Key) from(tick int) Key {
	k.From = tick
	return k
}

func (k Key) until(tick int) Key {
	k.Until = tick
	return k
}

// res makes a resource of a plugin. A plugin has one environment, named for it, unless a case says otherwise.
func res(id, plugin, kind, name string, keys ...Key) Resource {
	return Resource{
		ID:           id,
		Plugin:       plugin,
		Environment:  plugin + "-env",
		Type:         kind,
		Name:         name,
		Keys:         keys,
		Live:         false,
		RecordedFrom: 0,
		Outside:      false,
	}
}

func live(r Resource) Resource {
	r.Live = true
	return r
}

func outside(r Resource) Resource {
	r.Outside = true
	return r
}

// The rules in force.
func usesGroup() Rule {
	return Rule{
		Name:         "uses aws.vpc.id",
		Join:         RuleReference,
		Kind:         link.KindAWSVPCID,
		With:         "",
		Relationship: "uses",
		Sense:        SenseForward,
		Strength:     link.Strong,
	}
}

func sameInstance() Rule {
	return Rule{
		Name:         "same aws.ec2.instance",
		Join:         RuleHolders,
		Kind:         link.KindAWSEC2Instance,
		With:         "",
		Relationship: link.RelationshipSameResource,
		Sense:        SenseSymmetric,
		Strength:     link.Strong,
	}
}

func exposesName() Rule {
	return Rule{
		Name:         "exposes dns.name",
		Join:         RuleReference,
		Kind:         link.KindDNSName,
		With:         "",
		Relationship: "exposes",
		Sense:        SenseForward,
		Strength:     link.Weak,
	}
}

func usesSerial() Rule {
	return Rule{
		Name:         "uses acme.serial",
		Join:         RuleReference,
		Kind:         serialDef,
		With:         "",
		Relationship: "uses",
		Sense:        SenseForward,
		Strength:     link.Strong,
	}
}

func sameCluster() Rule {
	pair := link.PairRules()[0]
	return Rule{
		Name:         "same x509.spki with http.origin",
		Join:         RulePair,
		Kind:         pair.Kind,
		With:         pair.With,
		Relationship: pair.Relationship,
		Sense:        SenseSymmetric,
		Strength:     pair.Strength,
	}
}

// made says a link that a rule makes between two resources of a scenario, over a key.
func made(rule Rule, from, to, value string) Link {
	return Link{
		From: from, To: to, Relationship: rule.Relationship, Sense: rule.Sense, Conflict: false, Stub: false,
		Via: Via{Kind: rule.Kind, Value: value, Rule: rule.Name, Strength: rule.Strength, With: nil, Withheld: false},
	}
}

func at(tick int, links ...Link) Expectation {
	return Expectation{At: tick, Mode: ModeAll, Root: "", PageSize: 0, Links: links, Cuts: nil, Carried: nil}
}

func both() []Join { return []Join{JoinStore, JoinHub} }

func newCase(name string, joins []Join, rules []Rule, scenarios ...Scenario) Case {
	return Case{Name: name, Joins: joins, Kinds: nil, Sensitive: nil, Rules: rules, Scenarios: scenarios}
}

func scenario(name string, resources []Resource, expect ...Expectation) Scenario {
	return Scenario{Name: name, Resources: resources, Expect: expect, Joins: nil}
}

// Cases returns the cases of the conformance of links: the ones that every join, the history's and the host's over
// what is live, must give the same links for. Each is data: the resources of a world with their keys over ticks, the
// rules in force, and what a read at a tick says of the links. Plugins and kinds in them are made up; the core kinds
// are the SDK's.
func Cases() []Case {
	return []Case{
		eitherEndFirst(), asOf(), removal(), symmetric(), noExtraKeyRows(), pairRule(), noSelfLink(), stub(), weakMarked(),
		weakLeftOut(), conflict(), fanOut(), sensitive(), maxKeys(), recordedAndLive(), twoProfiles(),
	}
}

// ingressAndGroup is the world of most cases: a resource of one plugin refers to a security group that a resource of
// another holds. The group is the end that the hub holds live.
func ingressAndGroup(reference, holder Key) []Resource {
	return []Resource{
		res("ingress", "acme", "ingresses", "web", reference),
		live(res("group", "gizmo", "groups", "web-sg", holder)),
	}
}

func eitherEndFirst() Case {
	rule := usesGroup()
	expect := at(linkedAt, made(rule, "ingress", "group", groupA))
	return newCase(
		"either end first: both orders give the same links",
		both(),
		[]Rule{rule},
		scenario(
			"the reference first",
			ingressAndGroup(
				refers("uses", link.KindAWSVPCID, groupA).from(1),
				holds(link.KindAWSVPCID, groupA).from(tickSecond),
			),
			expect,
		),
		scenario(
			"the holder first",
			ingressAndGroup(
				refers("uses", link.KindAWSVPCID, groupA).from(tickSecond),
				holds(link.KindAWSVPCID, groupA).from(1),
			),
			expect,
		),
	)
}

func asOf() Case {
	rule := usesGroup()
	return newCase("as-of before, during and after", []Join{JoinStore}, []Rule{rule},
		scenario(
			"a link that lasts from tick 2 to tick 5",
			ingressAndGroup(
				refers("uses", link.KindAWSVPCID, groupA).from(tickSecond).until(tickAfter),
				holds(link.KindAWSVPCID, groupA).from(1),
			),
			at(1),
			at(linkedAt, made(rule, "ingress", "group", groupA)),
			at(tickLater),
		),
	)
}

func removal() Case {
	rule := usesGroup()
	expect := []Expectation{at(linkedAt, made(rule, "ingress", "group", groupA)), at(tickAfter)}
	return newCase(
		"removal of either key closes the link",
		both(),
		[]Rule{rule},
		scenario(
			"the reference ends",
			ingressAndGroup(refers("uses", link.KindAWSVPCID, groupA).until(tickEnds), holds(link.KindAWSVPCID, groupA)),
			expect...),
		scenario(
			"the holder ends",
			ingressAndGroup(refers("uses", link.KindAWSVPCID, groupA), holds(link.KindAWSVPCID, groupA).until(tickEnds)),
			expect...),
	)
}

// nodeAndInstance is a resource of one plugin and a resource of another that hold one instance.
func nodeAndInstance() []Resource {
	return []Resource{
		res("node", "acme", "nodes", "node-1", holds(link.KindAWSEC2Instance, instance)),
		live(res("vm", "gizmo", "instances", "vm-1", holds(link.KindAWSEC2Instance, instance))),
	}
}

func symmetric() Case {
	rule := sameInstance()
	one := made(rule, "node", "vm", instance)
	fromNode, fromVM := at(1, one), at(1, one)
	fromNode.Root, fromVM.Root = "node", "vm"
	return newCase("same_resource is symmetric and returned once", both(), []Rule{rule},
		scenario("two holders of one instance", nodeAndInstance(), at(1, one), fromNode, fromVM))
}

func noExtraKeyRows() Case {
	rule := sameInstance()
	expect := at(1, made(rule, "node", "vm", instance))
	expect.Carried = []Carried{{Resource: "node", Keys: 1}, {Resource: "vm", Keys: 1}}
	return newCase("same_resource writes no extra key rows", []Join{JoinStore}, []Rule{rule},
		scenario("two holders of one instance", nodeAndInstance(), expect))
}

func pairRule() Case {
	rule := sameCluster()
	connection := func(host string) []Resource {
		return []Resource{
			res(
				"connection",
				"acme",
				"connections",
				"prod",
				holds(link.KindX509SPKI, authority),
				holds(link.KindHTTPOrigin, origin),
			),
			live(
				res(
					"cluster",
					"gizmo",
					"clusters",
					"prod",
					holds(link.KindX509SPKI, authority),
					holds(link.KindHTTPOrigin, host),
				),
			),
		}
	}
	linked := made(rule, "connection", "cluster", authority)
	linked.Via.With = &link.Key{Kind: link.KindHTTPOrigin, Value: origin, Relationship: ""}
	differentAuthority := connection(origin)
	differentAuthority[1].Keys[0].Value = other
	return newCase("combined spki and origin rule", both(), []Rule{rule},
		scenario("both keys match", connection(origin), at(1, linked)),
		scenario("only the authority matches", connection(otherHost), at(1)),
		scenario("only the origin matches", differentAuthority, at(1)),
	)
}

func noSelfLink() Case {
	reference := usesGroup()
	same := sameInstance()
	return newCase("no self link", both(), []Rule{reference, same},
		scenario(
			"a resource that refers to a value it holds",
			[]Resource{
				live(
					res(
						"web",
						"acme",
						"widgets",
						"web",
						refers("uses", link.KindAWSVPCID, groupA),
						holds(link.KindAWSVPCID, groupA),
						holds(link.KindAWSEC2Instance, instance),
					),
				),
			},
			at(1),
		),
		scenario("and another that holds it too",
			[]Resource{
				res(
					"web",
					"acme",
					"widgets",
					"web",
					refers("uses", link.KindAWSVPCID, groupA),
					holds(link.KindAWSVPCID, groupA),
				),
				live(res("group", "gizmo", "groups", "web-sg", holds(link.KindAWSVPCID, groupA))),
			},
			at(1, made(reference, "web", "group", groupA))),
	)
}

func stub() Case {
	rule := usesGroup()
	out := made(rule, "ingress", "group", groupA)
	out.Stub, out.Via.Withheld = true, true
	resources := ingressAndGroup(refers("uses", link.KindAWSVPCID, groupA), holds(link.KindAWSVPCID, groupA))
	resources[1] = outside(resources[1])
	return newCase("out of reach gives a stub without value", []Join{JoinHub}, []Rule{rule},
		scenario("the far end is outside the reach", resources, at(1, out)))
}

func weakWorld() []Resource {
	return []Resource{
		res("ingress", "acme", "ingresses", "web", refers("exposes", link.KindDNSName, hostName)),
		live(res("record", "gizmo", "records", "app", holds(link.KindDNSName, hostName))),
	}
}

func weakMarked() Case {
	rule := exposesName()
	return newCase("weak is marked weak", both(), []Rule{rule},
		scenario("a link by a shared name", weakWorld(), at(1, made(rule, "ingress", "record", hostName))))
}

func weakLeftOut() Case {
	rule := exposesName()
	strong := at(1)
	strong.Mode = ModeStrong
	return newCase("weak is left out of checks by default", []Join{JoinHub}, []Rule{rule},
		scenario("a link by a shared name", weakWorld(), strong, at(1, made(rule, "ingress", "record", hostName))))
}

func conflict() Case {
	rule := sameInstance()
	world := func(account string) []Resource {
		return []Resource{
			res(
				"a",
				"acme",
				"instances",
				"web-1",
				holds(link.KindAWSEC2Instance, instance),
				holds(link.KindAWSAccount, accountA),
			),
			live(
				res(
					"b",
					"gizmo",
					"instances",
					"web-1",
					holds(link.KindAWSEC2Instance, instance),
					holds(link.KindAWSAccount, account),
				),
			),
		}
	}
	disagree := made(rule, "a", "b", instance)
	disagree.Conflict = true
	return newCase("conflict on one exclusive identity with two accounts", both(), []Rule{rule},
		scenario("two accounts", world(accountB), at(1, disagree)),
		scenario("one account", world(accountA), at(1, made(rule, "a", "b", instance))),
	)
}

func fanOut() Case {
	rule := usesGroup()
	var holders, referrers []Resource
	var forward, reverse []Link
	for i := 1; i <= MaxLinksPerReference+1; i++ {
		id := "h" + strconv.Itoa(i)
		holders = append(
			holders,
			live(res(id, "gizmo", "groups", "group-"+strconv.Itoa(i), holds(link.KindAWSVPCID, groupA))),
		)
		if i <= MaxLinksPerReference {
			forward = append(forward, made(rule, "r", id, groupA))
		}
		ref := "r" + strconv.Itoa(i)
		referrers = append(
			referrers,
			res(ref, "acme", "widgets", "widget-"+strconv.Itoa(i), refers("uses", link.KindAWSVPCID, groupA)),
		)
		reverse = append(reverse, made(rule, ref, "h", groupA))
	}
	cut := at(1, forward...)
	cut.Root, cut.Cuts = "r", []Cut{{Rule: rule.Name, Count: 1}}
	paged := at(1, reverse...)
	paged.Root, paged.PageSize = "h", 4
	return newCase(
		"fan-out truncates at 8 with a count, and the reverse side paginates",
		both(),
		[]Rule{rule},
		scenario(
			"nine holders of one value",
			append(
				[]Resource{res("r", "acme", "widgets", "widget", refers("uses", link.KindAWSVPCID, groupA))},
				holders...),
			cut,
		),
		scenario(
			"nine resources that refer to one holder",
			append(
				[]Resource{live(res("h", "gizmo", "groups", "group", holds(link.KindAWSVPCID, groupA)))},
				referrers...),
			paged,
		),
	)
}

func sensitive() Case {
	rule := usesSerial()
	hidden := made(rule, "a", "b", serial)
	hidden.Via.Withheld = true
	c := newCase("sensitive values are hashed and withheld", both(), []Rule{rule},
		scenario("a link by a kind that the host declares sensitive",
			[]Resource{
				res("a", "acme", "widgets", "widget", refers("uses", serialDef, serial)),
				live(res("b", "gizmo", "gadgets", "gadget", holds(serialDef, serial))),
			},
			at(1, hidden)))
	c.Kinds = []link.KindSpec{
		{Name: serialDef, Form: link.FormLower, Prefix: "", Cardinality: link.Exclusive, Strength: link.Strong},
	}
	c.Sensitive = []string{serialDef}
	return c
}

func maxKeys() Case {
	keys := make([]Key, link.MaxKeysPerResource+1)
	for i := range keys {
		keys[i] = holds(link.KindAWSVPCID, fmt.Sprintf("sg-%08x", i+1))
	}
	expect := at(1)
	expect.Carried = []Carried{{Resource: "big", Keys: link.MaxKeysPerResource}}
	return newCase(
		"MaxNodeKeys is respected",
		[]Join{JoinStore},
		nil,
		scenario(
			"a resource with one key more than a resource carries",
			[]Resource{res("big", "acme", "widgets", "big", keys...)},
			expect,
		),
	)
}

func recordedAndLive() Case {
	rule := usesGroup()
	linked := at(linkedAt, made(rule, "ingress", "group", groupA))
	world := func(group Resource) []Resource {
		return []Resource{res("ingress", "acme", "ingresses", "web", refers("uses", link.KindAWSVPCID, groupA)), group}
	}
	group := res("group", "gizmo", "groups", "web-sg", holds(link.KindAWSVPCID, groupA))
	becomes := live(group)
	becomes.RecordedFrom = tickEnds
	recorded := scenario("both ends are recorded", world(group), linked)
	recorded.Joins = both()
	holderLive := scenario("the holder is live only", world(live(group)), linked)
	holderLive.Joins = []Join{JoinHub}
	mid := scenario(
		"the holder is recorded from tick 4: one link before and after",
		world(becomes),
		at(linkedAt, made(rule, "ingress", "group", groupA)),
		at(tickAfter, made(rule, "ingress", "group", groupA)),
	)
	mid.Joins = []Join{JoinHub}
	return newCase("a recorded end joins a live end", both(), []Rule{rule}, recorded, holderLive, mid)
}

func twoProfiles() Case {
	rule := sameInstance()
	one := res("a", "gizmo", "instances", "web-1", holds(link.KindAWSEC2Instance, instance))
	one.Environment = "profile-a"
	two := live(res("b", "gizmo", "instances", "web-1", holds(link.KindAWSEC2Instance, instance)))
	two.Environment = "profile-b"
	return newCase(
		"exclusive same_resource across two profiles of one account",
		both(),
		[]Rule{rule},
		scenario(
			"one instance listed through two profiles",
			[]Resource{one, two},
			at(1, made(rule, "a", "b", instance)),
		),
	)
}

// ValidateCases checks that the cases are well made: that a join, a rule, a key and an expectation are what they
// say, and that every name a case uses is one of its own. It returns every fault it finds.
func ValidateCases() []error {
	var faults []error
	names := map[string]bool{}
	for _, c := range Cases() {
		if names[c.Name] {
			faults = append(faults, fmt.Errorf("two cases are named %q", c.Name))
		}
		names[c.Name] = true
		faults = append(faults, validateCase(c)...)
	}
	return faults
}

func validateCase(c Case) []error {
	var faults []error
	fault := func(format string, args ...any) {
		faults = append(faults, fmt.Errorf("%s: %s", c.Name, fmt.Sprintf(format, args...)))
	}
	table, err := c.Table()
	if err != nil {
		fault("the kinds are not valid: %v", err)
		return faults
	}
	rules := map[string]Rule{}
	for _, rule := range c.Rules {
		if _, again := rules[rule.Name]; again || rule.Name == "" {
			fault("a rule has no name, or two are named %q", rule.Name)
		}
		rules[rule.Name] = rule
		faults = append(faults, validateRule(c, table, rule)...)
	}
	if len(c.Joins) == 0 || len(c.Scenarios) == 0 {
		fault("a case runs against a join, and has a scenario")
	}
	for _, join := range c.Joins {
		if join != JoinStore && join != JoinHub {
			fault("the join %q is none", join)
		}
	}
	for _, s := range c.Scenarios {
		faults = append(faults, validateScenario(c, table, rules, s)...)
	}
	return faults
}

func validateRule(c Case, table *link.Table, rule Rule) []error {
	var faults []error
	fault := func(format string, args ...any) {
		faults = append(faults, fmt.Errorf("%s: rule %q: %s", c.Name, rule.Name, fmt.Sprintf(format, args...)))
	}
	kind, ok := table.Lookup(rule.Kind)
	if !ok {
		fault("the kind %q is not known", rule.Kind)
	}
	if rule.Relationship == "" || !rule.Strength.Valid() {
		fault("a rule has a relationship and a strength")
	}
	switch rule.Join {
	case RuleReference:
		if rule.With != "" || rule.Sense == SenseSymmetric && rule.Relationship != link.RelationshipSameResource {
			fault("a reference rule has no second kind, and reads one way unless it is same_resource")
		}
	case RuleHolders:
		if ok && kind.Cardinality != link.Exclusive || rule.With != "" || rule.Sense != SenseSymmetric {
			fault("a holders rule joins an exclusive kind and is symmetric")
		}
	case RulePair:
		if _, known := table.Lookup(rule.With); !known || rule.Sense != SenseSymmetric {
			fault("a pair rule names a second kind that is known and is symmetric")
		}
	default:
		fault("the join %q is none", rule.Join)
	}
	return faults
}

// validateKey says what is wrong with a key of a resource, and is empty when nothing is.
func validateKey(table *link.Table, k Key) string {
	kind, ok := table.Lookup(k.Kind)
	if value, accepted := kind.Normalize(k.Value); !ok || !accepted || value != k.Value {
		return "a key is not a value of the kind " + k.Kind + " as it writes it"
	}
	if k.From < 0 || k.Until != 0 && k.Until <= k.From {
		return "a key ends after it begins"
	}
	return ""
}

func validateScenario(c Case, table *link.Table, rules map[string]Rule, s Scenario) []error {
	var faults []error
	fault := func(format string, args ...any) {
		faults = append(faults, fmt.Errorf("%s: scenario %q: %s", c.Name, s.Name, fmt.Sprintf(format, args...)))
	}
	ids := map[string]bool{}
	for _, r := range s.Resources {
		if ids[r.ID] || r.ID == "" || r.Plugin == "" || r.Type == "" || r.Name == "" {
			fault("a resource has an ID, a plugin, a type and a name, and no two have the same ID (%q)", r.ID)
		}
		ids[r.ID] = true
		if r.RecordedFrom != 0 && !r.Live {
			fault("%s is recorded from a tick, so it is live before it", r.ID)
		}
		for _, k := range r.Keys {
			if problem := validateKey(table, k); problem != "" {
				fault("%s: %s", r.ID, problem)
			}
		}
	}
	for _, e := range s.Expect {
		faults = append(faults, validateExpectation(c, rules, ids, s, e)...)
	}
	if len(s.Expect) == 0 {
		fault("a scenario is read")
	}
	for _, join := range s.Joins {
		if join != JoinStore && join != JoinHub {
			fault("the join %q is none", join)
		}
	}
	return faults
}

func validateExpectation(c Case, rules map[string]Rule, ids map[string]bool, s Scenario, e Expectation) []error {
	var faults []error
	fault := func(format string, args ...any) {
		faults = append(
			faults,
			fmt.Errorf("%s: scenario %q at %d: %s", c.Name, s.Name, e.At, fmt.Sprintf(format, args...)),
		)
	}
	if e.At < 1 || e.PageSize < 0 || e.Root != "" && !ids[e.Root] {
		fault("a read is at a tick of 1 or more, in pages of 0 or more, from a resource of the scenario")
	}
	for _, l := range e.Links {
		rule, known := rules[l.Via.Rule]
		if !ids[l.From] || !ids[l.To] || !known || l.Via.Kind != rule.Kind || l.Relationship != rule.Relationship ||
			l.Sense != rule.Sense {
			fault("the link %s to %s is made by a rule of the case between resources of the scenario", l.From, l.To)
		}
	}
	for _, cut := range e.Cuts {
		if _, known := rules[cut.Rule]; !known || cut.Count < 1 {
			fault("a cut is of a rule of the case, and of one or more")
		}
	}
	for _, carried := range e.Carried {
		if !ids[carried.Resource] {
			fault("%q carries keys, and is no resource of the scenario", carried.Resource)
		}
	}
	return faults
}
