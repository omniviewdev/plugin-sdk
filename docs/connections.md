# Manage native connections

**API status:** implementation candidate, not an approved public contract. This page describes current source behavior.

[Documentation home](README.md) · [Quickstart](quickstart.md) · [Resource tasks](resources.md) · [API reference](resource-v2-api.md) · [Migration](sdk-v1-v2-overview.md)

Use this guide when your plugin needs configured profiles and native clients. For immutable embedded data, keep a lifecycle-free controller, as in [`examples/resource-plugin`](../examples/resource-plugin).

## Outcomes

1. Choose who owns native client lifetime.
2. Load configured profiles without starting clients.
3. Start one explicit connection and lease its client.
4. Retire clients without leaking work or publishing stale results.

Prerequisites: a route-qualified catalog and an operation implementation. See [resource tasks](resources.md).

## Choose client ownership

| Your source | Setup | Callback client |
| --- | --- | --- |
| Embedded data or client-free operations | `Config[struct{}]` with nil `Lifecycle` | Nil; valid for finite dispatch |
| Configured native SDK clients | `Config[T]` with `Lifecycle[T]` | Borrowed `*T` from an explicitly started generation |
| Custom lifetime/admission implementation | Implement `Provider` and optional interfaces directly | Your ownership; controller fences are not supplied |

No lifecycle does not mean no route. Catalogs and finite requests still carry an explicit route, such as the logical `local` route of [`examples/resource-plugin`](../examples/resource-plugin).

Do not add a second registry for utilities. Bind exec, logs, metrics, and forwarding to the shared configured-client registry through `ConnectionContextConsumer`. See [SDK capabilities](capabilities.md).

## Share connection access

An owner may declare `exports.connections` with `operations` and `resource_types`. A consumer may declare `requires.connections` entries, one for each owner. Use `catalog`, `get`, `enumerate`, or `update` for operations. A resource type is a literal token or a nonempty literal prefix ending in `/*`. Wildcards match a nonempty suffix and are case-sensitive.

A requirement asks for pairs of an operation and a resource type. When every type needs the same operations, write them once:

```yaml
requires:
  connections:
    - plugin: kubernetes
      operations: [catalog, get]
      resource_types: ["k8s:/nodes"]
```

When they differ, write `grants`. An operation of one grant never reaches a type of another:

```yaml
requires:
  connections:
    - plugin: kubernetes
      optional: true
      grants:
        - {operations: [catalog, get, update], resource_types: ["k8s:/nodes", "k8s:karpenter.sh/nodeclaims"]}
        - {operations: [catalog, get], resource_types: ["k8s:karpenter.sh/nodepools"]}
```

The first form is one grant. A requirement asks at most 1,000 pairs, and an export holds at most 1,000 types. A requirement holds `grants`, or `operations` and `resource_types`. **Never write both**: this SDK refuses it, and Omniview 0.36.0 (SDK v0.20.0), which does not know `grants`, ignores it and gives all of the two lists on each other. `catalog` is written out: `get` does not bring it. Ask for what the plugin does and no more: a person is shown the pairs.

An export may also hold `*`: every type, for `catalog`, `get` and `enumerate`. `*` never lends `update`; that needs a named type or group beside it. A requirement may not hold `*`. A requirement with `optional: true` is one the plugin runs without.

`*` includes sensitive types, and an owner cannot exclude one. So a host counts it only when it says in code (`config.LendEveryType()`) that it holds back sensitive types, types hidden from agents and write-only values; otherwise `*` lends nothing. A named type such as `k8s:/secrets` is lent whole until the host holds those back.

**What is given** is never more than was asked and never more than is exported. A requirement that is not optional is given whole or refused: the host does not start the plugin, and names what is missing. Of an optional one, a pair that the owner does not export is left out and the others are given; of a group that is exported only in part, the exported part is given. A plugin with an optional requirement handles a type that is not shared. `ov plugin check --owner <folder or plugin.yaml>` warns of what a given owner does not export.

**Minimum host version.** A host built on SDK v0.67.0 or earlier refuses the whole plugin whose `plugin.yaml` holds `*`, an invalid pattern to it. Of `optional`, a host that reads the manifest strictly refuses it as an unknown key, and Omniview 0.36.0 ignores it. `grants` needs a host of SDK v0.80.0 or later. A host of SDK v0.67.0 to v0.79.0 refuses it as an unknown key. Omniview 0.36.0 refuses an entry that holds `grants` alone, as one without operations, and accepts a mixed entry by its two lists, which is why a manifest never writes both. Publish a release that uses `*` with a minimum host version of the first Omniview release that holds sensitive types back and lends by it, and one that uses `grants` with the first release that reads it, and say so to people who install it by hand. A host that does not act on `optional` yet ignores it: the plugin does not start without its owner.

