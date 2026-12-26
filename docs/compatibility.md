# Hosts and plugins of different releases

A host and a plugin are built on their own releases of the SDK, and an app that was installed once stays in use for years. Three rules keep them able to talk.

**A new field is announced.** The readers of the resource and port forward services refuse a whole answer that holds a field that they do not know, and most values of an enum too, such as the state of a session. So a plugin sends a new one only on a call that announces its `resourcev2.Feature`:

1. Add the feature to `knownFeatures`, `negotiatedFeatures` and `extensionFeatures`. A feature that asks the host to do something goes to `dutyFeatures` instead, and the host announces it.
2. Leave the field out where `plugin.Announced(ctx, feature)` is false.
3. A reader takes the absence of a field as "not said", never as "no".

An enum whose reader takes an unknown value as unspecified, as the code of a `Reason`, needs no feature for a new value.

**A request is gated the other way.** A plugin refuses an unknown field in a request too. A host sends a new one only to a plugin that states a feature for it.

There is one list of features, sent with each call. The kinds of link keys have a list of their own, because they are values and not fields. The activity service is told the same feature names when it is bound.

**The released code is asked.** `internal/compat` builds a small host and plugin on each release in `internal/compat/released` and lets it talk to this SDK, both ways. It lists by reflection what is new since that release, and fails for a new field that its plugin does not send, so a field cannot be forgotten. Add the field to `serveThisSDK` or `provider` in `compat_test.go`. It covers the protobuf requests and answers of the catalog, the features and the list of port forward sessions; a new field in any other fails until a call for it is added. It does not see members of JSON documents (connections, previews), nor streams.

**A release is added after its tag.** A test fails when the release before the newest has no file:

```bash
cd internal/compat/released
sed 's/plugin-sdk v[0-9.]*$/plugin-sdk v0.74.0/' v0.73.0.mod > v0.74.0.mod
go mod tidy -modfile=v0.74.0.mod
```

Its `replace` lines are those of the `go.mod` of that release.

Keep the file of a release for as long as an app built on it is in use.
