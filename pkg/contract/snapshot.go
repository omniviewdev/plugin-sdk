package contract

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// IndexFormat is the format name of a contract index, as schema/contract/index/v1.json spells it.
const IndexFormat = "omniview.contract-index/v1"

// IndexOwnerSDK is the owner of an index that this module writes.
const IndexOwnerSDK = "sdk"

// MaxIndexBytes bounds an index or a snapshot before it is decoded. The committed index stays well below it.
const MaxIndexBytes = 256 << 10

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
	// Items are sorted by key.
	Items []Item `json:"items"`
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

// ErrIndexTooLarge reports a document above MaxIndexBytes.
var ErrIndexTooLarge = errors.New("contract: the document is larger than the index limit")

// ParseSnapshot reads one snapshot file. It refuses a document above MaxIndexBytes before decoding it, a key it does
// not know, and a second JSON value.
func ParseSnapshot(data []byte) (Snapshot, error) {
	var snapshot Snapshot
	if err := decodeStrict(data, &snapshot); err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

// ParseIndex reads an index. It refuses a document above MaxIndexBytes before decoding it, a key it does not know, a
// second JSON value and a format other than IndexFormat.
func ParseIndex(data []byte) (Index, error) {
	var index Index
	if err := decodeStrict(data, &index); err != nil {
		return Index{}, err
	}
	if index.Format != IndexFormat {
		return Index{}, fmt.Errorf("contract: the index format is not %s", IndexFormat)
	}
	return index, nil
}

func decodeStrict(data []byte, into any) error {
	if len(data) > MaxIndexBytes {
		return ErrIndexTooLarge
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("contract: decode: %w", err)
	}
	if decoder.More() {
		return errors.New("contract: the document holds more than one value")
	}
	return nil
}