Call `PluginMeta.Validate` on each manifest, then `config.GrantConnections(consumer, owner)`. It gives a required requirement whole or answers a `*NotExportedError` that lists the missing pairs; of an optional one it gives what is exported and names the rest in `ConnectionGrant.Missing`. `ConnectionRequirement.Pairs` and `ConnectionRequirement.Asks` read what is asked, in either form. `ConnectionGrant.Allows` checks an individual operation and literal resource type. Catalog access permits discovery, target resolution, and schema documents for permitted types. It does not authorize reading or writing resource objects.

This is installation-level opt-in, not a sandbox or per-user approval. The host must enforce live policy, per-call capabilities, target identity, connection lifetime, and grants. The callback transports only resource requests and results. It does not share credentials, native clients, or connection profile data.

### Lend some types for less

`operations` and `resource_types` lend each operation on each type. To lend further types for other operations, add `grants`:

```yaml
exports:
  connections:
    operations: [catalog, get, enumerate, update]
    resource_types: [k8s:karpenter.sh/nodepools]
    grants:
      - operations: [catalog, get, enumerate]
        resource_types: [k8s:karpenter.sh/nodeoverlays]
```

An operation of one grant never reaches a type of another, and what two grants hold of one type adds up. A grant never narrows another: where one block lends `update` on `x/*`, a read-only grant for `x/y` takes nothing away. Where an export has `grants`, the first block and every grant hold a read (`catalog`, `get` or `enumerate`): `update` alone is refused. An export holds at most 1,000 types over all its grants.

An older host never lends more than the newer one means. Omniview 0.36.0 ignores `grants` and lends the first block alone, so keep in it what such a host is to lend (it needs a first block: without one it drops the plugin). A host built with plugin SDK v0.57 to v0.81 refuses the manifest for the unknown key. Publish with a `min_ide_version` of the first Omniview that reads `grants`: it keeps the release from older stable versions only, since a preview or nightly build passes it and refuses the package itself.

### Let another plugin's check suggest your actions

A check of a plugin that borrows your type may offer a fix that runs **your** action on the object. Omniview offers it only where both of these hold:

- the type is lent to that plugin for a read **and `update`**;
- the export names the action in `actions`.

```yaml
exports:
  connections:
    operations: [catalog, get, enumerate, update]
    resource_types: [k8s:apps/deployments]
    actions: [restart, scale]
```

The action runs as your plugin's own: your dry run, your expected revision and the person's yes, in a window that names the plugin that suggests it and shows every value it runs with. You are not told of the check, and the borrower is told nothing of the run.

Name only an action whose worst use with another author's parameters you accept. It can do more than change that one object. Omniview never offers one that is destructive, plans over chosen objects (`accepts`), or has no dry run, whatever the list says.

A list holds 1 to 100 action ids of at most 128 bytes, and needs a type lent for `update`. It names actions for every type the export lends for `update`. No list opens no action.

**Versions.** Omniview 0.36.0 ignores the key. A host built with a plugin SDK before this one refuses the manifest for the unknown key, as for `grants`.

## Checks on a shared type

Omniview 0.37 runs a plugin's check on another plugin's connection. The check names the owner under `target.provider`, and the manifest asks to `enumerate` the type. It runs where all of this holds:

- the owner lends the type, which is neither sensitive nor hidden from agents;
- a check of the owner's, or one the person wrote, reads the type already, and reads bodies if yours does: your check opens no source of its own;
- your check reads no signal and no fact of the owner's plugin, only what the host derives from the object. A body is masked as every shared read is, and a check that is lent the type only to read offers no action.

The Checks page of the connection says why a check did not run. When the sharing ends, what was found goes with it.

A plugin of only checks may require connections, to read only (`catalog`, `get`, `enumerate`), and then names `min_ide_version: 0.37.0` or later. It has no process to change anything with, and an older Omniview refuses its manifest. A data-only plugin with `views` or `agent` requires no connection.

## Wire the controller and hooks

`pkg/resource/v2/provider_options.go` — contextual declarations from [source](../pkg/resource/v2/provider_options.go), with comments omitted. These types use that package's `context`, `types`, and resource declarations.

```go
type Config[ClientT any] struct {
	Catalog       func(context.Context, CatalogRequest) (Catalog, error)
	Registrations []Registration[ClientT]
	Lifecycle     *Lifecycle[ClientT]
	ConnectionMetadata func(context.Context, types.Connection, *ClientT) (ConnectionMetadataUpdate, error)
	ResolveRegistration func(context.Context, AccessRoute, string) (Registration[ClientT], error)
	DynamicSources bool
	ErrorClassifier ErrorClassifier
}

type Lifecycle[ClientT any] struct {
	LoadConnections func(context.Context) ([]types.Connection, error)
	CreateClient    func(context.Context, types.Connection) (*ClientT, error)
	DestroyClient   func(context.Context, *ClientT) error
	CheckConnection func(context.Context, types.Connection, *ClientT) (types.ConnectionStatus, error)
	OnStart         func(context.Context, types.Connection, *ClientT) error
	OnStop          func(context.Context, types.Connection, *ClientT) error
}
```

