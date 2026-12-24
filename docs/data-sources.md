# Offer data sources

A plugin that evaluates the queries of other plugins lets a person add data sources. It implements
`signals.Configurer` (`pkg/signals`), and Omniview draws the page from what it answers. The secret of a source is bound
to a credential slot and is in no message.

## Two products

A `Form` lists every field once. A `SourceType` is a product, and names the fields that are its own.

```go
form := signals.Form{
	Fields: []signals.SettingField{
		{Name: "url", Display: "Address", Type: signals.SettingURL, Required: true},
		// Not Required: a host built before types shows it for a Prometheus too.
		{Name: "username", Display: "Instance username", Type: signals.SettingText},
	},
	CredentialSlots: []signals.CredentialSlot{{Name: "token"}},
	Types: []signals.SourceType{
		{
			ID: "prometheus", Name: "Prometheus", Description: "A metrics server you run.", Icon: "SiPrometheus",
			Kinds: []signals.Kind{signals.KindSeries, signals.KindNumeric}, Fields: []string{"url"},
			TriesSignIn: true,
		},
		{
			ID: "grafana_cloud", Name: "Grafana Cloud", Description: "The hosted metrics of a Grafana Cloud account.",
			Icon: "SiGrafana", Kinds: []signals.Kind{signals.KindSeries, signals.KindNumeric},
			Fields: []string{"url", "username"}, TriesSignIn: true,
		},
	},
}
```

`pkg/signals/example_source_types_test.go` is the same plugin with a test result, and it runs with `go test`.

- A datasource says its type in `Datasource.Type`. It is held to the fields of that type, and only those of the type
  are required.
- A datasource with no type was saved by a host built before types, or before your plugin had them. Work its type out
  from its values.
- `Icon` is the name of a glyph or a brand mark of the host. It is never a URL.

## What a test found

`TestResult.Checks` are the steps `answered`, `signedIn` and `hasData`, in that order, each with `passed`, `failed` or
`skipped` and how long it took. After a failed step, no step passes.

`TestResult.Sample` is one number that the source says now, with at most 60 points. Give it for a test that passed. Its
name is your own words: never put a text of the server in it.

## A sign-in before saving

Set `TriesSignIn` on a type when a test of values that are not saved may use a sign-in. Your `Test` then receives the
values with the id that the host made, the type and the credential slot. Read the lease of that id and slot, send it to
the URL of those values only, follow no redirect with it, and keep nothing. A test with no slot sends no credential, and
its `signedIn` step is never `failed`.

## Sources found in a connection

A plugin of a connection may implement `signals.SourceFinder`: what looks like a data source, from what the plugin
already reads. Give names only, and contact nothing. `Type` is the id of the product that it looks like. Leave
`Address` empty when you know none that the host could reach.

```go
signals.FoundSource{Type: "grafana", Name: "grafana", Where: "Service monitoring/grafana"}
```

## Older hosts and older plugins

Every member here is additive. A host built before them skips them: it shows one form with every field, and "the test
passed". It sends no type, so keep `Required` to the fields that such a host must fill. A plugin built before them
answers no types, no checks and no sample, and `Unimplemented` for found sources. You need no `min_ide_version` for any
of it.
