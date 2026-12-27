package link

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Bounds of the declarations and of the keys they read. The bounds of a value and of the keys of a record are the
// history's: a record carries at most MaxKeysPerResource keys of at most MaxKeyValueBytes bytes each.
const (
	// MaxKeyFieldsPerType is the most keys one resource type declares.
	MaxKeyFieldsPerType = 16
	// MaxKeysPerResource is the most keys, held and referred to together, that one record carries.
	MaxKeysPerResource = 32
	// MaxKeyValueBytes is the longest value of a key, in bytes. It is longer than a name: a value is an
	// identifier, such as an ARN.
	MaxKeyValueBytes = 2048
	// MaxConnectionKeys is the most keys one connection declares.
	MaxConnectionKeys = 16
	// MaxSPKIBundleBytes is the largest PEM bundle [SPKIDigests] accepts (1 MiB).
	MaxSPKIBundleBytes = 1 << 20
	// MaxKindSpecs is the most kinds one plugin adds.
	MaxKindSpecs = 32
	// MaxKindNameBytes is the longest name of a kind.
	MaxKindNameBytes = 64
	// MaxRelationshipBytes is the longest relationship of a reference: the longest name of a relationship of the
	// vocabulary.
	MaxRelationshipBytes = 64
	// MaxPathBytes is the longest path of a declaration.
	MaxPathBytes = 256
	// MaxConditionValues is the most texts that one condition of a key field lists.
	MaxConditionValues = 8
	// MaxConditionValueBytes is the longest text of a condition.
	MaxConditionValueBytes = 64
)

// ErrInvalid is wrapped by every error that a declaration, a kind or a key is refused with.
var ErrInvalid = errors.New("invalid link declaration")

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Cardinality says how many resources may hold one value of a kind.
type Cardinality string

// The cardinalities.
const (
	// Exclusive says that a value names one real thing: two resources that hold the same value of the kind are that
	// thing seen twice.
	Exclusive Cardinality = "exclusive"
	// Shared says that many resources may hold a value of the kind, so that holding the same one says nothing of them,
	// and a value joins only a resource that refers to it to the resources that hold it.
	Shared Cardinality = "shared"
)

// Valid reports whether the text is a cardinality.
func (c Cardinality) Valid() bool { return c == Exclusive || c == Shared }

// Strength says how sure a link is that the keys of a kind make.
type Strength string

// The strengths.
const (
	// Strong says that the value is an identifier that one thing holds.
	Strong Strength = "strong"
	// Weak says that the value is evidence and not proof, as a shared address is: a view says "probably", and a check
	// that needs certainty leaves the link out.
	Weak Strength = "weak"
)

// Valid reports whether the text is a strength.
func (s Strength) Valid() bool { return s == Strong || s == Weak }

// The names of the core kinds.
const (
	KindAWSARN            = "aws.arn"
	KindAWSAccount        = "aws.account"
	KindAWSEC2Instance    = "aws.ec2.instance"
	KindAWSEBSVolume      = "aws.ebs.volume"
	KindAWSEFSFileSystem  = "aws.efs.filesystem"
	KindAWSEFSAccessPoint = "aws.efs.accesspoint"
	KindAWSVPCID          = "aws.vpc.id"
	KindAWSELBDNS         = "aws.elb.dns"
	KindAWSProfile        = "aws.profile"
	KindCephFSID          = "ceph.fsid"
	KindCephHost          = "ceph.host"
	KindCephPool          = "ceph.pool"
	KindCephRBDImage      = "ceph.rbd.image"
	KindK8sCluster        = "k8s.cluster"
	KindDNSName           = "dns.name"
	KindIPAddress         = "ip.address"
	KindHTTPOrigin        = "http.origin"
	KindX509SPKI          = "x509.spki"
	KindOCIRepository     = "oci.repository"
	KindOCIDigest         = "oci.digest"
	KindGitCommit         = "git.commit"
	KindGitRepository     = "git.repository"
)

// Kind says what a value is and how to compare it. The zero Kind accepts nothing.
type Kind struct {
	// Name is the name of the kind: "aws.arn", or "<plugin>.<name>" for a kind a plugin adds.
	Name        string
	Cardinality Cardinality
	Strength    Strength
	// Sensitive says that the values of the kind are stored as a keyed hash, matched and never returned. Only a core
	// kind or a kind the host declares is sensitive.
	Sensitive bool

	normalize func(string) (string, bool)
	// loose says that the normalizer accepts free text, so that a word a person typed says nothing of the kind.
	loose bool
}