Pass the config to `NewController`. It requires `Catalog`. A nonnil lifecycle also requires `LoadConnections`, `CreateClient`, and `DestroyClient`.

| Hook | Implement this behavior |
| --- | --- |
| `LoadConnections` | Return configured profiles, not active-client discovery |
| `CreateClient` | Construct one native client using the supplied profile and generation context |
| `DestroyClient` | Release one returned client; SDK invokes it exactly once per nonnil returned client |
| `OnStart` | Optional setup that must finish before leases become usable |
| `OnStop` | Optional cleanup after source sessions stop and leases drain |
| `CheckConnection` | Optional native health probe; return status for the requested profile |

Nil client plus nil error is invalid. A nonnil client returned with an error is still destroyed. A failed `OnStart` also triggers cleanup.

Keep hook configuration and nested registration scopes immutable after construction. Synchronize mutable state captured by callbacks.

### Acquisition deadline

`StartConnection` bounds acquisition: `CreateClient` and `OnStart` together must finish within the connection acquisition timeout, measured from the start of `CreateClient`. The default is 60 seconds. The bound exists to stop a start hanging forever, not to hurry it. Interactive credential helpers (exec plugins such as `aws eks get-token` behind SSO, OIDC browser logins, MFA prompts) routinely take tens of seconds, and client-go's exec authenticator ignores its context, so a short default would fail legitimate logins and leave the helper running.

A plugin changes the bound in two ways. There is no per-connection and no per-call override.

- Register `resourcev2.ConnectionAcquisitionTimeoutSetting()`. Users then choose 1 to 300 whole seconds, and the value applies to the next start. Until they choose one, the value is the setting's `Default`.
- If your starts legitimately take longer than 60 seconds for everyone, set `Default` (an `int` from 1 to 300) on the returned `settings.Setting` before registering it. Users can still change it within 1 to 300.

A plugin that does not register the setting always gets the default. The controller never fails a start because of the stored value: one that cannot be read, or is not a whole number, uses the default, and one outside 1 to 300 is clamped into that range. Each case is logged as a warning without the provider's error text.

- Both hooks receive a context that reports the deadline while acquisition runs and is canceled with `context.DeadlineExceeded` when it passes. The deadline ends when acquisition succeeds. The retained client, the generation context and every later lease context have no deadline, and a context retained from `CreateClient` stays live until the generation ends.
- A context derived from the hook context reports its parent's deadline, so it follows that change: a child made with a longer `context.WithTimeout` has no deadline after a successful start, and a child with an earlier timeout of its own keeps it. What does not follow is a deadline copied onto the wire while acquisition ran. A gRPC stream opened in `CreateClient` or `OnStart` with the hook's context carries the remaining acquisition time, and its server cancels the stream at the deadline although the start succeeded. Open long-lived streams and calls after the start succeeds, or from a context the client owns and cancels in `DestroyClient`, never from the hook's context.
- If the deadline passes first, the start fails with `TIMEOUT`, `FAILED` status is recorded, the pending slot is freed, every waiter (`StartConnection`, `StopConnection`, `CheckConnection`, leases) is released, and a later start can succeed. The `TIMEOUT` carries one sentence for the user: the limit, and that the plugin's connection timeout setting can raise it.
- If the generation is canceled first (the creator cancels, or `StopConnection`, reconfiguration or `Close` runs), the start fails with `CANCELLED` and is not recorded as `FAILED`. Hooks that honor the cancellation return within moments, and the client they return is torn down before the call returns, as for any failed start. Hooks that ignore it are abandoned after one second, the same way as at the deadline.
- Hooks run on a goroutine owned by the SDK, so the release does not depend on the hook returning. A hook that honors its context returns promptly. A hook that ignores its context keeps running until it returns; the SDK cannot stop it and does not wait for it. If it later returns a client, the SDK tears that client down once (`OnStop`, then `DestroyClient`) and never makes it usable: it does not call `OnStart` for it, though a hook already inside `OnStart` when the start was abandoned finishes that call.
- A new start may begin while the old call is still running, so such a hook can overlap itself. The late client's `OnStop` and `DestroyClient` may also run concurrently with the next generation's hooks for the same connection ID, even after `Close` has returned. State keyed by connection ID in these hooks must tolerate that.
- A provider that already applies its own timeout in `OnStart` nests inside this deadline; the earlier deadline wins, so the setting is the upper bound.

