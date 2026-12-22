package signalstest

import (
	"context"
	"slices"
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
// with no credential, saves it, reads it back, tests it, discovers and previews with it and removes it. It leaves the
// provider without the datasource.
func (q *queries) settings(ctx context.Context, p signals.Configurer) {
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
}

// unsaved tests the values of a datasource that is not saved, and holds the source to having seen no credential.
func (q *queries) unsaved(ctx context.Context, p signals.Configurer, want signals.Datasource) {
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
