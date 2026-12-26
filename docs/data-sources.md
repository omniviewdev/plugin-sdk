# Offer data sources

A plugin that evaluates the queries of other plugins lets a person add data sources. It implements
`signals.Configurer` (`pkg/signals`), and Omniview draws the page from what it answers. The secret of a source is bound
to a credential slot and is in no message.

## Products

A `Form` lists every field once. A `SourceType` is a product: it names its fields, says which of them it requires, and
may give each its own help and an example.

```go
form := signals.Form{
	Fields: []signals.SettingField{
		{Name: "url", Display: "Address", Type: signals.SettingURL, Required: true},
		// Not Required here: a host built before types shows it for a Prometheus too.
		{Name: "username", Display: "Instance username", Type: signals.SettingText},
	},
	CredentialSlots: []signals.CredentialSlot{{Name: "token"}},
	Types: []signals.SourceType{
		{
			ID: "prometheus", Name: "Prometheus", Description: "A metrics server you run.", Icon: "SiPrometheus",
			Kinds:  []signals.Kind{signals.KindSeries, signals.KindNumeric},
			Fields: []signals.SourceField{{Name: "url", Required: true, Example: "https://prometheus.example.com"}},
		},
		{
			ID: "grafana_cloud", Name: "Grafana Cloud", Description: "The hosted metrics of a Grafana Cloud account.",
			Icon: "SiGrafana", Kinds: []signals.Kind{signals.KindSeries, signals.KindNumeric}, SignInRequired: true,
			Fields: []signals.SourceField{
				{Name: "url", Required: true, Example: "https://prometheus-prod-01.grafana.net"},
				{Name: "username", Required: true, Help: "The number of your Prometheus instance."},
			},
		},
	},
}
```

`pkg/signals/example_source_types_test.go` is the same plugin with a test result, and it runs with `go test`.

- A plugin with one product makes one entry in `Types`. Without it, the host does not show what the product gives.
- `CredentialSlots` names the slots that a product uses, and none means every one. A source saved with another
  product's slot is refused. `SignInRequired` refuses a save with no slot.
- `Required` of a `SourceField` holds for a host that knows types. `Required` of the form's field holds for an older
  host, which shows every field: set it only for what every product needs.
- A datasource says its type in `Datasource.Type`. It is held to the fields of that type.
- A save with no type comes from a host built before types. Keep the type that you hold for that id. For an id that
  you do not hold, work the type out from the values. The SDK holds such a save to the form only, not to the type: to
  hold it to the type that you keep, set the type and call `Form.CheckSave`.
- List a source with the values of its type only. With one value too many, the host refuses to test it.
- `Icon` is the name of a glyph or a brand mark of the host. A URL or a path is left out.

## What a test found

`TestResult.Checks` are the steps `answered`, `signedIn` and `hasData`, in that order, each with `passed`, `failed` or
`skipped` and how long it took. After a failed step, no step passes. A test that sent no sign-in has `signedIn` as
`skipped`.

A step may also say why, as a `Reason`. The host writes the sentence for it, so it is the same for every data source.

| `Reason` | When |
| --- | --- |
| `ReasonCertificateUntrusted` | The certificate of the server is refused: an unknown issuer, or another cause than the two below. |
| `ReasonCertificateWrongName` | The certificate is for another name than the address. |
| `ReasonCertificateExpired` | The certificate has expired or is not yet valid. |
| `ReasonTooSlow` | The server did not answer in time. |
| `ReasonSignInWanted` | The server wants a sign-in and the test sent none. The SDK says it of the `signedIn` step of such a test when an issue is `unauthorized`: give both. |
| `ReasonServerError` | The server answered with an error. |
| `ReasonUnexpectedAnswer` | Something else answered, such as a proxy or its sign-in page. |
| `ReasonNotOffered` | The source does not offer what is asked of it, as an older version or one without an extension does not. |
| `ReasonNoPermission` | Something may not be read for lack of a permission. |
| `ReasonAddressNotFound` | The name in the address cannot be resolved. |
| `ReasonConnectionRefused` | The machine is there and nothing listens. |
| `ReasonLimitReached` | A quota, or a limit of the rate of requests, is reached. |

