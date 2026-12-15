package signals

// The window JSON is what the host sends a window for a frame: columnar, so that a window parses it once, with no
// object for a row. Frame.AppendJSON writes it and FromJSON reads it. A frame is one object on one line, with no
// space:
//
//	{"k":"series","v":[1,0],"r":10000,"f":[<field>,…],"m":{<meta>}}
//
// k is the kind and v the type version as [major,minor]. r is the number of rows, so that a reader allocates each
// column once, and f is the fields in the order of the kind. A field is
//
//	{"n":"time","t":"time","g":[from,step]}
//	{"n":"cpu_usage","h":"CPU usage","t":"number","u":"cores","l":[["pod","api-1"]],"v":[0.25,null,0.5]}
//
// n is the name, h the display name when there is one, t the type, u the unit of a number or an int and l the labels as
// [key,value] pairs. The column follows, and it is one of three:
//
//   - g is a time field on a grid: [from,step] in microseconds, and nothing for a row. The time of row i is
//     from+i*step.
//   - d is a time field that is not on a grid: one entry for each row, and an entry is the step from the time of the
//     row that had a value before it (the first is the time itself, from 0), or null for a row that has none. Steps
//     are a few digits where a time is 16.
//   - v is the values of every other type, one for each row, and null for a row that has none: a number as the shortest
//     text that parses back to it, an int as a whole number, a string as a JSON string, a bool as true or false, and an
//     enum, a subject or a source as its code or its number. A severity is its rank, and the words of every code are in
//     the vocabulary that the kit generates from the SDK's lists.
//
// A string is the bytes of the value, so that a log line costs what it has. The encoder replaces bytes that are not
// UTF-8 with U+FFFD, one for each byte, and adds the cause utf8 to the frame's truncation, and it escapes the quote,
// the backslash and the characters below U+0020, and nothing else: not <, > or &, and not U+2028. A time and an int
// are within MaxSafeInt, so a JavaScript number holds each exactly, and a number is finite: a value that is not is an
// error of the encoder and never a string.
//
// The meta holds what the frame says of itself, in camelCase, and a member that has its zero value is left out:
//
//	"m":{"status":"ok","message":"…","source":{"pluginId":…,"connectionId":…,"providerId":…,"datasourceUid":…,
//	"datasourceKind":…,"native":true},"subjects":[{"n":0,"pluginId":"kubernetes","route":{"connection":"prod"},
//	"reference":{"address":{"provider":…,"authority":…,"type":…,"scope":[{"dimension":…,"value":…}],"id":…},
//	"incarnation":…},"part":{"kind":…,"name":…},"addressKey":…}],"sources":[{"n":0,"id":…,"subject":0,
//	"labels":[[key,value]],"timesAreSource":true}],"window":{"from":…,"to":…,"step":…},"observedAt":…,
//	"identityScope":"incarnation","seq":3,"truncated":{"truncated":true,"causes":["rows","utf8"]}}
//
// The words of the kind, the status, the identity scope, the causes and the type of a field are the words of their
// vocabularies. A subject has the names that the graph gives a resource, and the reference and the part are left out
// of a subject that names a connection alone.
//
// The decoder is strict. It refuses a member that a frame does not have or that comes twice, a column of another length
// than the rows, a code that a column cannot hold, a number that is not written as JSON writes it and text after the
// frame. It reads what the encoder writes, in any order of members, except that the kind and the rows come before the
// fields. It leaves to Validate every rule of the contract.

// The members of a frame and of a field.
const (
	jsonKind    = "k"
	jsonVersion = "v"
	jsonRows    = "r"
	jsonFields  = "f"
	jsonMeta    = "m"

	jsonName    = "n"
	jsonDisplay = "h"
	jsonType    = "t"
	jsonUnit    = "u"
	jsonLabels  = "l"
	jsonGrid    = "g"
	jsonDeltas  = "d"
	jsonValues  = "v"
)

// The members of the meta, and of the objects in it.
const (
	metaStatus        = "status"
	metaMessage       = "message"
	metaSource        = "source"
	metaSubjects      = "subjects"
	metaSources       = "sources"
	metaWindow        = "window"
	metaObservedAt    = "observedAt"
	metaIdentityScope = "identityScope"
	metaSeq           = "seq"
	metaTruncated     = "truncated"

	metaPluginID       = "pluginId"
	metaConnectionID   = "connectionId"
	metaProviderID     = "providerId"
	metaDatasourceUID  = "datasourceUid"
	metaDatasourceKind = "datasourceKind"
	metaNative         = "native"

	metaFrom = "from"
	metaTo   = "to"
	metaStep = "step"

	metaCauses = "causes"

	metaN          = "n"
	metaRoute      = "route"
	metaConnection = "connection"
	metaReference  = "reference"
	metaAddress    = "address"
	metaProvider   = "provider"
	metaAuthority  = "authority"
	metaType       = "type"
	metaScope      = "scope"
	metaDimension  = "dimension"
	metaValue      = "value"
	metaID         = "id"
	metaIncarnate  = "incarnation"
	metaPart       = "part"
	metaKind       = "kind"
	metaName       = "name"
	metaAddressKey = "addressKey"

	metaSubject        = "subject"
	metaLabels         = "labels"
	metaTimesAreSource = "timesAreSource"
)
