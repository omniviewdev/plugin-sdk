# plugin-sdk

The SDK for creating plugins in Omniview, the Integrated DevOps Environment

## Plugin author documentation

Start with the [plugin author guides](docs/README.md),
[build your first resource plugin](docs/quickstart.md),
[start a plugin that is only UI](docs/ov.md#start-a-plugin), or
[build a theme plugin without code](docs/themes.md).
Use the [resource API reference](docs/resource-v2-api.md) for signatures and
contracts, or [agent-only work](docs/capabilities.md#agent-only-work) for what an agent may run.

## Internal Logging

Use `log` for plugin runtime/internal logging. This is separate from the log capability API in `pkg/v1/logs`.

See [docs/internal-logging.md](docs/internal-logging.md).

## Log capability readers

`pkg/v1/logs` treats clean reader EOF as source completion, including follow
requests. Completed sources do not reopen or replay their history. Genuine
reader-open failures and read errors, including unexpected EOF, retain bounded
reconnection. Cancellation closes readers and ends their session normally.
Handlers must return a streaming reader promptly; do not buffer follow responses
until EOF before returning the reader.

### Replay markers

A source's stream starts with its **replay**: the lines the source already held when
the stream opened. Everything after it is live. A reader that wants to know where the
replay ends, instead of guessing from timing, asks for **replay markers**: each line of
the replay is flagged (`LogLine.Replay`) and a **caught-up** event
(`StreamEventSourceCaughtUp`) follows the last of them. Those three words each name one
thing and are used for nothing else: *replay* is the lines (and the plugin's count of
them), *caught up* is the event, *replay markers* is the opt-in and what it asks for.

The reader sets `logs.ParamReplayMarkers` to `logs.ReplayMarkersOn` in the session's
`Params` (names that start with `omniview.` are reserved to the SDK). The create reply
says whether the plugin accepted: `LogSession.ReplayMarkers` is true when it did and
false when no caught-up event will ever come (the reader did not ask, the plugin's SDK
predates replay markers, or its handler does not declare `ReplayCount`), so "never" is
told from "not yet" without a timeout. It is decided when the session is created and
does not change. A reader asks only when the `plugin-sdk` its own Go core is built on
includes replay markers: a reader built before them that asks anyway decodes the
caught-up event as `SourceAdded`, an event for a source joining.

A handler takes part by setting `logs.Handler.ReplayCount` beside `Handler`. `Handler` is
unchanged: it opens one stream per source, its replay and its live lines together, with
the request it always got, and the SDK never splits or filters that stream.
`ReplayCount(ctx, req)` returns how many lines at the head of that stream are replay: it
counts what that stream delivers first, not what the source holds (a source of 50,000
lines opened with a tail of 1000 has a replay of 1000; a larger number flags every line
for good and the caught-up event never comes).
For a session that asked, the SDK calls it just before it opens a source's stream (and
again before each reopening), so the open is later by that call; it flags that many
lines `LogLine.Replay`, and sends the caught-up event for the source after the last of
them, or as soon as the stream opens when the count is zero. With `Follow` false the
stream ends: `ReplayCount` is not called, every line is flagged and the caught-up event
comes when the stream ends. A session that did not ask gets the stream it always got, and
`ReplayCount` is never called.

What a reader may rely on, and what it may not:

- Which lines are delivered, and in what order, is the handler's stream's, as before. The
  flag and the event say something about the lines; they never add, remove, reorder or
  deduplicate any. Within one opening of a source, flagged lines come first, then the
  caught-up event, then lines that are not flagged.
- A source that asked and has not been caught up is **unknown**: neither live nor replay as
  far as the reader can tell, for as long as that lasts. Normally that is tens of
  milliseconds. It can last, because the count is made before the stream opens (see the
  next point) and the SDK adds no timer. A reader shows no rate for such a source rather
  than guessing one; the flag stays authoritative for each line.
- The count is a number of lines, not an identity: the SDK flags the first lines it
  reads. If the source changed between the count and the open, the flagged lines can
  differ from the counted ones. A stream that opens with more lines than counted has the
  extra ones unflagged. One that opens with fewer (a log rotation in between) has its next
  live lines flagged until the count is reached, and the caught-up event waits for the
  last of them, so a quiet source stays unknown. On a real kubelet, with a rotation forced
  between the count and the open, a silent pod got no caught-up event in 40 s and a pod
  writing a line a second had 33 live lines flagged as replay. Neither loses or repeats a
  line.
- A source that is reopened after a read error delivers its tail again, flagged, and is
  caught up again, as the repeated tail was before; a source that is disabled and enabled
  again does too. A source that is cancelled, removed or closed, or whose stream ends
  before the counted lines, is not caught up for that opening.
  Two openings of one source can overlap: when an update disables and enables a source
  while its old opening is still delivering its last counted line, that line and the old
  opening's event arrive after the new opening's event. Both openings are counted and
  marked, so the reader sees the source caught up twice, the second time for the old
  opening.
- A count that cannot be given (`ReplayCount` returns an error or a negative number) fails
  the attempt as a failed open does: it is retried with the reconnect backoff and
  reported with `StreamError` when the attempts run out.
- The SDK adds no timer. A `Handler` or `ReplayCount` call that never returns holds its
  source. A source queued behind `MaxConcurrentStreamsPerSession` sends no event and no
  line until a slot frees. `LogSession.ReplayMarkers` says whether the caught-up event
  can come, not when; a reader that needs a bound sets its own.
- The caught-up event is sent to a reader that asked whether or not the session set
  `IncludeSourceEvents`. `ReplayCount` can run at the same time for different sources of
  one session, and while it runs it holds the source's concurrency slot as the open does.

## Settings validation

Register `settings.Setting.Validator` with a
`func(interface{}) settings.ValidationResult` to return contextual validation
feedback. Set `Valid` for accepted values and provide a stable `Code` plus a
user-safe `Message`. Validators may read provider state, but must not mutate
provider values, definitions, or handlers. Bound any external work.

This is a breaking source migration: replace error-returning `Validator` callbacks
with callbacks returning `settings.ValidationResult`, then rebuild plugins.
There is only one callback; no legacy callback adapter is provided.

`Setting.Validation` and `Provider.ValidateSetting` check drafts without saving.
Writes validate again and reject invalid values; bulk writes validate all values
before changing any. Sensitive settings always return generic feedback.
Invalid structured results with an empty message receive generic user-safe feedback;
nonempty contextual messages remain unchanged. `Setting.Validate` enforces writes
by calling the same `Setting.Validation` evaluation and returning rejection messages
as errors.

`Provider.CommitSettings(ctx, values, persist)` normalizes and validates each proposed
value exactly once, then passes only the normalized changed values to `persist`.
The callback receives scoped setting IDs and detached values. Persistence runs
before publication; returning an error leaves all values unchanged and sends no
notifications. After persistence succeeds, the provider publishes the prepared
values without validating again. A nil callback performs an in-memory commit.
Root `SetSetting` and `SetSettings` use this same transaction path.

Validators and persistence callbacks may read the previously published provider
state. They must not call provider mutation methods or wait for another mutation:
transactions serialize value and definition writes. Change notifications run
after publication, outside transaction serialization, and may read or mutate the
provider, including starting another commit.

Waiting transactions honor context cancellation before validation or persistence.
Once persistence succeeds, the provider publishes even if cancellation follows:
durable success must not become a rejected commit. Root setters use
`context.Background()`. The v1 client caps commits at 30 seconds while honoring
earlier caller deadlines.

`settings.CommitResult` reports `Committed`, `Applied`, and `Uncertain`. The plugin
RPC uses a bidirectional commit stream: the plugin prepares values, the host
persists and acknowledges them, and the plugin publishes. If host persistence
succeeds but the final RPC response is lost, the client returns durable success
with `Committed: true`, `Applied: false`, and `Uncertain: true`; do not retry as
though persistence failed. Rebuild both host and plugins for this breaking RPC
cutover; the old RPC write endpoints are removed.

`Setting.RequiresRestart` is definition metadata. `Setting.PendingRestart` is a
host snapshot projection, not provider-owned restart state. `settings.CloneValue`
detaches supported JSON values and typed setting slices; it is not an arbitrary
Go object copier. `Provider.GetCategoryValues` returns detached category values
for trusted internal consumers, including sensitive values; do not expose that
accessor as an authorized public snapshot.

Draft validation and commits share schema-driven normalization before the custom
validator runs. JSON arrays become native `[]string`, `[]int`, or `[]float64`
according to the definition. Booleans accept only booleans. Integers reject
fractional and out-of-range numbers; floats reject NaN and infinity. Validators
receive canonical values for both drafts and writes.

The settings capability exposes draft validation through gRPC using a dedicated
`ValidateSettingRequest`, executing callbacks inside the plugin rather than on
serialized host copies. Rebuild plugins and the
host against the updated SDK to use this RPC. Older plugin processes report an
unsupported RPC instead of approving unvalidated drafts.

## Per-connection setting values

Set `Setting.ConnectionOverridable` so each connection may hold its own value for a setting, and read it
with `settings.ForConnection(provider, connectionID)`: the connection's value, else the plugin-level value
(the default until changed). The result has `Provider`'s getters. A provider without overrides, an unknown
connection and an empty connection ID all read the plugin-level value. `Setting.Overridable` is never true
for Sensitive, Password or `RequiresRestart` settings, and `sdk.NewPlugin` panics when one of them sets the
flag. The flag is field 13 of the `Setting` message: older readers skip it, a setting from an older plugin is
not overridable, and a receiver clears the flag on a setting that cannot be overridden.

A `Reader` from `ForConnection` is live: every read looks at the current table, so it sees later commits, and
two reads of related settings (an image and a namespace, say) can straddle a commit. There is no snapshot API.
A stored value that no longer fits its setting is ignored on read and logged by setting ID; so is one for a
setting that stopped being overridable, without the log. Either way the plugin-level value is read.

The provider from `NewProvider` implements `settings.OverridesProvider`. `CommitOverrides(ctx, table, persist)`
replaces the whole `settings.Overrides` table (connection ID, then setting ID): a connection left out loses its
overrides, and an empty or nil table clears them all. Each value is normalized and validated as `CommitSettings`
does. `persist`, a `settings.OverridesPersistFunc`, receives a copy of the normalized table, and the table is
published only after `persist` succeeds, so a `persist` that fails or panics leaves the current table in force.
Table commits and plugin-level commits share one write lock. No change handler fires on a table commit: read an
overridable setting at use, through `ForConnection`. The table is held in memory only. Persisting it is the
host's job, and the host resends it after each plugin start.

A table is bounded: `settings.MaxOverrideConnections` (1,024) connections, connection IDs of 1 to
`settings.MaxConnectionIDBytes` (256) bytes with no control characters, and, on the wire,
`settings.MaxOverridesBytes` (1 MiB) for the whole table. A table over a limit, or with any entry the provider
refuses (an unknown setting, one that is not `Overridable`, a value that does not normalize or validate), is
refused whole: nothing is persisted or applied. The refusal is a `*settings.ValidationError`. For a refused
entry its `Violations` name up to 16 offenders in sorted order (connection ID, then setting ID), each as a
field with a fixed reason: `settings.ConnectionField(connection)` for an invalid connection ID,
`settings.OverrideField(connection, setting)` for a setting's entry. They never hold a value, and the
message names setting IDs but not connection IDs. A table past a limit carries the reason only.

On the wire the table is `SettingsValues.overrides` (field 2) of a `CommitSettings` proposal, with `values`
empty, and the plugin echoes its normalized table as the prepared reply. `Client.CommitOverrides` sends it,
passes the echo to `persist`, then acknowledges, and the plugin publishes only then. A refusal is an
`InvalidArgument` status whose `errdetails.BadRequest` carries the same field violations: a host computes
the same fields for each of its own entries, drops exactly those named and resends; any that follow
are named in the next refusal. A plugin that cannot hold a table gives `ErrOverridesUnsupported`, with
`persist` not called and nothing changed: an SDK before v0.28.0, whose reply carries none, or a provider
without one, which answers `Unimplemented`. A proposal without field 2 is a plugin-level commit and never
touches the table. A lost acknowledgement or result is durable success with `Uncertain` set, as for
plugin-level commits: resend the same table. Tables need v0.28.0 on both sides.

A number in a table decodes as `json.Number`, not as the `float64` of plugin-level values, so that an integer
beyond 2^53 reaches the setting, and the echo that `persist` receives, exactly. A typed setting normalizes it
as usual; an untyped value keeps the `json.Number`.

## Application state and workspace isolation

The SDK resolves all owned plugin configuration and capability stores through
`pkg/state.ResolveRoot`. The host must pass its
resolved absolute root as `OMNIVIEW_STATE_DIR`, including when the host selected
that root programmatically. A non-workspace process without this variable retains
the production default `~/.omniview`; nightly hosts must explicitly pass their
nightly root. The SDK never changes `HOME`.

When `OMNIVIEW_WORKSPACE_FILE` is nonempty, it must be an absolute readable v1
workspace manifest with a canonical nonzero `workspaceID` UUID and
`profile.kind: development`. The SDK reads identity/path-boundary metadata,
leaving full manifest validation and mutation to the host.
`OMNIVIEW_STATE_DIR` is mandatory and must agree with the selected profile.
Without a machine-local binding, the default remains the exact literal
`<canonical-shared-profiles>/<workspaceID>/state`; UUID-specific profile/state
symlink remaps are rejected, while HOME/shared profiles-container aliases are
canonicalized.

A host-bound custom root is accepted only when all three v1 machine-local
records match: `<workspace>/.local/profile.json`,
`<custom-parent>/.omniview-profile.json`, and a claim in
`<HOME>/.omniview-dev/custom-profiles.json`. Identity records contain
`schemaVersion`, `workspaceID`, and canonical absolute `stateRoot`; the claims
registry contains `schemaVersion` and `claims`. State must be the literal `state`
child of its dedicated canonical parent. Missing/foreign/malformed or redirected
records, duplicate/nested claims, environment disagreement, and overlap with
production/nightly/default profiles or workspace/registered source storage fail
closed. Absent binding permits only the default, never an unclaimed custom
override. The SDK reads these records but never creates claims, binds/rebinds a
profile, or initializes state during resolution. The host keeps runtime storage
in the default private UUID namespace independently of custom application state.

A moved workspace may retain a durable interrupted sibling-rename journal before
the host rewrites its root. The SDK accepts only the exact recorded rename phase
and current target, clean absolute sibling old root, matching v1 UUID/development
identity, and valid target slug. The old root remains a protected source boundary.
Unrelated root mismatches remain errors; the host still performs full manifest
validation and owns rename recovery.
The native-independent `pkg/profilecontract` package owns these v1 binding,
claim, and ownership-journal schemas and shared read-only identity validation.
Both host and SDK consume that contract directly; only the host validates the
complete portable manifest and publishes or repairs ownership metadata. Metadata
decode failures use fixed diagnostics without including private JSON values.

Plugin IDs and capability filenames must be single nonempty ASCII
letter/digit/dot/underscore/hyphen components, not `.`/`..`, trailing-dot names,
or Windows reserved device names. SDK file operations use `os.Root` handles and
reject symlink aliases in owned plugin/store paths. Returned path
strings such as `GetPluginStorePath` are advisory: external consumers must not
replace handle-based SDK operations with unchecked path-based access.

Development plugins use the same go-plugin handshake/lifecycle RPC transport as
other plugins. The host owns process supervision, readiness, rebuilds, and
shutdown through its managed lifecycle/control client. The SDK does not inspect
`OMNIVIEW_DEV`, intercept stdout, write `.devinfo`, or clean up old discovery
records. The removed standalone runner/discovery APIs have no compatibility shim.
Legacy `.devinfo*` files remain excluded from baseline exports and are not proof
of attachment/readiness or permission to start an imported executable.

### Plugin process profiling

`sdk.Plugin.Serve()` starts an optional local pprof listener when the host explicitly supplies `OMNIVIEW_PLUGIN_PPROF_ENABLED=true`. The default, missing, and other values leave it disabled. Each enabled process binds an automatically allocated IPv4 loopback port and closes its listener when serving ends. Plugin authors do not register a profiling capability or add startup code; existing binaries must be rebuilt with the profiling-capable SDK.

The lifecycle service exposes `GetProfilingStatus` with the process PID, actual listener URL, running state, and any listener error. A listener failure does not stop plugin startup. The host uses this RPC to display process endpoints; it does not infer runtime state from saved preferences.

The shared `pkg/profiling` package also serves host pprof. Requests require the exact numeric loopback Host and no Origin header. CPU and trace captures accept GET only and cap explicit durations at 120 and 15 seconds. Captures are unauthenticated and may contain sensitive data: never publish or forward these ports. Continuous Pyroscope and pprof cannot own the same process's CPU profiler simultaneously; coordination remains manual.

When the host sets `OMNIVIEW_TELEMETRY_CLIENT_ID`, the SDK adds the value to
plugin traces as `omniview.client.id` and Pyroscope profiles as
`omniview_client_id`. An empty value adds neither attribute. Existing plugin
binaries must be rebuilt with this SDK to label their Pyroscope profiles.

Resource v2 streaming actions create finite client and provider spans. They propagate
W3C trace context across the action stream even when gRPC stream instrumentation is
filtered out. Spans identify the action, plugin, connection, resource type and
resource ID, and report readiness stage, outcome and reviewed error classification.
They do not record action inputs, event payloads or provider error messages. Resource
identifiers are operational metadata and should be handled under the deployment's
trace retention and access policy.


### Pre-launch artifact compatibility

`config.PluginMeta.StateIsolation` is optional, additive YAML/JSON metadata under
`state_isolation`. Missing metadata means isolation support is **unverified**.
Its v1 fields are `schema_version: 1`, `capability: state-root-v1`,
`sdk_module: github.com/omniviewdev/plugin-sdk`, a fully resolved lowercase
`sdk_revision` checkout commit hash observed by the builder, `binary_sha256`,
and optional `sdk_source_sha256` identifying the exact selected SDK source snapshot.

A trusted host-owned builder calls
`config.BuildStateIsolationProvenance(binaryPath, sdkRevision, sdkSourceSHA256)`
**after** validating the selected SDK module/path and actual build inputs. It
records the selected checkout's resolved commit. For live editable SDK
worktrees, it computes a stable lowercase SHA-256 source snapshot before and
after the build and rejects a changing snapshot. Dirty edits are supported
without requiring a commit per edit; the source digest identifies the exact
editable build. The SDK does not define a second source-tree hashing algorithm:
the trusted host builder owns that snapshot contract.

The host stores the attestation and independent expected source digest in its
owned artifact/install record, or accepts independently authenticated registry
provenance. Before launch, it calls
`provenance.VerifyArtifact(binaryPath, expectedSDKRevision, expectedSDKSourceSHA256)`
to check capability, schema, module, expected SDK checkout commit, source snapshot,
and exact artifact bytes without executing the plugin. A supplied snapshot must
be lowercase 64-hex and match the trusted expectation exactly. Empty source
digests are permitted only when both expectation and attestation are empty for a
trusted immutable clean-commit build; a source-bound record cannot downgrade to
commit-only verification. Trusted expectations never come from arbitrary artifact
self-assertions. Protect verified artifact bytes from replacement before execution.

These helpers hash and compare attestations; they do not prove source inclusion
or authenticate metadata. Arbitrary `plugin.yaml` claims are not sufficient
authorization. No lifecycle RPC, protobuf, or protocol-version change is needed:
starting an unknown binary to query isolation support is already unsafe.
Existing marketplace executables are **not** retroactively fixed. Baseline-imported
binaries remain inactive until rebuilt with the fixed SDK or verified through an
appropriate trusted artifact pipeline.

Application-state isolation is not a process, credential, or remote-resource
sandbox. Plugin-authored filesystem operations, user-selected exports, external
tool caches, and cluster/account mutations require their own policies.

## Plugin settings sensitivity transport

The v1 settings protobuf carries `optional bool sensitive` with field presence.
Current SDK schema conversion explicitly transmits either public (`false`) or
sensitive (`true`) classification; Password settings are always classified
sensitive, even if a sender supplies `false`. Settings received without this
field are legacy/unclassified and decode conservatively as `Sensitive: true`.
Re-encoding such a setting cannot upgrade it to public. Rebuild legacy plugins
with the corrected SDK before expecting nonsecret settings to remain visible in
secret-safe inspection; absent metadata is not evidence that a value is public.

Conversion preserves setting values/defaults, options, and file-selection
metadata for trusted runtime consumers. The inspecting host must use sensitivity
classification to redact every value-bearing field, including defaults, options,
and file-selection defaults, rather than exposing the raw RPC schema. Malformed
value/default/option payloads fail closed as sensitive metadata. This transport
fix does not change the provider's runtime accessors or itself authorize access
to secret settings.

## Resource v2 boundary

This source targets SDK v0.45.0. Providers use handwritten `pkg/resource/v2`
values and `sdk.RegisterResourcePlugin(plugin, provider)`. Only catalog observation
is required; finite operations, lifecycle, ancillary traits and source sessions
are optional.
Catalog declarations qualify each operation independently, including create,
mutation update and delete. `OperationSourceUpdates` never authorizes writes.

Start with the [plugin author guides](docs/README.md) for a runnable quickstart,
resource recipes, connection management, and capability registration.
Use the [API reference](docs/resource-v2-api.md) for lookup and the
[advanced contracts](docs/resource-v2-contracts.md) for host integration details.
The [Go package overview](pkg/resource/v2/doc.go) links those concepts to the
[compiling public examples](pkg/resource/v2/example_test.go): catalog-only,
get-only, controller lifecycle and custom-provider generation issuance.

Resource RPC wire `5` carries strict JSON action descriptors with a required
effect. Resource actions, connection actions and plugin actions share
[`pkg/action`](pkg/action) descriptors and schemas. Rebuild host and plugin
consumers when moving from an older resource wire; mismatched versions have no
fallback. The host callback broker and resource-aware utility wire remain
independently `2`; the plugin context metadata header remains `2`, distinct
from go-plugin handshake `1`.

SDK v0.41.0 added `(*tools.PluginClient).CallToolWithDispatch`. The custom tools
lane, with that method, was removed later: see [Migrating plugin authoring](docs/plugins/MIGRATING.md).

SDK v0.42.0 adds `Issuer.SignsIn`, an issuer that signs in the plugin's own
connections when a host that negotiated `credential.prompt.v1` asks it to, and
`DeviceCodePrompt.VerificationURIComplete`, the address that already carries a
device code, on the origin of `VerificationURI`. Without prompts the issuer is an
ordinary one; the resource and broker wires are unchanged. See the
[credential capability](docs/credentials-proposal.md#sign-a-connection-in).

On wire `5`, negotiate optional traits separately from the wire version.
`FeaturePreparedActions` enables dispatch with a pinned catalog and descriptor,
and `FeatureActionCancellation` enables operation-ID cancellation.
`FeatureActionReceipts` enables streaming actions to send typed receipts for
native resource incarnations. Receipt reporting is optional for each action.
See [affected-resource receipts](docs/resource-v2-api.md#affected-resource-receipts)
and [action feature negotiation](docs/resource-v2-api.md#action-feature-negotiation).

Resource representation metadata is still `{ID, Revision}`; `SchemaResolver`
resolves one selected target. `CatalogRequest.Refresh` requests discovery
explicitly; ordinary observation performs no schema acquisition. Connection
routes, catalog pins, and action effects do not grant permission; the host owns
authority and public error policy. Generated messages and framing are transport
details, not provider construction APIs.

`buf.gen.yaml` pins protoc-gen-go `v1.36.11` and protoc-gen-go-grpc `v1.3.0`.
Use `make proto` for regeneration; remote Buf generators require no ambient
native `protoc` binary.

### Admission performance

Raw JSON validation walks tokens without retaining a generic document tree.
Domain-object admission retains root presence information without child trees.
Native JSON conversion keeps its existing sized map/list conversion path to
avoid wide-container allocation regressions. Structural admission still precedes
numeric conversion; strict Unicode, duplicate keys, exact numbers, and independent
resource limits remain enforced.

Protobuf map decoding reuses destination storage for duplicate detection without
changing entry-error precedence or mutable ownership. Generic metadata traversal
uses immutable field plans for fixed SDK types; arbitrary caller-defined types
retain uncached admission, so dynamic types cannot grow a global plan cache.
Metadata `map[string]string` admission iterates typed entries without reflective
key/value copies, while retaining the same node, field, depth, and byte budgets.

Profile host and plugin processes separately when evaluating these paths.
Allocation savings from catalog batching and JSON validation overlap; do not add
inclusive profile percentages or infer application-wide gains from microprobes.

## Settings value reads

The v1 RPC client's `GetSettingValue` returns the decoded setting value, not a
protobuf `Any` envelope. It uses the existing JSON-backed settings codec:
numbers decode as `float64`, objects as `map[string]any`, arrays as `[]any`, and
JSON null as `nil`. Malformed or unsupported wire payloads return decoding errors;
RPC status errors propagate unchanged.

## Activity transport budgets

Activity reporter requests allow 256 KiB of JSON. Responses allow 1 MiB so that
persisted source data, later presentation updates, and host-owned record metadata
do not compete for the request budget. All reporter operations use these bounds.
Activity presentations additionally allow at most 128 KiB of encoded JSON,
including JSON/HTML escaping, alongside their existing field limits. Shared
validation rejects oversized presentations before reporter calls or stream sends;
stream receivers enforce the same encoded limit.


## Releasing the Go module

The module is `github.com/omniviewdev/plugin-sdk` at the repository root.
Publish a new, previously unused root tag of the form `v0.MINOR.PATCH` on the
reviewed commit after it has merged into `main`. The module has no source-code
release-version constant, nested module, or publishing workflow; a pushed Git tag
is the Go module release. A GitHub release can accompany that tag but is not
required for Go module resolution. Never move or reuse an existing release tag:
Go proxies and the checksum database treat published versions as immutable.

Before tagging, run the SDK tests with `GOWORK=off GOFLAGS= go test ./... -count=1`
and finish the coordinated host/plugin compatibility checks. After pushing the
tag, confirm the version's `.info` and `.mod` endpoints at
`https://proxy.golang.org/github.com/omniviewdev/plugin-sdk/@v/`, then resolve it
with `GOWORK=off GOFLAGS= GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org go mod download -json github.com/omniviewdev/plugin-sdk@<release-tag>`.
Consumers must pin the new version, update `go.sum`, and pass their own checks
without a local SDK replacement before their releases are published.

### v0.45.0 one relationship vocabulary, one severity scale, signal units

`v0.45.0` closes the vocabulary of relationships between resources and moves the resource RPC wire from `4` to `5`. It
also adds the severity scale and the registry of signal units, and lets a `Subject` name a connection alone. The
relationship change is a break: every plugin must be rebuilt on `v0.45.0`, and the host moves with them. See
[Migrating plugin authoring](docs/plugins/MIGRATING.md) and [Relationships](docs/resource-v2-api.md#relationships).

A relationship (`resourcev2.RelationshipType`) is one of the core types `owns`, `runs_on`, `uses`, `exposes`,
`manages`, `member_of`, `selects`, `same_resource`, `backed_by`, `authenticates_with` and `issued_by`, or a plugin's own
relation named `<plugin>.<name>`. `RelationshipType.Valid` checks that form and nothing else: whether the prefix is the
plugin's own ID is the host's to check. A descriptor, a derived link or a `ResourceType.Links` entry with any other
text is refused, so the relations `controller` and `member` are gone.

A relationship has a direction. `EdgeSymmetric` joins `EdgeOutgoing` and `EdgeIncoming`; `same_resource` is symmetric
and no other relationship is. `RelationshipType.HolderDirection` and `RelationshipDescriptor.HeldBySource` say which
end records a relationship: the owned resource for `owns`, the origin for every other core type, either end for
`same_resource`. A plugin relation takes its holder from its descriptors, and `ValidateRelationshipCatalog` requires
the descriptors of one plugin relation to carry one direction.

`RelationshipExtractor.Method` is an `ExtractorMethod`, one of `MethodFieldPath`, `MethodLabelSelector` and
`MethodLabelSelectorObject`; the SDK refuses any other value. A `DerivedLink` carries a `Direction`, field 5 of
`DerivedLink` on the wire: whether the resource that carries the link is the origin (`EdgeOutgoing`, the default), the
destination (`EdgeIncoming`) or neither (`EdgeSymmetric`). `LinkRelationController` becomes `LinkRelationOwns` (`owns`),
and `LinkRelationMember` becomes `LinkRelationMemberOf` (`member_of`). An object that names its controlling owner
carries `owns` with `EdgeIncoming`, and a release that lists the objects it rendered carries `member_of` with
`EdgeIncoming`.

A host and a plugin built on different resource wires refuse each other's first call with
`unsupported resource wire version; coordinated SDK cohort required`. Go API changes which stop code from compiling:
`LinkRelationController`, `LinkRelationMember` and `MaxLinkRelationBytes` are removed, and `RelationshipExtractor.Method`
is an `ExtractorMethod` (a constant still assigns; a `string` variable needs a conversion). A switch over
`EdgeDirection` or `RelationshipType` that the `exhaustive` linter checks needs the new cases. `Subject.Reference` is a
pointer, below.

`pkg/severity` is the one scale for logs, events and findings: `Trace`, `Debug`, `Info`, `Warning`, `Error` and `Fatal`.
`Severity.Rank` gives a step its place, 1 for `Trace` up to 6 for `Fatal`, the numbers of logs v2's `LogLevel`, and
`Severity.Valid` tells a step from other text. The zero value means unknown and is not a step. `pkg/signals/unit` is the
one registry of the units that a signal's values are in: `none`, `cores`, `bytes`, `seconds`, `count`, `ratio`,
`percent`, and the rates `bytes_per_second` and `count_per_second`, each with its dimension. Values are always in the
base unit, and the registry parses no native text. Both packages are new and break nothing.

`resourcev2.Subject.Reference` is a `*ResourceReference`. A nil reference is the connection-wide subject: it names the
connection its `Route` selects and no resource, has no address and so no `AddressKey`, and carries no `Part`.
`Subject.IsConnectionWide` reports it, and `ValidateSubject` checks a `Subject` whole, bounding the opaque text of a
`Part` by `MaxPartTextBytes` (256 bytes). The pointer is a Go API break with no known caller: code that reads
`subject.Reference.Address` must handle nil, and a literal takes the address of its reference. The JSON of a `Subject`
with a reference is unchanged, and a nil reference is omitted. See [Subject](docs/resource-v2-api.md#route-qualified-admission).

`pkg/signals` is the one data shape of metrics, logs and events: a `Frame` of fields of equal length, of the kinds
series, numeric, logs and events, made with a builder and checked by `Frame.Validate` against the caps of `limits.go`
(the contract `omniview.signals.frame`, type version 1.0). A frame has two wires and both are new. Between a plugin and
the host it is the message of `proto/v1/signals` (`omniview.sdk.signals.v1`, messages only): `Frame.ToProto` writes it
and `signals.FromProto` reads it. `FromProto` checks every count, length and offset against the caps before it
allocates, takes the message's columns without copying them, and leaves `Validate` to the caller, because a stream
frame is checked with the tables of its session. To a window it is columnar JSON: `Frame.AppendJSON` writes it and
`signals.FromJSON` reads it, a series on a grid costs its start and step and nothing for a point, and a log line costs
the bytes that it has. A series of 10,000 points on a grid is 8.0 bytes a point in protobuf. `RuleWire` is the rule of a
decoder's refusal of a message or a document that is not a frame. `pkg/signals` and its proto are new and break
nothing.

### v0.43.0 credential revocation handle

`v0.43.0` adds `credential.revocation-handle.v1` to the credential wire
(`omniview.sdk.credential.v1`, version `1`), so that a host can keep in its durable revocation record only what
`Revoke` needs and never the state which renews a lease. An issuer which declares revocation (`Explicit` or
`Verified`) states, with every lease it issues or renews, how that lease is revoked: a **revocation handle**
(`IssuedLease.RevocationHandle`, `Issued.revocation_handle` (8), one to 512 bytes: for example the upstream's lease ID
and the server which issued it), or that nothing can end the lease early (`IssuedLease.Unrevocable`,
`Issued.unrevocable` (9)), which a host settles as "revocation unknown" without a call. The handle is sensitive but not
material and must not contain the credential; the SDK refuses, with `DataLoss`, a handle which contains as exact bytes
the value (8 bytes or more) of a secret field of the lease's own material. That is a guard and not a proof. Once the
host and plugin negotiated the feature, `Revoke` and `Observe` of that issuer carry the handle
(`LeaseOperation.RevocationHandle`, `LeaseOperation.revocation_handle` (12)) and no `IssuerPrivateState`; `Renew` still
carries the state and never a handle.

Toward a host which did not negotiate the feature the plugin SDK omits the handle and the statement, whatever the
issuer returned, and that host sends the private state as before; that path is kept for wire compatibility only. Toward
one which did, an issuer which declares revocation that states neither a handle nor `Unrevocable`, or both, or a handle
over 512 bytes, fails `Issue` or `Renew` with the `DataLoss` class, as does an issuer which declares none and states
either; a `Revoke` or `Observe` which names its lease the wrong way, including one which carries private state, fails
with `InvalidArgument`. A plugin built on an earlier release and a host which does not offer the feature are
wire-identical to `v0.42.0`. See [Name a lease by its revocation handle](docs/credentials-proposal.md#name-a-lease-by-its-revocation-handle).

A host which must not persist an issuer's renewal state serves an `explicit` or `verified` issuer only on a bind which
negotiated the feature, journals the handle of each lease (replacing it at every renewal) and never
`IssuerPrivateState`, which stays in memory for `Renew`, settles an `Unrevocable` lease as unknown without calling the
issuer, and settles a journal entry which the current bind cannot address (the plugin was downgraded to a build which
does not agree the feature) as unknown, never calling it. Nothing is journaled without the agreement. A plugin which
declares revocation and states neither a handle nor `Unrevocable` is refused by the SDK, so such a plugin must be
updated before the host offers the feature.

`credentialtest.Mount` does **not** offer the feature by default, because no released host offers it: a `Mount` is the
host a plugin meets today, which sends the private state. `credentialtest.WithFeatures(protocol.FeatureRevocationHandle)`
mounts the host which offers it; `Harness.RevocationHandle(result)` and `Harness.Unrevocable(result)` return what the SDK
delivered, and `WithoutFeatures(protocol.FeatureRevocationHandle)` says explicitly that the host predates the feature.
An issuer which declares revocation reads its lease from one or the other, so test it on both hosts; naming the first
six extensions in `WithoutFeatures` mounts a host which offers none.

Go API changes which stop code from compiling: adding fields to `IssuedLease` and `LeaseOperation` breaks unkeyed
struct literals of them; name the fields. Everything else is additive.

### v0.35.0 credential presentation

`v0.35.0` adds `credential.presentation.v1` to the credential wire (`omniview.sdk.credential.v1`, version
`1`): what a host needs to draw a credentials page in the plugin's own words. A type and an issuer gain a
`Title`, a `Description`, a `Category` (one of a closed list) and an `Icon` (the ID of a glyph, never a URL
or an image); a type gains `Groups`; a field, and a parameter of an issuer, gain a `Label`, `Help`,
`Placeholder`, `Default`, `Order` and `Choices` (a field of a type also a `Group`); a slot, a consumer's or an
issuer's input, gains a `Title` and a `Description`. Everything is optional plain text with limits: one line of
printable UTF-8 with no markup characters, at most 64 bytes for a title or label, 256 for a description or
help, 128 for a placeholder and 256 for a default, at most 32 choices and 8 groups. A subtype inherits a base
field's presentation member by member where it states none. The added fields are `Type.title` (6) to
`Type.groups` (10), `Field.label` (6) to `Field.choices` (12), `Issuer.title` (10) to `Issuer.icon` (13) and
`Slot.title` (3) and `Slot.description` (4), with the messages `FieldGroup` and `Choice`.

Presentation is no condition of loading. Toward a host which did not negotiate the feature a plugin which
declares it omits all of it and is described exactly as a plugin built on `v0.34.0` is; one which declares none
is wire-identical to `v0.34.0`. A host which negotiated it refuses presentation from a plugin which did not
(`DataLoss` at `Declarations`), and refuses any which breaks the rules, as it refuses any declaration the
peers refuse. A host is expected to show what the plugin declared first, the canonical table second and words
made from identifiers last. The fields of a `FormPrompt` carry no presentation: the prompt is the host's trusted
entry surface, so a form field with any is refused with `InvalidArgument`.

`credential.CanonicalTypes()` returns the eight canonical `core.*` types with their schema and English
presentation (a title, a description, a category, an icon and a label for every field): the one source of the
SDK's own material checks, so a host which keeps a copy of the schema or a table of words can delete it. The
categories (`credential.Category*`) and the format vocabulary (`credential.Format*`) are named constants,
documented in
[Describe types, fields, issuers and slots](docs/credentials-proposal.md#describe-types-fields-issuers-and-slots).
The format vocabulary stays open: a format a host does not know is plain text.

`credentialtest.Mount` offers the feature by default. `WithoutFeatures(protocol.FeaturePresentation)` mounts a
host which predates it, and naming all six extensions mounts a host which offers none. `Harness.Declarations`
returns the declarations the scripted host was told.

Go API changes which stop code from compiling:

- `credential.Field` is no longer comparable, because it holds `Choices []Choice`. `==` on fields, a field as
  a map key and `slices.Equal` of fields stop compiling; compare field by field or with `reflect.DeepEqual`.
- Adding fields to `Type`, `TypeDeclaration`, `Field`, `Slot`, `Issuer` and `IssuerDeclaration` breaks unkeyed
  struct literals of them; name the fields.

Everything else is additive.

### Issuer results the SDK refuses

An issuer plugin whose own result the SDK refuses to deliver now answers the host with the `DataLoss`
class; it answered `Internal` before. The refusals are a finite expiry beyond the request's cap or the
issuer's own `MaxTTL`, a lease which has expired on arrival, material which breaks the declared schema,
a lease or pending handle outside its limits, a result with no outcome, an audience the peers do not
admit, an observation without a valid time, and discovery which returns too many candidates or a
candidate of another type. A host which takes `Internal` for transient failed these for ever, and every
retry of `Issue` or `Renew` made the issuer mint another credential upstream; the host takes `DataLoss`
as permanent. A panic or an unclassified error in the issuer's own code is still `Internal`. Nothing on
the wire changes, so there is nothing to negotiate; no host built on `v0.32.0` or earlier calls an
issuer. See [Failure classes of an issuer call](docs/credentials-proposal.md#failure-classes-of-an-issuer-call).
`credentialtest` reports the same classes.

### v0.31.0 credential additions

`v0.31.0` extends the credential wire (`omniview.sdk.credential.v1`, version `1`) with five features. Each
is negotiated by name and refused by a peer that did not agree to it, so an unupgraded host or plugin is
never sent a new field: `credential.target.v1` (a consumer reports the target it sends a credential to),
`credential.audience.v1` (an issuer names the audience of an issued lease), `credential.parameters.v1`
(an issuer declares non-secret parameters which a host sets for an issuance),
`credential.lease-inputs.v1` (`Revoke` and `Observe` take declared inputs) and
`credential.aws-credentials.v1` (the canonical `core.aws-credentials/v1` type). The issuer ID `stored`
is reserved. The added fields are `SourceRequest.target` (3), `Issued.target` (7), `Issuer.parameters` (9)
and `IssueRequest.parameters` (11); the other two features add no field. Toward a host which does not
offer them, a `v0.31.0` plugin whose declarations need none of them (no issuer parameters, no AWS
type) is wire-identical to `v0.30.0`; one whose declarations do is not described to that host and
fails `Declarations` with `FailedPrecondition`. See
[Extending version 1](docs/credentials-proposal.md#extending-version-1).

The target a consumer reports and the audience an issuer names carry claims of one kind, `origin`, whose
value is `scheme://host:port` in canonical form: lowercase, an international host name in its ASCII form,
the port always written, and no user information, path, query or fragment. `credential.Origin` builds it;
both peers refuse any other kind or spelling once the feature is negotiated, so a host compares claims byte
for byte. A claim is public: never put a secret in one. Toward a host which did not negotiate the audience
it is dropped, whatever it holds; toward one that did, an audience the peers do not admit fails `Issue` or
`Renew`, and the host receives the `DataLoss` class (no error value crosses to it). See
[Claims and origins](docs/credentials-proposal.md#claims-and-origins).

Two Go API changes stop code from compiling:

- `credential.HostService.Get` and `Watch` take a third argument, `target []credential.Claim`: the
  consumer's own report of where it sends the credential. It is nil when the consumer reports none, for an
  issuer input and when the bind did not negotiate the feature, and it is a statement, not a grant. Every
  implementation of `HostService`, test doubles included, stops satisfying the interface until it adds the
  parameter; a host which ignores the value behaves as before.

  ```go
  func (h *host) Get(ctx context.Context, sourceRef []byte, target []credential.Claim) (credential.Lease, error)
  func (h *host) Watch(ctx context.Context, sourceRef []byte, target []credential.Claim) (credential.Replacement, credential.ReplacementStream, error)
  ```

- `credential.SourceFor` is variadic: `SourceFor(ctx, slot string, opts ...SourceOption)`. Every call
  compiles unchanged. What breaks is a function value of the old type: assigning `credential.SourceFor` to a
  variable, field or parameter of type `func(context.Context, string) (credential.Source, error)`. Wrap it,
  `func(ctx context.Context, slot string) (credential.Source, error) { return credential.SourceFor(ctx, slot) }`,
  or change the type.

Adding fields to `Issuer`, `IssuerDeclaration`, `IssueRequest`, `IssuedLease` and `credentialtest.Attempt`
also breaks unkeyed struct literals of them; name the fields. Everything else is additive.

A plugin built on `v0.30.0` which declares an issuer named `stored` is refused by a host built on `v0.31.0`
(`DataLoss` at `Declarations`): rename the issuer before the host adopts this release.

`credentialtest.Mount` offers every extension by default. `WithoutFeatures` withholds some of them; naming
all five mounts a host which offers none, to test a plugin against an older host. It also gains
`Harness.ReportedTargets`, `PinTarget`, `Audience` and `Attempt.Parameters`.

### v0.20.0 coordinated resource release

The `v0.20.0` tag targets Omniview `v0.36.0` and rebuilt resource plugins,
including Kubernetes `v0.21.0`. Resource wire `3` and host callback broker `2`
are a breaking cohort; utility wire `2` and process protocol `1` are unchanged.
Migrate schema-bearing representations and bulk editor-schema lists to
`Representation{ID, Revision}` and targeted `SchemaResolver` requests. Catalog
refresh is explicit; optional schemas do not own support revisions or source
lifetimes. Ongoing source fences retain the selected operational contract and
the originally admitted native binding epoch.

Keep current streaming-action descriptor resolution and action, lifecycle,
source, admission, and stream telemetry when rebuilding. Repeat matched
allocation and end-to-end measurements on the integrated cohort; historical
profile receipts do not verify this release.

Preserve the root `google.golang.org/grpc` replacement in every consuming module
until stock gRPC supplies the required scoped receive controls. The existing
`v0.14.4` retraction remains in force. Publication and coordinated acceptance
must complete before this source becomes a release receipt.

The workspace-isolation release is `v0.6.0`: it removes the standalone `.devinfo`
APIs and requires rebuilding plugins against this SDK. It must not reuse the
already published `v0.5.0`, `v0.5.1`, or `v0.5.2` tags. The added exec sequence and optional
settings-sensitivity fields preserve their protobuf field numbers and wire
compatibility. Their generated Go files are committed alongside the schemas;
regenerate them with `make proto` only when changing those schemas. The module's
release tag is independent of `sdk.CurrentProtocolVersion`, which remains `1`;
these additive fields and the host-owned isolation metadata do not require a
handshake/lifecycle protocol bump.

## License

The plugin SDK is licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE).

This applies from the first version tagged with this license. Versions released before it, `v0.86.1` and earlier,
remain under the GNU Affero General Public License, version 3 (AGPL-3.0); the `LICENSE` file in each of those tags
applies to it.

Third-party material in this repository keeps its own license: see the
[notices of the theme preview gallery](pkg/theme/cli/internal/preview/assets/gallery-licenses.txt), which
`ov theme preview --licenses` also prints, and the
[license of the VS Code theme fixtures](pkg/theme/cli/testdata/vscode/LICENSE.vscode). Go module dependencies are
licensed by their own authors.
