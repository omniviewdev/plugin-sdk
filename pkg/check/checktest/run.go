package checktest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// TB is what Run reports to. A *testing.T is one.
type TB interface {
	Helper()
	Errorf(format string, args ...any)
}

// Run compiles the packs of one owner and runs every fixture that a check names under tests, from the files under
// dir. See the package documentation for what fails.
func Run(t TB, packs []check.Pack, dir string) {
	t.Helper()
	if problem := forkProblem(debug.ReadBuildInfo()); problem != "" {
		t.Errorf("%s", problem)
		return
	}
	for _, failure := range run(packs, dir) {
		t.Errorf("%s", failure)
	}
}

// fixtureDirectory is where a pack keeps its fixtures by habit.
const fixtureDirectory = "fixtures"

// The host facts that every subject has, which a related object takes from the subject that it is.
const (
	factName = "name"
	factType = "type"
)

// harness is one Run.
type harness struct {
	owner    string
	lib      *eval.Library
	failures []string
	// reported holds the problems of a check for a type that are already said.
	reported map[string]bool
}

func (h *harness) failf(format string, args ...any) {
	h.failures = append(h.failures, fmt.Sprintf(format, args...))
}

// named is the outcomes that the checks claim a fixture proves, by check id.
type named map[string][]check.Outcome

func run(packs []check.Pack, dir string) []string {
	h := &harness{owner: "", lib: nil, failures: nil, reported: map[string]bool{}}
	for _, pack := range packs {
		if len(pack.Checks) > 0 {
			h.owner, _, _ = strings.Cut(pack.Checks[0].ID, "/")
			break
		}
	}
	lib, issues := eval.Compile(h.owner, packs...)
	h.lib = lib
	for _, issue := range issues {
		h.failf("check %s: %s: %s", issue.Check, issue.Field, issue.Message)
	}
	if len(lib.Checks()) == 0 {
		h.failf("the packs hold no check that compiles")
		return h.failures
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		h.failf("%v", err)
		return h.failures
	}
	defer func() { _ = root.Close() }()
	fixtures := h.named()
	for _, path := range slices.Sorted(maps.Keys(fixtures)) {
		data, readErr := readFixture(root, path)
		if readErr != nil {
			h.failf("fixture %s: %v", path, readErr)
			continue
		}
		h.fixture(path, data, fixtures[path])
	}
	h.unnamed(root.FS(), packs)
	return h.failures
}

