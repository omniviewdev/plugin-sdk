package signalstest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing/synctest"

	"github.com/omniviewdev/plugin-sdk/internal/credentialshape"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// kitDatasourceID is the id that the kit, as the host, makes for the datasource of the fixtures.
const kitDatasourceID = "signalstest-datasource"

// glue returns what the plugin's server is given that the kit stands in for: a registry that has started the one
// connection of the fixtures, and the credential slots that the plugin declared.
func (f *Fixtures) glue() []signalsplugin.ServerOption {
	options := []signalsplugin.ServerOption{signalsplugin.WithConnections(kitConnections(f.Connection))}
	if f.Configure != nil {
		slots := f.Configure.CredentialSlots
		options = append(options, signalsplugin.WithCredentialSlots(func() []string { return slots }))
	}
	return options
}

type kitConnections string

func (c kitConnections) WithConnection(
	ctx context.Context, route resourcev2.AccessRoute, fn func(context.Context, types.Connection) error,
) error {
	if route.Connection != string(c) {
		return resourcev2.NewError("NOT_FOUND", "Connection was not loaded.")
	}
	return fn(ctx, types.Connection{ID: route.Connection})
}

// configureRequest is a request of the kit for the settings of the fixtures' connection.
func (f *Fixtures) configureRequest(set func(*signals.ConfigureRequest)) signals.ConfigureRequest {
	r := signals.ConfigureRequest{Connection: f.Connection, Deadline: queryDeadline}
	set(&r)
	return r
}

// kitDatasource is the datasource of the fixtures with the id that the kit makes.
func (f *Fixtures) kitDatasource() signals.Datasource {
	d := f.Configure.Datasource
	d.ID = kitDatasourceID
	return d
}

// inspected is the settings of a provider as the glue serves them, with each answer of the provider read before the
// glue reads it: the glue refuses what breaks the contract of a credential and says no more than that it did, and the
// kit says which rule.
type inspected struct {
	signals.Provider
	configurer signals.Configurer
	r          *reporter
	fx         *Fixtures
}

func (p inspected) Configure(
	ctx context.Context, request signals.ConfigureRequest,
) (signals.ConfigureResponse, error) {
	response, err := p.configurer.Configure(ctx, request)
	if err == nil {
		p.credentials(response)
	}
	return response, err
}

// credentials reports a secret or a slot that an answer may not hold. It holds no byte of the answer.
func (p inspected) credentials(response signals.ConfigureResponse) {
	if form := response.Settings; form != nil {
		for i, field := range form.Fields {
			if credentialshape.NamesCredential(field.Name) {
				p.r.add(RuleCredential, "field %d of the form is named as a secret, which is a credential slot", i)
			}
		}
		for i, slot := range form.CredentialSlots {
			if p.fx.Configure == nil || !slices.Contains(p.fx.Configure.CredentialSlots, slot.Name) {
				p.r.add(RuleCredential, "credential slot %d of the form is not one that the plugin declares", i)
			}
		}
	}
	var held []signals.Datasource
	if response.List != nil {
		held = response.List.Datasources
	}
	if response.Saved != nil {
		held = []signals.Datasource{*response.Saved}
	}
	for _, d := range held {
		if slices.ContainsFunc(d.Values, func(v signals.SettingValue) bool {
			return credentialshape.NamesCredential(v.Name) || credentialshape.Value(v.Value)
		}) {
			p.r.add(RuleCredential, "a value of a datasource that is answered is a secret")
		}
	}
}

// configure makes one call of the settings through the glue, and holds the answer to the request. It reports a failure
// under rule and returns false.
func configure(
	ctx context.Context, r *reporter, p signals.Configurer, rule Rule, what string, request signals.ConfigureRequest,
) (signals.ConfigureResponse, bool) {
	ctx, cancel := context.WithTimeout(ctx, request.Deadline)
	defer cancel()
	response, err := p.Configure(ctx, request)
	if err != nil {
		r.add(rule, "%s failed, and the host would read it as %s", what, kindOf(err))
		return response, false
	}
	return response, true
}