Compatibility: a `CreateClient` plus `OnStart` that takes longer than the bound now fails with `TIMEOUT` instead of waiting. A start that takes longer than 60 seconds by design (slow interactive or exec-based credential helpers) needs the setting registered with a larger `Default`, up to 300 seconds, or its slow work moved out of acquisition. A helper process that ignores its context keeps running after the timeout, and a retry starts another: the SDK cannot stop it.

## Load, start, and use one profile

The runnable [`ExampleLifecycle`](../pkg/resource/v2/example_test.go) uses an in-memory example client to demonstrate ownership, not a real network connection. Copy its control flow; replace its client hooks with your native implementation.

`pkg/resource/v2/example_test.go` — contextual excerpt inside `ExampleLifecycle`, after controller construction and `defer provider.Close()`. The setup in the linked source defines `provider` and `err`.

```go
ctx := context.Background()
if _, loadErr := provider.LoadConnections(ctx); loadErr != nil {
	panic(loadErr)
}
if _, startErr := provider.StartConnection(ctx, "profile"); startErr != nil {
	panic(startErr)
}
err = provider.WithConnection(
	ctx,
	resourcev2.AccessRoute{Connection: "profile"},
	func(_ context.Context, profile types.Connection) error {
		fmt.Println(profile.ID)
		return nil
	},
)
if err != nil {
	panic(err)
}
if _, err := provider.StopConnection(ctx, "profile"); err != nil {
	panic(err)
}
```

Expected printed checkpoint:

```text
profile
```

The callback receives the actual configured profile snapshot, not selector metadata. Use `Controller.WithClient` when provider-specific work needs the native client itself. Registered finite callbacks already run under client leases.

Neither helper starts a connection, probes health, selects a default, or authorizes resource access. `WithConnection` requires a configured, started generation and is unsupported without lifecycle. `WithClient` supplies nil without lifecycle.

### Inspect readiness separately from health

| Call | Result | Does not… |
| --- | --- | --- |
| `LoadConnections` / `GetConnection` | Configured profile snapshots | Start a client |
| `StartConnection` | Join or create startup for one configured ID | Select the first active profile |
| `GetConnectionStatus` | Registered lifecycle readiness immediately | Wait, start, lease, or probe the network |
| `CheckConnection` | Optional native health check; local lifecycle status when hook is nil | Make `CONNECTED` a network-health guarantee |
| `StopConnection` | Retire one generation | Remove its configured profile |
| `Close` | Cancel and retire provider-owned lifetime state | Substitute for per-request cancellation |

Unknown profile IDs return `NOT_FOUND`. Lifecycle methods are unsupported when no lifecycle is configured.

## Declare what a connection reaches

A profile may list the keys that identify what it reaches, read from your own configuration without a call to the target: the origin and the certificate authority of a cluster's API server, the account of a cloud profile. A host that keeps history uses them to see that two things are one, such as a connection and the cluster it reaches, or two profiles of one account. Set `types.Connection.Keys` (or `ConnectionOpts.Keys`) where `LoadConnections` builds the profile. The keys are known while the connection is closed; the keys your catalog declares in `Catalog.ConnectionKeys` come in addition once it is connected.

- Use core kinds only (`link.Core`), at most `link.MaxConnectionKeys`, each with a value its kind accepts and no two alike. `link.ValidateConnectionKeys` says which, and a list that holds a key it refuses is refused as a whole.
- Write a certificate authority with `link.SPKIDigests` and no other hash. It returns the first 16 distinct `x509.spki` values in sorted order, or none for a PEM bundle over 1 MiB. The authority alone links nothing; with the origin of the API server (`http.origin`) it links a connection and the cluster it reaches (`link.PairRules`). A profile that skips the verification of TLS states no authority and lists none.
- A key is not a credential. List an origin, the hash of a public key, an account number; never a token, and never a URL with a user in it (`http.origin` refuses it).
- The keys are yours, not the host's. The controller ignores keys submitted with an override. An override inherits keys only when it supplies no private data and its `ID`, `UID` and `Data` match the native or previous effective profile. Even an explicit empty private map clears the keys.
- The SDK sends `keys` only to a host that announced `FeatureConnectionKeys`; a host that predates it is sent the same profiles without them, so a plugin may list keys for every host.

## Say which system a connection points at

A configuration can be pointed at another system under the same name: a cluster rebuilt, a context edited to another server. A plugin says what each profile reaches in `types.Connection.Target`, so that a host never acts on the new system as if it were the old one.

