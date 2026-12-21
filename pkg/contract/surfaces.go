package contract

import "strconv"

// The majors of the wire surfaces of the SDK. The package that puts a version on a wire reads its constant here; no
// package declares a number of its own. A surface that no package carries as a number (a file format, a list of names)
// has its major here too, and the code that states it is named in the comment.
const (
	// HandshakeProtocol is the go-plugin process protocol: the key of the versioned plugin map and the protocol of
	// the handshake. pkg/sdk declares CurrentProtocolVersion with the same value, and a test holds the two equal.
	HandshakeProtocol = 1
	// RPCMetaProtocol is the value of the gRPC metadata header that carries the plugin context format, which is
	// independent of the process protocol. The header key stays in internal/rpcmeta.
	RPCMetaProtocol = "2"
	// ResourceWire is the resource transport contract, not a catalog revision.
	ResourceWire uint32 = 5
	// HostConnectionsWire is the host callback broker.
	HostConnectionsWire uint32 = 2
	// HostGraphWire is the host graph read surface (sdk/graph-queries).
	HostGraphWire uint32 = 1
	// ExecSessionWire is the resource-aware exec session wire.
	ExecSessionWire uint32 = 2
	// LogsSessionWire is the resource-aware log session wire.
	LogsSessionWire uint32 = 2
	// MetricSessionWire is the resource-aware metric wire.
	MetricSessionWire uint32 = 2
	// NetworkerSessionWire is the resource-aware port-forward wire.
	NetworkerSessionWire = 2
	// MetricFiniteWire is the finite-resource metric wire.
	MetricFiniteWire = 2
	// CredentialWire is the exact credential transport cohort.
	CredentialWire uint32 = 1
	// ActivityWire is the activity reporting wire.
	ActivityWire uint32 = 1
	// DiagnosticsSchema is the newest payload schema of plugin diagnostics. pkg/diagnostics declares SchemaVersion
	// with the same value, and a test holds the two equal. The schema-1 constants stay there until the change that
	// removes schema 1.
	DiagnosticsSchema = 2
	// CatalogAdmissionFrame is the version byte of the catalog admission frame.
	CatalogAdmissionFrame = 1
	// SignalsFrameMajor is the major number of the type version of the signals frame; a reader refuses another.
	SignalsFrameMajor = 1
	// SignalsFrameMinor is the minor number of the type version of the signals frame.
	SignalsFrameMinor = 0
)

// The majors of surfaces whose number no package carries on a wire today. This table is where each is first written,
// and the test of this package reads the code that states it, where there is one.
const (
	// PluginInfoMajor is the GetInfo answer of the lifecycle service.
	PluginInfoMajor = 1
	// LinkMajor is the link kinds and declarations of pkg/link. Its package comment names the surface, and a test
	// reads that name.
	LinkMajor = 2
	// ThemeMajor is the theme family contract. It is written in pkg/theme's vocabulary file, and a test reads it
	// through theme.CurrentFormat.
	ThemeMajor = 3
	// CapabilitiesMajor is the list of capability names of pkg/types/capability.
	CapabilitiesMajor = 1
	// ManifestMajor is plugin.yaml: its keys and rules, as schema/plugin/v1.json states them.
	ManifestMajor = 1
	// LogsV1Major is the first log service, behind the capability log.
	LogsV1Major = 1
	// LogsV2Major is the log service of pkg/v2/logs, behind the capability log.v2.
	LogsV2Major = 2
	// SettingsMajor is the settings service.
	SettingsMajor = 1
)

// The kinds and directions of a surface, as schema/contract/index/v1.json spells them.
const (
	KindSchema   = "schema"
	KindProto    = "proto"
	KindWireJSON = "wire-json"
	KindHeader   = "header"
	KindFrame    = "frame"
	KindTraits   = "traits"
	KindEnum     = "enum"
	KindProtocol = "protocol"

	// Provided is a surface that the SDK or host supplies and a plugin consumes.
	Provided = "provided"
	// Produced is a surface that a plugin supplies and the host consumes.
	Produced = "produced"
	// Both is a surface that each side supplies a part of.
	Both = "both"
)

// Surface is one wire contract of the SDK.
type Surface struct {
	// ID is owner/name@major.
	ID string
	// Native is the constant of this package that holds the major, or the name of the code that states it.
	Native string
	// Kind is one or more of the Kind constants.
	Kind []string
	// Direction is Provided, Produced or Both.
	Direction string
}

// Surfaces returns every surface of the SDK, in table order. Each call returns a new slice. The id of each is built
// from the constant of its major, so the two cannot differ.
func Surfaces() []Surface {
	return []Surface{
		surface("sdk/handshake", HandshakeProtocol, "HandshakeProtocol", Both, KindProtocol),
		{ID: "sdk/rpcmeta@" + RPCMetaProtocol, Native: "RPCMetaProtocol", Kind: []string{KindHeader}, Direction: Provided},
		surface("sdk/plugin-info", PluginInfoMajor, "PluginInfoMajor", Produced, KindProto),
		surface("sdk/resource", ResourceWire, "ResourceWire", Both, KindProto, KindWireJSON, KindTraits),
		surface("sdk/hostconnections", HostConnectionsWire, "HostConnectionsWire", Provided, KindProto),
		surface("sdk/exec-session", ExecSessionWire, "ExecSessionWire", Both, KindProto),
		surface("sdk/logs-session", LogsSessionWire, "LogsSessionWire", Both, KindProto),
		surface("sdk/metric-session", MetricSessionWire, "MetricSessionWire", Both, KindProto),
		surface("sdk/networker-session", NetworkerSessionWire, "NetworkerSessionWire", Both, KindProto),
		surface("sdk/metric-finite", MetricFiniteWire, "MetricFiniteWire", Both, KindProto, KindWireJSON),
		surface("sdk/credential", CredentialWire, "CredentialWire", Both, KindProto, KindTraits),
		surface("sdk/activity", ActivityWire, "ActivityWire", Provided, KindProto),
		surface("sdk/diagnostics", DiagnosticsSchema, "DiagnosticsSchema", Produced, KindProto, KindWireJSON),
		surface("sdk/catalog-admission", CatalogAdmissionFrame, "CatalogAdmissionFrame", Produced, KindFrame),
		surface("sdk/graph-queries", HostGraphWire, "HostGraphWire", Provided, KindProto),
		surface("sdk/signals", SignalsFrameMajor, "SignalsFrameMajor", Both, KindProto, KindFrame),
		surface("sdk/link", LinkMajor, "LinkMajor", Both, KindEnum, KindSchema),
		surface("sdk/theme", ThemeMajor, "ThemeMajor", Produced, KindSchema),
		surface("sdk/capabilities", CapabilitiesMajor, "CapabilitiesMajor", Produced, KindEnum),
		surface("sdk/manifest", ManifestMajor, "ManifestMajor", Produced, KindSchema),
		surface("sdk/logs", LogsV1Major, "LogsV1Major", Both, KindProto),
		surface("sdk/logs", LogsV2Major, "LogsV2Major", Both, KindProto),
		surface("sdk/settings", SettingsMajor, "SettingsMajor", Both, KindProto),
	}
}

// surface writes the row of a surface whose major is a number.
func surface[M ~int | ~uint32](name string, major M, native, direction string, kind ...string) Surface {
	id := name + "@" + strconv.FormatUint(uint64(major), 10)
	return Surface{ID: id, Native: native, Kind: kind, Direction: direction}
}