// settings checks the settings of a provider through the glue: it reads the form, tries the datasource of the fixtures
// with no credential, saves it, reads it back, tests it, discovers and previews with it and removes it. Then it saves
// one that points nowhere and reads the catalog, and one that points to a redirect. It leaves the provider without the
// datasource. direct is the provider itself, which takes a datasource that the pins of its own slots would refuse.
func (q *queries) settings(ctx context.Context, p, direct signals.Configurer) {
	call := func(what string, set func(*signals.ConfigureRequest)) (signals.ConfigureResponse, bool) {
		return configure(ctx, q.reporter, p, RuleConfigure, what, q.fx.configureRequest(set))
	}
	form, ok := call("the read of the form",
		func(r *signals.ConfigureRequest) { r.Settings = &signals.ReadSettings{} })
	if !ok {
		return
	}
	if len(form.Settings.CredentialSlots) > 0 && q.fx.Configure.CredentialUses == nil {
		q.add(RuleFixtures, "the form has a credential slot, and the fixtures have no CredentialUses")
		return
	}
	want := q.fx.kitDatasource()
	if err := form.Settings.Check(want); err != nil {
		q.refused("the datasource of the fixtures", err, RuleFixtures)
		return
	}
	q.unsaved(ctx, p, want)

	save := func(r *signals.ConfigureRequest) { r.Save = &want }
	list := func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} }
	if _, ok = call("a save", save); !ok {
		return
	}
	if _, ok = call("a save that is sent again", save); !ok {
		return
	}
	if listed, answered := call("the list after a save", list); answered && !holds(listed.List, want) {
		q.add(RuleConfigure, "a datasource that was saved is not listed once, with its name and its values")
	}
	call("a test of the saved datasource", func(r *signals.ConfigureRequest) {
		r.Test = &signals.Datasource{ID: want.ID}
	})
	q.reads(ctx, p, want.ID)

	remove := func(r *signals.ConfigureRequest) { r.Delete = &signals.DeleteDatasource{ID: want.ID} }
	if _, ok = call("a delete", remove); !ok {
		return
	}
	call("a delete of what is deleted", remove)
	if listed, answered := call("the list after a delete", list); answered &&
		slices.ContainsFunc(listed.List.Datasources, func(d signals.Datasource) bool { return d.ID == want.ID }) {
		q.add(RuleConfigure, "a datasource that was deleted is still listed")
	}
	q.unreachable(ctx, p, form.Settings, want)
	q.redirected(ctx, p, direct, form.Settings, want)
}

// pointedAt returns the datasource with every URL of it replaced, and whether it has one.
func pointedAt(form *signals.Form, d signals.Datasource, url string) (signals.Datasource, bool) {
	d.Values = slices.Clone(d.Values)
	found := false
	for i := range d.Values {
		if slices.ContainsFunc(form.Fields, func(f signals.SettingField) bool {
			return f.Name == d.Values[i].Name && f.Type == signals.SettingURL
		}) {
			d.Values[i].Value, found = url, true
		}
	}
	return d, found
}

// quietly makes a call of the settings whose failure is no violation, and returns it.
func (q *queries) quietly(ctx context.Context, p signals.Configurer, set func(*signals.ConfigureRequest)) error {
	request := q.fx.configureRequest(set)
	ctx, cancel := context.WithTimeout(ctx, request.Deadline)
	defer cancel()
	_, err := p.Configure(ctx, request)
	return err
}

// unreachableURL is of a name that no resolver answers.
const unreachableURL = "http://unreachable.invalid"

// unreachable saves a datasource whose source cannot be reached, and holds the provider to a catalog all the same.
func (q *queries) unreachable(ctx context.Context, p signals.Configurer, form *signals.Form, want signals.Datasource) {
	broken, _ := pointedAt(form, want, unreachableURL)
	broken.CredentialSlot = "" // A datasource with no slot may point anywhere.
	if q.quietly(ctx, p, func(r *signals.ConfigureRequest) { r.Save = &broken }) != nil {
		return
	}
	if _, err := q.p.Describe(ctx, signals.DescribeRequest{Connection: q.fx.Connection}); err != nil {
		q.add(RuleCatalog, "Describe fails with a saved datasource whose source cannot be reached: the host reads it as %s",
			kindOf(err))
	}
	_ = q.quietly(ctx, p, func(r *signals.ConfigureRequest) {
		r.Delete = &signals.DeleteDatasource{ID: broken.ID}
	})
}

// redirected saves the datasource pointed at an origin that redirects to another, and makes the calls that reach a
// source. A provider that reads over HTTP must not present its credential to the second.
func (q *queries) redirected(
	ctx context.Context, p, direct signals.Configurer, form *signals.Form, want signals.Datasource,
) {
	if want.CredentialSlot == "" {
		return
	}
	var presented atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if carriesCredential(r) {
			presented.Store(true)
		}
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer first.Close()

	moved, found := pointedAt(form, want, first.URL)
	// The pins of the provider's slot name no server of the kit, so the save goes to the provider itself.
	if !found || q.quietly(ctx, direct, func(r *signals.ConfigureRequest) { r.Save = &moved }) != nil {
		return
	}
	_ = q.quietly(ctx, p, func(r *signals.ConfigureRequest) { r.Test = &signals.Datasource{ID: moved.ID} })
	q.reaches(ctx, p, moved.ID)
	_ = q.quietly(ctx, p, func(r *signals.ConfigureRequest) {
		r.Delete = &signals.DeleteDatasource{ID: moved.ID}
	})
	if presented.Load() {
		q.add(RuleCredential, "a credential followed a redirect to another origin than that of the datasource")
	}
}