- The value is opaque: at most 128 bytes (`types.MaxConnectionTargetBytes`) of visible ASCII. A host only compares it. It is not a key, holds no secret and needs no address: use a digest.
- **Treat it like the server's address.** A digest of an address can be guessed. Keep it out of logs, telemetry, activity records and agent output, and out of pages that have no use for it.
- **The same `ID` with another `Target` now reaches another system.** The host ends the connection, says that it now points elsewhere, and does not connect it again by itself; offer the person one step to connect again.
- **Compare with the last known value.** Empty means unknown and nothing follows from it, but it forgets nothing either: `A`, then empty, then `B` is a change. A host keeps the last `Target` it knew for each connection, as the SDK's controller does for its clients.
- A write that was running when the connection ended may have been applied by the old system: the host reports it as **outcome not known**, not as cancelled or failed. Logs and shells end the same way.
- Build it from exactly what chooses the system. It must not change for a new credential, user, default namespace or display name, or every rotation ends the connection.
- Set it wherever you build the profile: in `LoadConnections`, and in the profiles you send from `WatchConnections` or return from `CheckConnection`. It is known while the connection is closed. Leave it empty when you cannot read it for certain; never set a placeholder.
- The controller retires a running client when the `Target` of its profile changes from the last known one, for every host. A saved profile (a host's override) with the same `ID`, `UID` and `Data` as the native one, and no private data of its own, has the native profile's `Target`. **A saved profile with its own configuration has none**, so a system repointed under it goes unseen.
- The SDK sends it only to a host that announced `FeatureConnectionTarget`; an older host is sent the same profiles without it.

For a kubeconfig context the system is chosen by the server (its origin and its path: a proxy may serve many clusters under one origin), the public keys of the certificate authority and the TLS server name, and not by the user or the namespace:

```go
// kubeTarget is empty when the configuration does not say for certain which cluster it is. ca holds
// certificate-authority-data, or the file that certificate-authority names; a named file that cannot be read is also
// unknown, so the caller then leaves Target empty.
func kubeTarget(cluster *clientcmdapi.Cluster, ca []byte) string {
	kind, _ := link.Core().Lookup(link.KindHTTPOrigin)
	origin, ok := kind.Normalize(cluster.Server)
	server, err := url.Parse(cluster.Server)
	if !ok || err != nil {
		return ""
	}
	parts := []string{origin, strings.TrimRight(server.EscapedPath(), "/"), cluster.TLSServerName}
	if len(ca) != 0 {
		digests := link.SPKIDigests(ca)
		if len(digests) == 0 {
			return "" // an authority is stated and none can be read from it
		}
		parts = append(parts, digests...)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}
```

A certificate authority renewed with the same key leaves the value as it is. A new or an added key changes it and ends the connection: the host cannot tell that from a rebuilt cluster.

A server URL with a user in it gives an empty `Target` (unknown), because `http.origin` refuses it, so a repoint of such a connection goes unseen. Never log the error of `url.Parse`: it can quote the URL, password included.

## Say that a connection now reaches another system, and take the answer

A connection of the same id can come to reach another system than before, and sometimes only a start or a check tells: keys that sign in to another account, a cluster rebuilt behind the same address. You then say what you found. The host holds the connection, asks the person, and gives you their answer with the next start.

**One rule: a yes is for one name.** The name is the text that `Target` has, or would have, for that system. Whether you listed it or found it, the start after the yes carries it, and you follow the connection to that system and to no other.

A host need not stop the connection before that start: the `Controller` never joins it to a client that was made without this answer, but first retires that one as a stop does, and then calls `CreateClient` with the name. What a stop does not end stays the host's to close before the start, or it lives on at the old system: the connection's exec sessions, its port forwards that name no resource, and its log sessions ([session lifetimes](#check-accepted-session-lifetime)).

**Who asks:**

| What changed | Who finds it | What you do |
|---|---|---|
| `Target` from one value to another | the host, at the next listing | follow it once the start carries it as the accepted name; return `resourcev2.NewReplaced(target)` to a start that comes before |
| the system, while `Target` is empty or the same | you, in `CreateClient` or `CheckConnection` | return `resourcev2.NewReplaced(name)` |

The start after either yes carries the name, so a changed `Target` needs no rule of its own: the name that comes is the new `Target`. **Follow the accepted name and nothing else.** Never conclude that the host has compared two `Target`s because you listed both: the yes may have been for a third system, and the host may not have read your last list.

- **Name it with a digest,** made as your `Target` is: at most 128 bytes (`types.MaxConnectionTargetBytes`) of visible ASCII. A name of a cluster or an account may be longer or hold other characters, and is nothing for a host to keep. A name that breaks the rule makes the error `INTERNAL`, and nobody is asked.
- **Keep on disk what each connection last went to,** with the `Target` it had then. Without that you cannot tell another system after a restart. The host keeps the answer, and no question: after a restart it asks you again with a start that carries nothing.
- **Do nothing at the other system before the yes,** except the request that tells which system it is.
- `accepted, asks := resourcev2.AcceptedTarget(ctx)` in `CreateClient`. `accepted` is empty for a start that nobody answered for. It comes with each start until one succeeds.
- **Set `min_ide_version` in `plugin.yaml` to the first Omniview that hands answers on.** An older one cannot take part: it hears no question from a start, so a connection that you hold there fails every start and nobody is asked. `asks` is `false` on such a host. It is for a plugin that keeps an earlier rule for it, and a new plugin has no use for it.

For Kubernetes, `Target` is the server and its authority (`kubeTarget` above). A cluster rebuilt behind them has another `kube-system` namespace, and only a started client can read its UID:

```go
// followed is what a connection last went to. The plugin keeps it on its disk, by connection.
type followed struct{ Target, Cluster string }

// follow says whether the connection may go to the cluster that it leads to now. uid is that of kube-system.
func follow(ctx context.Context, connection types.Connection, was followed, uid string) (followed, error) {
	sum := sha256.Sum256([]byte(uid))
	cluster := "sha256:" + hex.EncodeToString(sum[:])
	// A Target says something only where it is known now and was known before.
	retargeted := connection.Target != "" && was.Target != "" && connection.Target != was.Target
	moved := retargeted || was.Cluster != "" && was.Cluster != cluster
	// The name of what was found: the new Target says it, and where that is as before, the cluster does.
	name := cluster
	if retargeted {
		name = connection.Target
	}
	switch accepted, _ := resourcev2.AcceptedTarget(ctx); {
	case accepted == name: // The yes for what is there.
	case !moved && (accepted == "" || accepted == connection.Target): // A first use, or nothing to answer.
	default:
		return was, resourcev2.NewReplaced(name)
	}
	// Write it to the disk before you hand out the client.
	return followed{Target: cmp.Or(connection.Target, was.Target), Cluster: cluster}, nil
}
```

The SDK states and gates the trait `FeatureConnectionAccepted` by itself.

## Sign in once, the others come back

Where several connections use one sign-in, a person who signs in again should not have to press each. A plugin says so in `types.Connection.UnpromptedSignIn`, and a host may then start the others once one of them is proven good.

The one value says two things, and a plugin states both or neither:

1. **Which connections use one sign-in:** the same value, at most 128 bytes (`types.MaxUnpromptedSignInBytes`) of visible ASCII. Use a digest of what the sign-in is. It holds no secret, account or profile name.
2. **That a start with it asks nobody,** in everything the start does: no browser, no login program or dialog that prompts, no code to type, no security key to touch, no fingerprint, no keychain or password manager to unlock.

A host compares the value only between connections of one plugin, never across plugins.

State it only where the configuration proves it, read without a call to the target and without running the login. A login program that might prompt gets no value: a host starts such a connection only when a person asks. A connection that needs no sign-in at all (a client certificate, a static token) has nothing to share and gets none. A saved profile with its own configuration has none, as for `Target`. The SDK sends it only to a host that announced `FeatureConnectionUnpromptedSignIn`.

## Say what a pending check waits for

`CheckConnection` and `GetConnectionStatus` may return `PENDING` while the connection is not up yet. Set `types.ConnectionStatus.WaitsFor` when you know what it waits for: `types.ConnectionWaitsForLogin` for a login that is under way, whether its program runs, runs again in a while or waits for a person.

- It is a code from a closed set, and never words. `Details` stays free text that nobody matches. Anything that is no code of the set, or that comes with another status than `PENDING`, is not sent.
- The SDK's controller does not know what a start waits for: its start answers `CONNECTED` or fails, and its state is `PENDING` with no code. To say it while a start runs, wrap `GetConnectionStatus` of the controller and set the code on a `PENDING` status, from what you already know: the call must not wait or probe.
- In a plugin on an older SDK, `GetConnectionStatus` never carries the code.
- The SDK sends it only to a host that announced `FeatureConnectionWait`; an older host is sent the same status without it.
- A host reads empty as "not said": from an older plugin, from one that does not know, and for a code of a later release. It then shows what it shows for any `PENDING`.

## Tell one client from another

The answers of `StartConnection`, `CheckConnection` and `GetConnectionStatus` name their client in `types.ConnectionStatus.ClientID`. A host compares it with the ID it holds for the connection: equal is the client it knows, different is another one, and empty says nothing. After a start whose answer was lost, `GetConnectionStatus` asks without starting. IDs have no order: an answer to a call made before the latest start says nothing about which client is newer, so ask again.

- The SDK's controller sets it, to a random ID for each client that it makes: none while the client is being made or when its start failed, and the same when only the name of the connection changes. A provider that implements `ConnectionLifecycle` itself sets its own: 1 to 64 of `[A-Za-z0-9._-]`, new for each client, and never derived from a credential.
- The SDK sends it only to a host that announced `FeatureConnectionClientID`.

## Say what a connection was called before

A plugin that changes how it makes connection ids lists the ids that each connection had in `types.Connection.FormerIDs`, and sets `Config.ConnectionFormerIDs`, so that a host keeps what a person set for the connection, such as a block.

- Set `ConnectionFormerIDs` only if **every** connection carries **every** id it ever had. A host that trusts the claim applies no rule saved for another id: one missed id can turn a blocked connection into an allowed one.
- If an id does not fit (more than 4, or one over the length of a connection id), do not set it.
- If your ids never changed, set it and list none.
- Claim only an id that this same connection had.

A host: only the size and the text of an id are checked. A claim may name its own connection's id or repeat one (the SDK's controller leaves both out), name another connection's present id, or be shared by two connections. It is about the ids of the same plugin only and may only narrow access. A profile that the host added, and an override whose native connection is gone, also after a restart of the plugin, count as if the trait were not stated. Clean an id before it is shown: it may hold control or bidirectional characters.

## Publish connection/server facts

Set `Config.ConnectionMetadata` to negotiate the optional `connectionMetadata` trait. The callback receives the configured profile and an already-started, lease-bound client. It must return public server/service observations, not modify `Connection.Data` or return resource inventory.

Inside the callback, after acquiring `version` and its UTC `observedAt`, construct an update:

```go
return resourcev2.ConnectionMetadataUpdate{
	Set: map[string]resourcev2.ConnectionMetadataObservation{
		"kubernetes.server_version": {
			State:      "success",
			Value:      version,
			ObservedAt: observedAt,
		},
	},
}, nil
```

Use namespaced keys such as `aws.region` and `kubernetes.server_version`. Dots are literal map-key characters. Keep each key's meaning and JSON type stable; use a new key for incompatible changes. Unknown keys remain extensible without a registry.

| Provider result | SDK behavior |
| --- | --- |
| Successful key in `Set` | Store its value and observation timestamp as current |
| Unavailable key in `Set` | Keep its previous value stale, or report unavailable if none exists |
| Key in `Remove` | Delete it |
| Omitted key | Preserve its value and freshness |
| Overall callback error | Mark retained values stale and expose a safe refresh error |

An attempted key must produce success or unavailable. An update is atomic; overlapping set/remove keys and invalid or oversized JSON reject the result. Explicit null, false, zero, and empty string remain values. Use strings for large integers, IDs, and versions that cannot round-trip through JavaScript numbers.

Limits apply to encoded JSON, including native `float32` values: 16 KiB per entry and 256 KiB per snapshot. Admission and wire encoding enforce the same limits, so an accepted value remains readable across the plugin boundary.

`ConnectionMetadataProvider` exposes `GetConnectionMetadata`, `RefreshConnectionMetadata`, and `WatchConnectionMetadata`. Get never acquires. Refresh never starts a connection. Start schedules observation; concurrent refreshes coalesce. `InvalidateConnectionMetadata` queues a serialized refresh when server discovery changes. Reuse cached facts only when cache updates share that acquisition ordering.

Stop revokes publication before cancellation and retains observations as stale. Reconnect creates a new generation; configuration changes and removal clear old facts. Revisions remain monotonic within the provider lifetime, including removal tombstones. Watch replays current snapshots/tombstones and returns `RESET_REQUIRED` when a slow consumer must resynchronize.

Current means generation-valid, not a recency guarantee. Metadata grants neither resource capabilities nor authorization. Never publish credentials, raw native errors, or resource counts. Sanitize endpoint userinfo, query strings, and fragments before returning values. Metadata remains in memory and never becomes desired profile configuration.


## Follow the state transitions

The main startup and retry path is below. Stop or Close can also interrupt startup; use the retirement sequence in the next section for cancellation and drain ordering. Retirement is not an additional public readiness status.

```mermaid
stateDiagram-v2
    direction LR
    [*] --> Disconnected: Load
    state "DISCONNECTED" as Disconnected
    state "PENDING" as Pending
    state "CONNECTED" as Connected
    state "FAILED" as Failed
    Disconnected --> Pending: Start
    Pending --> Connected: Ready
    Pending --> Failed: Failure
    Failed --> Pending: Retry
    Connected --> Disconnected: Stop or client-config change
```

A failed start retains only safe `FAILED` status after cleanup, not its client or diagnostic error. Retry clears that marker and creates a fresh generation. Stop or meaningful configuration replacement clears it too; display-only edits preserve it.

`CONNECTED` means successful lifecycle registration. Network health may change independently.

## Respect lease and retirement ordering

```mermaid
sequenceDiagram
    participant Request
    participant Controller
    participant Native as Native client / callbacks
    Request->>Controller: Admit callback lease
    Controller->>Native: Callback(combined context, borrowed client)
    Note over Controller: Stop / reconfigure / Close begins retirement
    Controller->>Controller: Reject new leases and cancel generation
    Controller->>Native: Cancel source sessions and leased work
    Native-->>Controller: Sources stop and callbacks release leases
    Controller->>Native: OnStop(cleanup context)
    Controller->>Native: DestroyClient(cleanup context)
    Note over Controller: Retired result fences prevent stale success
```

Return borrowed clients before retirement can finish. Do not retain the client or lease context for unowned background work.

| Owner | Cancellation and concurrency rule |
| --- | --- |
| Startup creator | Its request cancellation cancels startup until construction finishes |
| Concurrent startup waiter | Its cancellation ends only its own wait, not shared startup |
| Controller | Owns an accepted generation after the start request completes |
| Request lease | Combines caller, controller, and generation cancellation |
| Provider callback | Observe cancellation; synchronize shared native client and captured state |
| Cleanup hook | Uses context without retired cancellation/deadline; must terminate without waiting for that cancellation |

Callbacks can overlap across requests, watches, connections, and discovery. A blocked callback can block retirement. Result fences reject retired results even when native code ignores cancellation; fences do not unblock native work.

Never synchronously stop, close, or reconfigure the generation whose lease your callback holds. Retirement waits for that lease. Teardown hooks must not synchronously reenter inventory mutation or refresh.

Connection snapshots are independent mutable copies at SDK boundaries. Editing a returned profile does not apply a configuration change. General finite inputs/results remain borrowed during SDK use; return stable, independently owned results.

See [full lock and ownership rules](resource-v2-contracts.md#concurrency-and-ownership).

## Apply configured-profile overlays

`ApplyConnectionOverlay` replaces the explicit desired in-memory overlay. The host owns persistence and startup replay; the SDK does not rewrite native configuration files.

| Overlay change | Effect |
| --- | --- |
| Upsert | Manual profile or override; native refresh cannot erase it |
| Disabled ID | Tombstone; native refresh cannot resurrect it |
| Empty overlay | Restore native configuration |
| Display-only edit | Preserve active client generation and the native profile's keys |
| ID, UID, public data, or private client-config change | Retire affected generation before publishing effective inventory |

Inventory changes stage affected routes, block new starts, cancel/drain old generations, then publish effective inventory together. Failed teardown or canceled application keeps previous desired inventory, but already retired clients stay retired.

Reapplying an earlier profile never resurrects old clients or epochs. Do not persist native private credentials. See [overlay inheritance and failure rules](resource-v2-contracts.md#connection-lifecycle-and-overlays).

## Bind utilities without inventing resources

A connection lease selects native access. It does not grant canonical resource permission.

| Utility input | Required admission |
| --- | --- |
| Canonical resource reference | Selected configured connection, exact route, accepted catalog observation; host authorization remains separate |
| Explicit route without reference | Matching selected configured connection; no fabricated reference or pin |
| Opaque nonreference selector or cluster metric | No fabricated resource or catalog pin; selected connections still use registry admission |
| No selected connection, reference, or route | `WithUtilityConnection` may call directly without registry admission |

Resource-bearing data is not automatically reference-bearing intent. `WithUtilityConnection` does not perform an unrelated Get. Body validation alone does not establish connection admission.

### Check accepted-session lifetime

| Utility | Lifetime boundary |
| --- | --- |
| Resource forwarding | Retains configured-generation lease through accepted session close, native completion, or retirement |
| Logs | Creates `connecting` session before asynchronous native readiness; admission lease does not cover that acquisition |
| Exec | Session engine owns accepted-session close and RPC-independent lifetime; do not assume forwarding's retained lease |
| Metrics | Request/stream cancellation and owner-scoped subscriptions remain attached |

**Logs require explicit integration cleanup.** Connection retirement alone does not cancel or await asynchronous log acquisition. Close affected log sessions when retiring a connection, or shut down the log manager. Returning a session is not proof of native readiness. Stronger generation ownership remains a pending contract decision.

For stream readiness and utility-specific details, use [advanced lifetime contracts](resource-v2-contracts.md#utility-and-stream-lifetime).

## Next steps

- [Declare capabilities and add handlers](resources.md).
- [Look up requests, results, and errors](resource-v2-api.md).
- [Register other SDK capabilities](capabilities.md).
- [Migrate lifecycle and utility callers](sdk-v1-v2-overview.md).
