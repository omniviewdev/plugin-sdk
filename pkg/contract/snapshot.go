package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// IndexFormat is the format name of a contract index, as schema/contract/index/v1.json spells it.
const IndexFormat = "omniview.contract-index/v1"

// IndexOwnerSDK is the owner of an index that this module writes.
const IndexOwnerSDK = "sdk"

// MaxIndexBytes bounds an index, and a facts file, before it is decoded. The committed index stays well below it.
const MaxIndexBytes = 256 << 10

// MaxSnapshotBytes bounds one snapshot file before it is decoded. A snapshot holds every item of its surface, the
// detail that an index leaves out among them, so it may be larger than an index.
const MaxSnapshotBytes = 1 << 20

// Item is one thing a surface provides: a capability name, a trait, a manifest key.
type Item struct {
	// Key is a kind prefix and a name, such as capability:resource or trait:watchBookmarks.
	Key string `json:"key"`
	// Since is the revision of the surface that introduced the item.
	Since int `json:"since"`
}

// Snapshot is one surface as the code states it: the row of the table and the items it provides. The index is a list
// of snapshots, and each snapshot is also committed as a file of its own.
type Snapshot struct {
	// ID is owner/name@major.
	ID string `json:"id"`
	// Native is the constant of the table that holds the major, or the name of the code that states it.
	Native string `json:"native"`
	// Revision counts, per major, the regenerations that added items. It starts at 0.
	Revision int `json:"revision"`
	// Kind is one or more of the Kind constants.
	Kind []string `json:"kind"`
	// Direction is Provided, Produced or Both.
	Direction string `json:"direction"`
	// Digest is ItemsDigest of the whole item set of the surface, detail included. The index holds the structural items
	// only, so its digest is what lets two indexes tell that the detail changed. A snapshot file holds every item, and
	// its digest is of its own items.
	Digest string `json:"digest,omitempty"`
	// Items are sorted by key.
	Items []Item `json:"items"`
}

// digestPrefix starts a digest; the rest is the lower-case hex of a SHA-256.
const (
	digestPrefix = "sha256:"
	decimal      = 10
)

// ItemsDigest is the digest of an item set, which is in ascending key order: SHA-256 over each item's key length, key
// and revision, one per line, so two sets have one digest only when they are the same set with the same revisions.
func ItemsDigest(items []Item) string {
	hash := sha256.New()
	var line []byte
	for _, item := range items {
		line = strconv.AppendInt(line[:0], int64(len(item.Key)), decimal)
		line = append(line, ':')
		line = append(line, item.Key...)
		line = append(line, ' ')
		line = strconv.AppendInt(line, int64(item.Since), decimal)
		line = append(line, '\n')
		hash.Write(line)
	}
	return digestPrefix + hex.EncodeToString(hash.Sum(nil))
}

// validDigest reports whether text has the form of a digest.
func validDigest(text string) bool {
	hexDigits, found := strings.CutPrefix(text, digestPrefix)
	return found && len(hexDigits) == 2*sha256.Size && strings.Trim(hexDigits, "0123456789abcdef") == ""
}

// Build says what an index describes.
type Build struct {
	// Owner is IndexOwnerSDK for the index of this module.
	Owner string `json:"owner"`
	// Version is the release the index describes, or "dev" for the tree. A release stamps it when it publishes.
	Version string `json:"version"`
	// Commit is stamped at build time. The committed index holds none, because a commit cannot hold its own hash.
	Commit string `json:"commit,omitempty"`
}

// Index is the contract index: every surface one build offers, with its revision and items.
type Index struct {
	Format   string     `json:"format"`
	Build    Build      `json:"build"`
	Surfaces []Snapshot `json:"surfaces"`
}

// NegotiatedKind is the kind of an item that marks another: negotiated:trait:<name> says that the trait is announced
// before it is stated, so a plugin that names it still loads against a build that lacks it. The marker is data of the
// index, written by the generator from the code that knows; a checker reads it and never infers it from the prefix of
// a key. A capability is never marked.
const NegotiatedKind = "negotiated"

