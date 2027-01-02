package scan

// MaxKeys is the most names that one Keys holds. A field with a new name past it is not listed, so that a log that
// writes ids as names cannot fill the memory. A level, a time or a message is still taken from it.
const MaxKeys = 10_000

// KeyID stands for the name of a field in the records that share one Keys.
type KeyID uint32

// Keys holds the names of the fields that were seen, each once. It belongs to the scanners of one goroutine.
type Keys struct {
	ids   map[string]KeyID
	names []string
	roles []role
}

// NewKeys returns an empty Keys.
func NewKeys() *Keys {
	return &Keys{ids: map[string]KeyID{}, names: nil, roles: nil}
}

// Name returns the name that the line gave the field. A nested one is its path, such as http.status.
func (k *Keys) Name(id KeyID) string { return k.names[id] }

// Len returns how many names there are. Their ids are the numbers below it.
func (k *Keys) Len() int { return len(k.names) }

// Lookup returns the field with exactly this name. A search finds its fields here and nowhere else, so this is the
// place that will also know the names that formats share.
func (k *Keys) Lookup(name string) (KeyID, bool) {
	id, ok := k.ids[name]
	return id, ok
}

func (k *Keys) id(name []byte) (KeyID, bool) {
	if id, ok := k.ids[string(name)]; ok {
		return id, true
	}
	if len(k.names) >= MaxKeys {
		return 0, false
	}
	id := KeyID(len(k.names)) //nolint:gosec // At most MaxKeys.
	s := string(name)
	k.ids[s] = id
	k.names = append(k.names, s)
	k.roles = append(k.roles, roleOf(name))
	return id, true
}

// role is what a field says about its line.
type role uint8

const (
	roleNone role = iota
	roleLevel
	roleTime
	roleMessage
	// roleMaybeMessage is the message only where the line has no better one.
	roleMaybeMessage
)

// maxWord is the length of the longest name that has a role, such as severity_text. No word for a level is longer.
const maxWord = 13

// lowered writes a word of at most maxWord bytes in lower case into low, and returns it.
func lowered(low *[maxWord]byte, word []byte) []byte {
	for i, c := range word {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		low[i] = c
	}
	return low[:len(word)]
}

func roleOf(name []byte) role {
	if len(name) > maxWord {
		return roleNone
	}
	var low [maxWord]byte
	switch string(lowered(&low, name)) {
	case "level", "@level", "lvl", "severity", "loglevel", "log_level", "log.level", "levelname",
		"severitytext", "severity_text", "@l":
		return roleLevel
	case "time", "ts", "timestamp", "@timestamp", "datetime", "asctime", "t", "@t":
		return roleTime
	case "msg", "message", "@message", "@m", "short_message":
		return roleMessage
	case "log", "event", "body", "@mt":
		return roleMaybeMessage
	default:
		return roleNone
	}
}