// unnamed fails each YAML file that lies where fixtures do and that no check names: its author may think that it
// runs. Fixtures lie in fixtures/, at any depth, and in the directory of each fixture that a check names.
func (h *harness) unnamed(files fs.FS, packs []check.Pack) {
	named, directories := testPaths(packs)
	found := map[string]bool{}
	note := func(name string, entry fs.DirEntry) {
		ext := path.Ext(name)
		if !entry.IsDir() && (ext == ".yaml" || ext == ".yml") && !named[name] {
			found[name] = true
		}
	}
	for directory := range directories {
		// A directory that cannot be listed holds no fixture: reading the one named in it has failed.
		entries, _ := fs.ReadDir(files, directory)
		for _, entry := range entries {
			note(path.Join(directory, entry.Name()), entry)
		}
	}
	err := fs.WalkDir(files, fixtureDirectory, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		note(name, entry)
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.failf("%v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		h.failf("fixture %s: no check names it under tests, so it does not run", name)
	}
}

// testPaths returns the fixtures that the checks of the packs name, and the directories that hold them.
func testPaths(packs []check.Pack) (map[string]bool, map[string]bool) {
	named, directories := map[string]bool{}, map[string]bool{}
	for _, pack := range packs {
		for i := range pack.Checks {
			if tests := pack.Checks[i].Tests; tests != nil {
				for _, name := range slices.Concat(tests.Fires, tests.Clears, tests.Unknown) {
					named[path.Clean(name)] = true
					directories[path.Dir(path.Clean(name))] = true
				}
			}
		}
	}
	return named, directories
}

// named returns the fixtures of the checks, and says which check lacks one of the three.
func (h *harness) named() map[string]named {
	out := map[string]named{}
	for _, c := range h.lib.Checks() {
		tests := c.Data().Tests
		if tests == nil {
			tests = &check.Tests{Fires: nil, Clears: nil, Unknown: nil}
		}
		for _, list := range []struct {
			name    string
			outcome check.Outcome
			paths   []string
		}{
			{"fires", check.OutcomeFire, tests.Fires},
			{"clears", check.OutcomeClear, tests.Clears},
			{"unknown", check.OutcomeUnknown, tests.Unknown},
		} {
			if len(list.paths) == 0 {
				h.failf("check %s has no %s fixture", c.Data().ID, list.name)
			}
			for _, path := range list.paths {
				if out[path] == nil {
					out[path] = named{}
				}
				out[path][c.Data().ID] = append(out[path][c.Data().ID], list.outcome)
			}
		}
	}
	return out
}

// world is the subjects of one fixture, ready to be judged.
type world struct {
	path     string
	fixture  *fixture
	subjects []judged
	byID     map[string]int
}

// judged is a subject as the evaluator reads it.
type judged struct {
	given    *subject
	provider string
	key      string
	facts    facts
	env      eval.Env
}

type facts map[string]resourcev2.FactValue

// Lookup implements eval.FactReader.
func (f facts) Lookup(name string) (resourcev2.FactValue, bool) {
	value, ok := f[name]
	return value, ok
}

func (h *harness) fixture(path string, data *fixture, claims named) {
	w, problems := h.world(path, data)
	for _, problem := range problems {
		h.failf("fixture %s: %s", path, problem)
	}
	if len(problems) > 0 {
		return
	}
	var found []result
	judges, targets := judgedChecks(data, claims), h.linkTargets(data)
	for _, c := range h.lib.Checks() {
		id := c.Data().ID
		if !judges[id] && !targets[id] {
			continue
		}
		for i := range w.subjects {
			if !c.Matches(w.subjects[i].provider, w.subjects[i].given.Type) {
				continue
			}
			if !judges[id] && !h.judgeable(w, c, &w.subjects[i]) {
				continue
			}
			found = append(found, h.evaluate(w, c, &w.subjects[i])...)
		}
	}
	h.compare(w, claims, found)
}

// judgedChecks returns the ids of the checks that a fixture is evaluated for: those that name it, those that it
// expects a result of and those at the other end of a link that it expects. The others need nothing of it.
func judgedChecks(data *fixture, claims named) map[string]bool {
	out := map[string]bool{}
	for id := range claims {
		out[id] = true
	}
	for i := range data.Expect {
		want := &data.Expect[i]
		out[want.Check] = true
		if want.Links != nil {
			for _, link := range *want.Links {
				out[link.Check] = true
			}
		}
	}
	return out
}

// linkTargets returns the ids of the checks that a finding can be linked to whose links a fixture expects, an
// empty list included: that there is no other link is held only by judging them.
func (h *harness) linkTargets(data *fixture) map[string]bool {
	out := map[string]bool{}
	for i := range data.Expect {
		if data.Expect[i].Links == nil {
			continue
		}
		for _, id := range h.lib.LinkTargets(data.Expect[i].Check) {
			out[id] = true
		}
	}
	return out
}

// judgeable reports whether a check that is judged only for the links of a fixture compiles for a subject, and
// says what the fixture lacks where it does not.
func (h *harness) judgeable(w *world, c *eval.Check, s *judged) bool {
	program, issues := c.Program(s.env)
	if program != nil {
		return true
	}
	said := w.path + " " + c.Data().ID + " " + s.given.Type
	if !h.reported[said] {
		h.reported[said] = true
		for _, issue := range issues {
			h.failf("fixture %s: links: the check %s can be linked to and cannot be judged for the type %s: %s: %s",
				w.path, c.Data().ID, s.given.Type, issue.Field, issue.Message)
		}
	}
	return false
}

// expected holds what the expectations of a fixture say by themselves: each item of evidence has a value or the
// reason it has none.
func expected(data *fixture, add func(string, ...any)) {
	for i := range data.Expect {
		want := &data.Expect[i]
		for _, name := range slices.Sorted(maps.Keys(want.NoEvidence)) {
			if !want.NoEvidence[name].Valid() {
				add("expect[%d].no_evidence.%s: %q is not a reason", i, name, want.NoEvidence[name])
			}
			if _, both := want.Evidence[name]; both {
				add("expect[%d]: %s is in both evidence and no_evidence", i, name)
			}
		}
	}
}

// world reads the types and the subjects of a fixture, and says what is wrong with them.
func (h *harness) world(path string, data *fixture) (*world, []string) {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if data.Now == nil {
		add("now: a fixture says the time of its evaluations")
	}
	for id := range data.Params {
		if _, ok := h.lib.Check(id); !ok {
			add("params.%s: no check has this id", id)
		}
	}
	expected(data, add)
	types := map[string]resourcev2.ResourceType{}
	for i, raw := range data.Types {
		typ, err := strictType(raw)
		if err != nil {
			add("types[%d]: %v", i, err)
			continue
		}
		types[typ.Type] = typ
	}
	if len(problems) > 0 {
		return nil, problems
	}
	w := &world{path: path, fixture: data, subjects: nil, byID: map[string]int{}}
	for i := range data.Subjects {
		at := fmt.Sprintf("subjects[%d]", i)
		ready, err := h.subject(types, &data.Subjects[i])
		switch {
		case err != nil:
			add("%s: %v", at, err)
		case w.has(ready.given.ID):
			add("%s: another subject has the id %s", at, ready.given.ID)
		default:
			w.byID[ready.given.ID] = len(w.subjects)
			w.subjects = append(w.subjects, ready)
		}
	}
	for i := range w.subjects {
		w.references(i, add)
	}
	return w, problems
}

// references holds what the bindings of a subject name: a reason, and the other subjects. A related object that is
// a subject has its type and name.
func (w *world) references(i int, add func(string, ...any)) {
	for name, given := range w.subjects[i].given.Bindings {
		if given.Status != "" && !given.Status.Valid() {
			add("subjects[%d].bindings.%s.status: %s is not a reason", i, name, given.Status)
		}
		for j := range given.Related {
			node := &given.Related[j]
			at := fmt.Sprintf("subjects[%d].bindings.%s.related[%d]", i, name, j)
			switch {
			case node.Subject == "":
			case !w.has(node.Subject):
				add("%s: no subject has the id %s", at, node.Subject)
			default:
				w.isSubject(node, at, add)
			}
		}
	}
}

// isSubject gives a related object the type and the name of the subject that it is, and refuses other ones.
func (w *world) isSubject(node *relatedNode, at string, add func(string, ...any)) {
	other := &w.subjects[w.byID[node.Subject]]
	for _, member := range []struct {
		name  string
		value *string
		is    string
	}{
		{factType, &node.Type, other.given.Type},
		{factName, &node.Name, *other.facts[factName].String},
	} {
		switch *member.value {
		case "", member.is:
			*member.value = member.is
		default:
			add("%s.%s: the subject %s has the %s %s", at, member.name, node.Subject, member.name, member.is)
		}
	}
}

func (w *world) has(id string) bool {
	_, ok := w.byID[id]
	return ok
}

func (h *harness) subject(types map[string]resourcev2.ResourceType, given *subject) (judged, error) {
	out := judged{given: given, provider: given.Provider, key: "", facts: nil, env: eval.Env{Facts: nil, Body: nil}}
	if out.provider == "" {
		out.provider = h.owner
	}
	typ, ok := types[given.Type]
	if !ok {
		return out, fmt.Errorf("type: the fixture declares no type %s", given.Type)
	}
	address := resourcev2.DurableAddress{
		Provider: out.provider, Type: given.Type, Scope: []resourcev2.ScopeEntry{}, ID: given.Address.ID,
	}
	for _, dimension := range slices.Sorted(maps.Keys(given.Address.Scope)) {
		address.Scope = append(address.Scope,
			resourcev2.ScopeEntry{Dimension: dimension, Value: given.Address.Scope[dimension]})
	}
	key, durable, err := check.DurableSubjectKey(out.provider, typ.Environment, address)
	switch {
	case err != nil:
		return out, fmt.Errorf("address: %w", err)
	case !durable:
		return out, fmt.Errorf("type %s has no strong environment, so a finding on it has no stable fingerprint",
			given.Type)
	}
	out.key = key
	if out.env.Facts, err = eval.NewFacts(typ); err != nil {
		return out, fmt.Errorf("type %s: %w", given.Type, err)
	}
	out.facts, err = factsOf(typ, given)
	if err != nil {
		return out, err
	}
	declared := h.bindingNames(out.provider, given.Type)
	for name := range given.Bindings {
		if !declared[name] {
			return out, fmt.Errorf("bindings.%s: no check of this type has a binding of this name", name)
		}
	}
	return out, nil
}

func (h *harness) bindingNames(provider, typ string) map[string]bool {
	out := map[string]bool{}
	for _, c := range h.lib.Checks() {
		if c.Matches(provider, typ) {
			for name := range c.Data().Bind {
				out[name] = true
			}
		}
	}
	return out
}

// factsOf returns the facts of a subject: those it gives, which its type must declare with their kinds, and the
// host's own where it leaves them out.
func factsOf(typ resourcev2.ResourceType, given *subject) (facts, error) {
	kinds := map[string]resourcev2.FactKind{
		factName: resourcev2.FactKindString, factType: resourcev2.FactKindString,
		"labels": resourcev2.FactKindStringMap,
	}
	out := facts{factName: resourcev2.StringFact(given.Address.ID), factType: resourcev2.StringFact(given.Type)}
	for _, field := range typ.Facts {
		kinds[field.Name] = field.Kind
	}
	for _, list := range [][]resourcev2.Dimension{typ.IdentityDimensions, typ.QueryDimensions} {
		for _, dimension := range list {
			kinds[dimension.Name] = resourcev2.FactKindString
			if value, ok := given.Address.Scope[dimension.Name]; ok {
				out[dimension.Name] = resourcev2.StringFact(value)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(given.Facts)) {
		kind, ok := kinds[name]
		switch {
		case !ok:
			return nil, fmt.Errorf("facts.%s: the type declares no such fact", name)
		case given.Facts[name].Kind() != kind:
			return nil, fmt.Errorf("facts.%s: the type declares it a %s", name, kind)
		}
		out[name] = given.Facts[name]
	}
	return out, nil
}

// result is one evaluation of a fixture.
type result struct {
	subject     string
	at          *judged
	check       *eval.Check
	found       eval.Evaluation
	fingerprint string
}

func (r *result) part() string {
	if r.found.Part == nil {
		return ""
	}
	return r.found.Part.Name
}

// evaluate judges one subject with one check.
func (h *harness) evaluate(w *world, c *eval.Check, s *judged) []result {
	id := c.Data().ID
	program, issues := c.Program(s.env)
	// Another fixture may declare the type another way, and is judged by what it declares.
	if said := id + " " + s.given.Type + " " + s.env.Facts.ContentKey(); !h.reported[said] {
		h.reported[said] = true
		for _, issue := range issues {
			h.failf("check %s: for the type %s: %s: %s", id, s.given.Type, issue.Field, issue.Message)
		}
	}
	if program == nil {
		return nil
	}
	params, err := c.BindParams(w.fixture.Params[id])
	if err != nil {
		h.failf("fixture %s: params.%s: %v", w.path, id, err)
		return nil
	}
	evaluator := eval.NewEvaluator(keepAll{})
	evaluator.Reset(w.subject(s))
	var fired []resourcev2.Part
	for _, name := range s.given.Fired[id] {
		kind := ""
		if each := c.Data().Each; each != nil {
			kind = each.PartKind()
		}
		fired = append(fired, resourcev2.Part{Kind: kind, Name: name})
	}
	evaluations, _, err := evaluator.Evaluate(context.Background(), program,
		eval.Request{Params: params, Now: *w.fixture.Now, Fired: fired}, nil)
	if err != nil {
		h.failf("fixture %s, subject %s, check %s: %v", w.path, s.given.ID, id, err)
		return nil
	}
	out := make([]result, 0, len(evaluations))
	for _, evaluation := range evaluations {
		out = append(out, result{
			subject: s.given.ID, at: s, check: c, found: evaluation,
			fingerprint: check.Fingerprint(c.Owner(), id, c.Major(), s.key, evaluation.Part),
		})
	}
	return out
}

// subject gives the evaluator a subject of the fixture. One that gives no binding at all has no reader, as a
// host that serves none.
func (w *world) subject(s *judged) eval.Subject {
	out := eval.Subject{
		Source: s.given.ID, Sensitive: s.given.Sensitive, Facts: s.facts, Body: nil, Bindings: nil,
	}
	if len(s.given.Body) > 0 {
		body := s.given.Body
		out.Body = func(context.Context) (resourcev2.Value, error) { return resourcev2.JSONToValue(body) }
	}
	if len(s.given.Bindings) > 0 {
		out.Bindings = bindings(s.given.Bindings)
	}
	return out
}

// bindings reads the bindings that a subject gives. One that it leaves out cannot be read.
type bindings map[string]binding

// Binding implements eval.BindingReader.
func (b bindings) Binding(_ context.Context, _ *eval.Subject, r eval.BindingRequest) (eval.BindingValue, error) {
	given, ok := b[r.Name]
	if !ok {
		given.Status = check.ReasonUnavailable
	}
	out := eval.BindingValue{
		Reason: given.Status, Related: nil, Changes: given.Changes, Count: given.Count, Versions: given.Versions,
		Metric: given.Metric, Events: given.Events, Findings: given.Findings, Detector: nil,
	}
	if given.Related != nil {
		out.Related = make([]check.RelatedNode, len(given.Related))
		for i := range given.Related {
			out.Related[i] = given.Related[i].RelatedNode
		}
	}
	if len(given.Detector) > 0 {
		value, err := resourcev2.JSONToValue(given.Detector)
		if err != nil {
			return out, err
		}
		out.Detector = &value
	}
	return out, nil
}

// keepAll is the Redactor of the harness: a fixture holds no secret. A sensitive subject keeps nothing, as in
// the host.
type keepAll struct{}

// Redact implements eval.Redactor.
func (keepAll) Redact(
	_ context.Context, subject *eval.Subject, _ string, value json.RawMessage,
) (json.RawMessage, error) {
	if subject.Sensitive {
		return nil, eval.ErrWithheld
	}
	return value, nil
}