// NegotiatedKey is the key of the item that marks key as negotiated.
func NegotiatedKey(key string) string { return NegotiatedKind + ":" + key }

// IsDetail reports whether an item key is detail: held by the snapshot file of its surface and not by the index. The
// detail kinds are field, value, reserved, prop and member: the number, label and type of a field, an enum value, a
// reservation, a JSON property and a member of an exported type (a host's surfaces have members; none of the SDK's
// does). The index holds the structure around them, which is what a check against a build asks about, so it stays under
// MaxIndexBytes as the protos and the types grow. A detail that changes still moves the revision of its surface, which
// the index holds.
func IsDetail(key string) bool {
	kind, _, _ := strings.Cut(key, ":")
	switch kind {
	case "field", "value", "reserved", "prop", "member":
		return strings.Contains(key, ":")
	}
	return false
}

// SnapshotFile is the file name of the snapshot of a surface: its id with the slash written as two underscores, and
// .json. An id and a file name are one to one, since an id holds no underscore.
func SnapshotFile(id string) string {
	return strings.Replace(id, "/", "__", 1) + ".json"
}

// MarshalSnapshot writes a snapshot as the committed file holds it: two-space indentation, no escaped markup, a final
// newline, items as they are (the caller sorts them), and a list that is empty written as [] and never null.
func MarshalSnapshot(snapshot Snapshot) ([]byte, error) {
	if snapshot.Items == nil {
		snapshot.Items = []Item{}
	}
	if snapshot.Kind == nil {
		snapshot.Kind = []string{}
	}
	return marshal(snapshot)
}

// MarshalIndex writes an index as the committed file holds it, with the rules of MarshalSnapshot for each surface.
func MarshalIndex(index Index) ([]byte, error) {
	surfaces := make([]Snapshot, len(index.Surfaces))
	for i, surface := range index.Surfaces {
		if surface.Items == nil {
			surface.Items = []Item{}
		}
		if surface.Kind == nil {
			surface.Kind = []string{}
		}
		surfaces[i] = surface
	}
	index.Surfaces = surfaces
	return marshal(index)
}

