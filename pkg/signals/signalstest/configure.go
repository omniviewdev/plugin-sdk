package signalstest

import (
	"context"
	"slices"
	"testing/synctest"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// configureRequest is a request of the kit for the settings of the fixtures' connection.
func (f *Fixtures) configureRequest(set func(*signals.ConfigureRequest)) signals.ConfigureRequest {
	r := signals.ConfigureRequest{Connection: f.Connection, Deadline: queryDeadline}
	set(&r)
	return r
}

// configure makes one call of the settings, and holds the answer to the request. A call in the process has the
// deadline of the request, as the glue gives it. It reports a failure and returns false.
func configure(
	ctx context.Context, r *reporter, p signals.Configurer, what string, request signals.ConfigureRequest,
) (signals.ConfigureResponse, bool) {
	ctx, cancel := context.WithTimeout(ctx, request.Deadline)
	defer cancel()
	response, err := p.Configure(ctx, request)
	if err != nil {
		r.add(RuleConfigure, "%s failed, and the host would read it as %s", what, kindOf(err))
		return response, false
	}
	if err = response.Validate(request); err != nil {
		r.refused("the answer of "+what, err, RuleConfigure)
		return response, false
	}
	return response, true
}

// settings checks the settings of a provider: it reads the form, saves the datasource of the fixtures, reads it back,
// tests it and removes it. It leaves the provider without the datasource.
func (q *queries) settings(ctx context.Context, p signals.Configurer) {
	form, ok := configure(ctx, q.reporter, p, "the read of the form",
		q.fx.configureRequest(func(r *signals.ConfigureRequest) { r.Settings = &signals.ReadSettings{} }))
	if !ok {
		return
	}
	want := q.fx.Configure.Datasource
	if err := form.Settings.Check(want); err != nil {
		q.refused("the datasource of the fixtures", err, RuleFixtures)
		return
	}
	held := func(what string, request signals.ConfigureRequest) (signals.ConfigureResponse, bool) {
		response, answered := configure(ctx, q.reporter, p, what, request)
		if answered {
			if err := form.Settings.CheckResponse(response); err != nil {
				q.refused("the answer of "+what, err, RuleConfigure)
				return response, false
			}
		}
		return response, answered
	}
	saved, ok := held("a save", q.fx.configureRequest(func(r *signals.ConfigureRequest) { r.Save = &want }))
	if !ok {
		return
	}
	id := saved.Saved.ID
	list := q.fx.configureRequest(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} })
	if listed, answered := held("the list after a save", list); answered && !holds(listed.List, id, want) {
		q.add(RuleConfigure, "a datasource that was saved is not listed with its name and its values")
	}
	held("a test of the saved datasource", q.fx.configureRequest(func(r *signals.ConfigureRequest) {
		r.Test = &signals.Datasource{ID: id}
	}))
	if _, ok = held("a delete", q.fx.configureRequest(func(r *signals.ConfigureRequest) {
		r.Delete = &signals.DeleteDatasource{ID: id}
	})); !ok {
		return
	}
	if listed, answered := held("the list after a delete", list); answered && slices.ContainsFunc(listed.List.Datasources,
		func(d signals.Datasource) bool { return d.ID == id }) {
		q.add(RuleConfigure, "a datasource that was deleted is still listed")
	}
}

// holds reports whether the list holds the datasource of the id with the name and every value of want.
func holds(list *signals.DatasourceList, id string, want signals.Datasource) bool {
	i := slices.IndexFunc(list.Datasources, func(d signals.Datasource) bool { return d.ID == id })
	if i < 0 || list.Datasources[i].Name != want.Name {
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
	ds := b.fx.Configure.Datasource
	save := func(d signals.Datasource) (string, bool) {
		response, ok := configure(context.Background(), b.r, b.client, "a save",
			b.fx.configureRequest(func(r *signals.ConfigureRequest) { r.Save = &d }))
		if !ok {
			return "", false
		}
		return response.Saved.ID, true
	}
	id, ok := save(ds)
	if !ok || !b.open() {
		return
	}
	lines := kitLines(reconfigureFeeds*liveLines, 0)
	b.feed(lines[:liveLines])
	if b.endedEarly() {
		return
	}
	ds.ID, ds.Name = id, ds.Name+" again"
	if _, ok = save(ds); !ok {
		return
	}
	b.feed(lines[liveLines : 2*liveLines])
	if _, ok = configure(context.Background(), b.r, b.client, "a delete",
		b.fx.configureRequest(func(r *signals.ConfigureRequest) {
			r.Delete = &signals.DeleteDatasource{ID: id}
		})); !ok {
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