Say a reason only where the steps and the issue do not already say what happened. A host that does not know a reason
shows the step with none.

`TestResult.Sample` is one number that the source says now, with at most 60 points. Give it for a test that passed. Its
name is your own words: never put a text of the server in it.

`TestResult.Choices` are what the source offers for one field, such as the data sources inside a Grafana: a value that
the field takes, and a name that a person reads. The names are data of the source. Never put an error or a message of
the server in them. At most 200 are sent, and `More` says that there are more. None are offered for a `SettingURL`
field, or for a field that the tested type does not have.

A test before saving needs only the URL of its type: answer a missing field with `Choices`, or with `IssueRequired`. A
plugin process gets a sign-in only when it tests a saved source, so it leaves a field with choices not required:
a person could not save a source that needs a sign-in without it.

## A sign-in before saving

**Only a built-in of the host sets `TriesSignIn`.** No SDK call gives a plugin process the lease of one datasource:
`credential.SourceFor` takes only a slot, and reads what is bound to the connection. Do not send that to an address that
is not saved. Leave `TriesSignIn` false, and the host tests the sign-in after the save.

A type that sets it has exactly one field of `SettingURL`. Its `Test` receives the values with a new id that no saved
datasource has, the type and the credential slot. The built-in reads the lease of that id and slot from the host's port,
sends it to the URL of those values only, follows no redirect with it, and keeps nothing.

A host runs `Form.CheckTest`, `Form.CheckSignInTest` or `Form.CheckSave`, and `signalsplugin.CheckPins`, itself: the
SDK's checks run in the plugin's process.

## Sources found in a connection

A plugin of a connection may implement `signals.SourceFinder`: what looks like a data source, from what the plugin
already reads. Give names only, and contact nothing. `Type` is the id of the product that it looks like. Leave
`Address` empty when you know none that the host could reach. A source that breaks a rule is left out, at most 256 are
sent, and `More` says that more were left out. A host shows 64, after it has taken out what a person hid: send them in
the order that you want them shown, and cut nothing yourself.

Say what you know, and leave out the rest:

- `ID`: what you know the object by, such as its uid or its ARN. A host that has one hides that object alone, and not
  what is made again under its name. At most 256 bytes: hash a longer one.
- `Reach`: `ReachOutside`, `ReachInside` for one that only the inside of the connection reaches, or nothing.
- `ObjectKind`, and `FoundSources.ReadKinds`: the kind of object that it was found as, and the kinds that you read for
  this answer. Where you read only some, a host goes on saying what it was told of the others, also when you name none.
  Name every kind that you read whole, at most 16, and none of which you read a part (only some namespaces, say): a
  source of a kind that is not named loses its `ObjectKind`, and a kind that is no word refuses the answer.

Where you could read nothing, answer an error such as `signals.Unavailable`, never an empty answer: an empty answer says
that there is none. An `ID`, `Reach` or `ObjectKind` that breaks its rule is dropped from its source, and the source is
still said.

```go
signals.FoundSources{
	Sources: []signals.FoundSource{{
		Type: "grafana", Name: "grafana", Where: "Service monitoring/grafana",
		ID: string(service.GetUID()), Reach: signals.ReachInside, ObjectKind: "Service",
	}},
	ReadKinds: []string{"Service"}, // the ingresses are not read
}
```

## Older hosts and older plugins

Every member here is additive. A host built before them skips them: it shows one form with every field, and "the test
passed". It sends no type. Of a later plugin that sends more types, offered values or found sources than the counts
above, a host reads the first of them, and it leaves out a sample with more points. Leaving out is only for reading:
what your plugin sends is held to the counts, and a test that sends 61 points is refused. A plugin built before them answers no types, no checks and no sample, and `Unimplemented` for
found sources. The id, the reach and the kinds of a found source are skipped by a host built before them, which shows the
first 64 of what you send; a plugin built before them says none, which a host reads as not said, never as no. You need
no `min_ide_version` for any of it.