func marshal(value any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ErrIndexTooLarge reports a document above its limit: MaxSnapshotBytes for a snapshot, MaxIndexBytes for an index
// and a facts file.
var ErrIndexTooLarge = errors.New("contract: the document is larger than its limit")

// ParseSnapshot reads one snapshot file. It refuses a document above MaxSnapshotBytes before decoding it, more than
// MaxItems items or more kinds than the format allows, a key it does not know, and a second JSON value.
func ParseSnapshot(data []byte) (Snapshot, error) {
	var snapshot Snapshot
	if err := decodeStrict(data, &snapshot, MaxSnapshotBytes); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

// ParseIndex reads an index. It refuses a document above MaxIndexBytes before decoding it, a key it does not know, a
// second JSON value and a format other than IndexFormat.
func ParseIndex(data []byte) (Index, error) {
	var index Index
	if err := decodeStrict(data, &index, MaxIndexBytes); err != nil {
		return Index{}, err
	}
	if index.Format != IndexFormat {
		return Index{}, fmt.Errorf("contract: the index format is not %s", IndexFormat)
	}
	return index, nil
}

// decodeStrict decodes one document of at most limit bytes into a pointer to a struct. encoding/json matches a member
// in any case, keeps the last of two equal members and stops after the first value, so the document is checked first:
// every object member has exactly the name of a field, once, and one value is followed by the end of the input.
// Messages name no member and no value of the document.
func decodeStrict(data []byte, into any, limit int) error {
	if len(data) > limit {
		return ErrIndexTooLarge
	}
	walker := json.NewDecoder(bytes.NewReader(data))
	factItems := MaxFactItems
	if err := walkExact(walker, reflect.TypeOf(into).Elem(), 0, unbounded(), &factItems); err != nil {
		return err
	}
	if _, err := walker.Token(); !errors.Is(err, io.EOF) {
		return errors.New("contract: the document holds more than one value")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return ErrUnreadable // The decoder's message can quote a byte of the input.
	}
	return nil
}

// maxDepth bounds the nesting that the walk follows, whatever the document nests.
const maxDepth = 16

// walkExact consumes one value of the decoder, which is to have the shape of t. A list may hold at most *room
// elements, which each element takes one of; factItems is the room that the item lists of all the uses of facts share.
func walkExact(decoder *json.Decoder, t reflect.Type, depth int, room, factItems *int) error {
	if depth > maxDepth {
		return errors.New("contract: the document nests too deeply")
	}
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	token, err := decoder.Token()
	if err != nil || token == nil { // The format has no null: an omitted member and a null one must not read alike.
		return ErrUnreadable
	}
	delim, isDelim := token.(json.Delim)
	if !isDelim {
		return nil
	}
	switch delim {
	case '{':
		return walkObject(decoder, t, depth, factItems)
	case '[':
		var element reflect.Type
		if t != nil && t.Kind() == reflect.Slice {
			element = t.Elem()
		}
		for decoder.More() {
			if *room == 0 {
				return invalid("a list is longer than the format allows")
			}
			*room--
			if err = walkExact(decoder, element, depth+1, unbounded(), factItems); err != nil {
				return err
			}
		}
	default:
		return ErrUnreadable
	}
	if _, err = decoder.Token(); err != nil {
		return ErrUnreadable // The decoder's message quotes the input.
	}
	return nil
}

// unbounded is the room of a list that only the bytes of its document bound.
func unbounded() *int {
	room := math.MaxInt
	return &room
}

// listBound is the room of the list of a member. A document may be long enough to hold more elements than its format
// allows, so these lists are bounded here, before anything is decoded into them: the two lists of a snapshot, a file or
// a row of an index; the lists of facts and UI facts, with one room, factItems, for the items of all their uses. The
// other lists are bounded by the bytes of their document.
func listBound(t reflect.Type, member string, factItems *int) *int {
	room := math.MaxInt
	switch t {
	case reflect.TypeFor[Snapshot]():
		switch member {
		case "kind":
			room = maxKinds
		case "items":
			room = MaxItems
		}
	case reflect.TypeFor[Facts](), reflect.TypeFor[UIFacts]():
		switch member {
		case "uses", "offers":
			room = MaxSurfaces
		case "binaries":
			room = maxBinaries
		case "files":
			room = MaxUIFiles
		}
	case reflect.TypeFor[Describe]():
		if member == "capabilities" {
			room = maxDescribedCapabilities
		}
	case reflect.TypeFor[DescribeTraits]():
		room = maxDescribedTraits
	case reflect.TypeFor[Use]():
		if member == "items" {
			return factItems
		}
	}
	return &room
}

// walkObject consumes the members of an object up to its closing brace. A struct names the members it allows; a type
// that is not a struct allows none, and the decode that follows reports the mismatch.
func walkObject(decoder *json.Decoder, t reflect.Type, depth int, factItems *int) error {
	fields := map[string]reflect.Type{}
	required := map[string]bool{}
	if t != nil && t.Kind() == reflect.Struct {
		for i := range t.NumField() {
			name, options, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
			fields[name] = t.Field(i).Type
			required[name] = !strings.Contains(options, "omitempty")
		}
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return ErrUnreadable
		}
		name, _ := token.(string)
		field, known := fields[name]
		switch {
		case !known:
			return errors.New("contract: a member is not one the format names, or is not spelled as it is")
		case seen[name]:
			return errors.New("contract: a member is there twice")
		}
		seen[name] = true
		if err = walkExact(decoder, field, depth+1, listBound(t, name, factItems), factItems); err != nil {
			return err
		}
	}
	if _, err := decoder.Token(); err != nil {
		return ErrUnreadable
	}
	for name, mustHave := range required {
		if mustHave && !seen[name] {
			return ErrUnreadable // A member the format requires is missing.
		}
	}
	return nil
}