// Normalize writes a value as every holder of the kind writes it, so that two spellings of one value are one: it
// reports false for a value that is not of the kind, and for one longer than MaxKeyValueBytes. Normalizing a
// normalized value changes nothing.
func (k Kind) Normalize(value string) (string, bool) {
	if k.normalize == nil || len(value) > MaxKeyValueBytes {
		return "", false
	}
	out, ok := k.normalize(value)
	if !ok || out == "" || len(out) > MaxKeyValueBytes {
		return "", false
	}
	return out, true
}

// Table is the kinds a reader of keys knows: the core kinds, and the kinds that plugins and the host declared. It is
// never changed after it is made, and safe for concurrent use.
type Table struct {
	kinds []Kind
}

// Core returns the table of the core kinds, which is shared and never changes.
func Core() *Table { return &coreTable }

// Lookup returns the kind of the name.
func (t *Table) Lookup(name string) (Kind, bool) {
	i, found := slices.BinarySearchFunc(
		t.kinds,
		name,
		func(k Kind, name string) int { return strings.Compare(k.Name, name) },
	)
	if !found {
		return Kind{}, false
	}
	return t.kinds[i], true
}

// Kinds returns the kinds of the table in the order of their names.
func (t *Table) Kinds() []Kind { return slices.Clone(t.kinds) }

// With returns a table of the kinds of t and the given kinds. It refuses a kind that has no name or no normalizer
// (make a kind with [NewKind]) and a name that the table already has: a kind is declared once, and nothing redeclares
// a core kind.
func (t *Table) With(kinds ...Kind) (*Table, error) {
	merged := slices.Clone(t.kinds)
	for _, kind := range kinds {
		if kind.Name == "" || kind.normalize == nil || !kind.Cardinality.Valid() || !kind.Strength.Valid() {
			return nil, invalidf("a kind needs a name, a cardinality, a strength and a form: make it with NewKind")
		}
		i, found := slices.BinarySearchFunc(
			merged,
			kind.Name,
			func(k Kind, name string) int { return strings.Compare(k.Name, name) },
		)
		if found {
			return nil, invalidf("the kind %q is declared twice", kind.Name)
		}
		merged = slices.Insert(merged, i, kind)
	}
	return &Table{kinds: merged}, nil
}

// ParseIdentifier returns the keys that a text a person typed could be, one for each kind that accepts it, in the
// order of the names of the kinds, each with the value as the kind writes it. A kind that accepts any text says nothing
// of a word, so it is not asked. It returns nothing for a text that is none of the kinds, and a caller then finds by
// name. The keys hold, and refer to nothing. A text in a form that a body carries finds what it names: the provider ID
// of a node finds its instance, and the handle of a volume of EFS finds its file system and its access point.
func ParseIdentifier(text string) []Key { return Core().ParseIdentifier(text) }

// ParseIdentifier is [ParseIdentifier] over the kinds of t, which may be more than the core kinds.
func (t *Table) ParseIdentifier(text string) []Key {
	var keys []Key
	for i := range t.kinds {
		if t.kinds[i].loose {
			continue
		}
		if value, ok := t.kinds[i].Normalize(text); ok {
			keys = append(keys, Key{Kind: t.kinds[i].Name, Value: value, Relationship: ""})
		}
	}
	return keys
}

// Key is a value that a resource holds or refers to, as the history joins it: the same three members as the keys of its
// store. A resource holds a key when the value identifies it, and refers to one, under a relationship, when it names
// another thing.
type Key struct {
	// Kind is the name of the kind of the value.
	Kind string `json:"kind"`
	// Value is the value, as the normalizer of the kind writes it.
	Value string `json:"value"`
	// Relationship is empty for a key the resource holds, and for a reference the relationship it has: the link that
	// the reference makes has it.
	Relationship string `json:"relationship"`
}

// Refers reports whether the key is a reference, and not a value the resource holds.
func (k Key) Refers() bool { return k.Relationship != "" }

// PairRule is a rule that the SDK itself names: it links two resources only where both kinds match, as one key of a
// shared kind cannot say it alone. The two kinds are shared and strong. A pair rule makes one link per pair of
// resources, not one per combination of values. The link reports the least shared value of Kind and the least
// shared value of With, each in byte order.
type PairRule struct {
	// Kind and With are the two kinds that must both match.
	Kind, With string
	// Relationship is the relationship of the link, which is symmetric.
	Relationship string
	Strength     Strength
}

// RelationshipSameResource is the relationship of a link that says two resources are one thing seen twice. It is the
// relationship of the vocabulary of the same name.
const RelationshipSameResource = "same_resource"

// PairRules returns the pair rules of the SDK: the public key of the certificate authority of a cluster and the origin
// of its API server, which both match, say that two resources are the same cluster.
func PairRules() []PairRule {
	return []PairRule{
		{Kind: KindX509SPKI, With: KindHTTPOrigin, Relationship: RelationshipSameResource, Strength: Strong},
	}
}