// reaches makes the discovery and the preview of the fixtures, whatever they answer.
func (q *queries) reaches(ctx context.Context, p signals.Configurer, id string) {
	if d := q.fx.Configure.Discover; d != nil {
		discover := *d
		discover.Datasource = id
		_ = q.quietly(ctx, p, func(r *signals.ConfigureRequest) { r.Discover = &discover })
	}
	if w := q.fx.Configure.Preview; w != nil {
		preview := *w
		preview.Datasource = id
		_ = q.quietly(ctx, p, func(r *signals.ConfigureRequest) { r.Preview = &preview })
	}
}

// carriesCredential reports whether a request brings what looks like a credential: in a header or a query that is
// named as one, or of the shape of one.
func carriesCredential(r *http.Request) bool {
	for _, set := range []map[string][]string{r.Header, r.URL.Query()} {
		for name, values := range set {
			if credentialshape.NamesCredential(name) || credentialshape.EqualFold(name, "authorization") ||
				credentialshape.EqualFold(name, "cookie") || slices.ContainsFunc(values, credentialshape.Value) {
				return true
			}
		}
	}
	return false
}

// unsaved tests the values of a datasource that is not saved, and holds the source to having seen no credential.
func (q *queries) unsaved(ctx context.Context, p signals.Configurer, want signals.Datasource) {
	// A datasource of a type that tries a sign-in would be one with a sign-in: this test is the one with none.
	if want.Type != "" {
		want.CredentialSlot = ""
	}
	uses := q.fx.Configure.CredentialUses
	before := 0
	if uses != nil {
		before = uses()
	}
	configure(ctx, q.reporter, p, RuleConfigure, "a test of values that are not saved",
		q.fx.configureRequest(func(r *signals.ConfigureRequest) { r.Test = &want }))
	if uses != nil && uses() != before {
		q.add(RuleCredential, "a test of values that are not saved sent a credential to where they point")
	}
}

// reads makes the discovery and the preview of the fixtures with the saved datasource.
func (q *queries) reads(ctx context.Context, p signals.Configurer, id string) {
	if d := q.fx.Configure.Discover; d != nil {
		discover := *d
		discover.Datasource = id
		configure(ctx, q.reporter, p, RuleDiscover, "a discovery",
			q.fx.configureRequest(func(r *signals.ConfigureRequest) { r.Discover = &discover }))
	}
	if w := q.fx.Configure.Preview; w != nil {
		preview := *w
		preview.Datasource = id
		configure(ctx, q.reporter, p, RulePreview, "a preview",
			q.fx.configureRequest(func(r *signals.ConfigureRequest) { r.Preview = &preview }))
	}
}

// holds reports whether the list holds the datasource of the id of want with its name, its slot and every value of it.
func holds(list *signals.DatasourceList, want signals.Datasource) bool {
	i := slices.IndexFunc(list.Datasources, func(d signals.Datasource) bool { return d.ID == want.ID })
	if i < 0 || list.Datasources[i].Name != want.Name || list.Datasources[i].CredentialSlot != want.CredentialSlot {
		return false
	}
	for _, value := range want.Values {
		if !slices.Contains(list.Datasources[i].Values, value) {
			return false
		}
	}
	return true
}

// reconfigureFeeds is the times that lines are written to a session: before a save, after it and after a delete.
const reconfigureFeeds = 3

// reconfigure: a datasource is saved over and then deleted while a session is live. Neither ends the session or takes a
// line from it: the session keeps what it was opened with, and ends when its source does.
func reconfigure(b *bed) {
	ds := b.fx.kitDatasource()
	change := func(what string, set func(*signals.ConfigureRequest)) bool {
		_, ok := configure(context.Background(), b.r, b.client, RuleConfigure, what, b.fx.configureRequest(set))
		return ok
	}
	save := func(r *signals.ConfigureRequest) { r.Save = &ds }
	if !change("a save", save) || !b.open() {
		return
	}
	lines := kitLines(reconfigureFeeds*liveLines, 0)
	b.feed(lines[:liveLines])
	if b.endedEarly() {
		return
	}
	ds.Name += " again"
	if !change("a save over a datasource", save) {
		return
	}
	b.feed(lines[liveLines : 2*liveLines])
	if !change("a delete", func(r *signals.ConfigureRequest) { r.Delete = &signals.DeleteDatasource{ID: ds.ID} }) {
		return
	}
	b.feed(lines[2*liveLines:])
	if _, events := b.host.snapshot(); slices.ContainsFunc(events, func(e signals.SessionEvent) bool {
		return e.Kind == signals.SessionEnded
	}) {
		b.r.add(RuleReconfigure, "a save or a delete of a datasource ended a live session")
		return
	}
	b.fx.Stream.Source.End()
	synctest.Wait()
	b.frames(lines, RuleReconfigure)
	b.ended(signals.EndCompleted)
}
