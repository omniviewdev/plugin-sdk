package check_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// fingerprintGolden holds the exact bytes that a fingerprint hashes, the digest, and the exact bytes of a durable
// subject key, for a corpus of inputs. Another repository can read the same file to check its own implementation.
const fingerprintGolden = "testdata/fingerprint.json"

type goldenFingerprint struct {
	Name        string           `json:"name"`
	Plugin      string           `json:"plugin"`
	Check       string           `json:"check"`
	Major       int              `json:"major"`
	Subject     string           `json:"subject"`
	Part        *resourcev2.Part `json:"part"`
	Preimage    string           `json:"preimage"`
	Fingerprint string           `json:"fingerprint"`
}

type goldenAddress struct {
	Provider string                  `json:"provider"`
	Type     string                  `json:"type"`
	Scope    []resourcev2.ScopeEntry `json:"scope"`
	ID       string                  `json:"id"`
}

// address builds the address with its scope in the order the file lists it, which JSON decoding of a DurableAddress
// would not keep.
func (a goldenAddress) address() resourcev2.DurableAddress {
	return resourcev2.DurableAddress{Provider: a.Provider, Type: a.Type, Scope: slices.Clone(a.Scope), ID: a.ID}
}

type goldenSubject struct {
	Name        string                           `json:"name"`
	Plugin      string                           `json:"plugin"`
	Environment []resourcev2.EnvironmentIdentity `json:"environment"`
	Address     goldenAddress                    `json:"address"`
	OK          bool                             `json:"ok"`
	SameAs      string                           `json:"sameAs"`
	Key         string                           `json:"key"`
}

type goldenFile struct {
	Version        string              `json:"version"`
	SubjectVersion string              `json:"subjectVersion"`
	About          string              `json:"about"`
	Fingerprints   []goldenFingerprint `json:"fingerprints"`
	Subjects       []goldenSubject     `json:"subjects"`
	Invalid        []goldenSubject     `json:"invalid"`
}

func loadGolden(t *testing.T) goldenFile {
	t.Helper()
	data, err := os.ReadFile(fingerprintGolden)
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var golden goldenFile
	require.NoError(t, decoder.Decode(&golden))
	require.NotEmpty(t, golden.Fingerprints)
	require.NotEmpty(t, golden.Subjects)
	require.NotEmpty(t, golden.Invalid)
	return golden
}

func TestFingerprintIsTheExactDigestOfTheGoldenFile(t *testing.T) {
	golden := loadGolden(t)
	require.Equal(t, "omniview.finding.v1", check.FingerprintVersion)
	require.Equal(t, check.FingerprintVersion, golden.Version)

	owners := make(map[string]string, len(golden.Fingerprints))
	for _, tc := range golden.Fingerprints {
		t.Run(tc.Name, func(t *testing.T) {
			got := check.Fingerprint(tc.Plugin, tc.Check, tc.Major, tc.Subject, tc.Part)
			require.Equal(t, tc.Fingerprint, got)
			require.Equal(t, got, check.Fingerprint(tc.Plugin, tc.Check, tc.Major, tc.Subject, tc.Part))
			require.Len(t, got, 64)
			require.Equal(t, strings.ToLower(got), got)

			// The file is consistent with itself: the digest is the SHA-256 of the bytes it lists.
			sum := sha256.Sum256([]byte(tc.Preimage))
			require.Equal(t, tc.Fingerprint, hex.EncodeToString(sum[:]))

			// Equal digests are one identity: no two inputs of the corpus share one.
			owner, taken := owners[got]
			require.False(t, taken, "the fingerprint is also the fingerprint of %q", owner)
			owners[got] = tc.Name
		})
	}
	require.Len(t, owners, len(golden.Fingerprints))
}

// TestFingerprintPreimageDecodesBackToTheInputs reads the bytes of the file as another implementation would: a tuple of
// six, led by the version, whose last element is the part or null.
func TestFingerprintPreimageDecodesBackToTheInputs(t *testing.T) {
	for _, tc := range loadGolden(t).Fingerprints {
		t.Run(tc.Name, func(t *testing.T) {
			var (
				version, plugin, checkID, subject string
				major                             int
				part                              *[2]string
			)
			tuple := [6]any{&version, &plugin, &checkID, &major, &subject, &part}
			require.NoError(t, json.Unmarshal([]byte(tc.Preimage), &tuple))
			require.Equal(t, check.FingerprintVersion, version)
			require.Equal(t, tc.Plugin, plugin)
			require.Equal(t, tc.Check, checkID)
			require.Equal(t, tc.Major, major)
			require.Equal(t, tc.Subject, subject)
			if tc.Part == nil {
				require.Nil(t, part)
				return
			}
			require.Equal(t, &[2]string{tc.Part.Kind, tc.Part.Name}, part)
		})
	}
}

type fingerprintInput struct {
	plugin, check string
	major         int
	subject       string
	part          *resourcev2.Part
}

func (in fingerprintInput) fingerprint() string {
	return check.Fingerprint(in.plugin, in.check, in.major, in.subject, in.part)
}

// Every input is part of the identity, and the text that one argument gives up is not found in the next.
func TestEveryInputOfAFingerprintMatters(t *testing.T) {
	base := fingerprintInput{
		plugin: "kubernetes", check: "kubernetes/pod.no-memory-limit", major: 1, subject: "subject",
		part: &resourcev2.Part{Kind: "container", Name: "app"},
	}
	for name, change := range map[string]func(*fingerprintInput){
		"plugin":       func(in *fingerprintInput) { in.plugin = "kubernete" },
		"check":        func(in *fingerprintInput) { in.check = "kubernetes/pod.no-memory-limi" },
		"major":        func(in *fingerprintInput) { in.major = 2 },
		"subject":      func(in *fingerprintInput) { in.subject = "subjec" },
		"no part":      func(in *fingerprintInput) { in.part = nil },
		"part kind":    func(in *fingerprintInput) { in.part = &resourcev2.Part{Kind: "init", Name: "app"} },
		"part name":    func(in *fingerprintInput) { in.part = &resourcev2.Part{Kind: "container", Name: "ap"} },
		"part swapped": func(in *fingerprintInput) { in.part = &resourcev2.Part{Kind: "app", Name: "container"} },
		"text moved between plugin and check": func(in *fingerprintInput) {
			in.plugin, in.check = "kubernetesk", "ubernetes/pod.no-memory-limit"
		},
		"text moved between kind and name": func(in *fingerprintInput) {
			in.part = &resourcev2.Part{Kind: "containera", Name: "pp"}
		},
	} {
		changed := base
		change(&changed)
		require.NotEqual(t, base.fingerprint(), changed.fingerprint(), "a change of the %s must change the fingerprint", name)
	}
}

func TestDurableSubjectKeyIsTheExactBytesOfTheGoldenFile(t *testing.T) {
	golden := loadGolden(t)
	require.Equal(t, "omniview.finding-subject.v1", check.DurableSubjectKeyVersion)
	require.Equal(t, check.DurableSubjectKeyVersion, golden.SubjectVersion)

	keyOf := make(map[string]string, len(golden.Subjects))
	ownerOf := make(map[string]string, len(golden.Subjects))
	for _, tc := range golden.Subjects {
		t.Run(tc.Name, func(t *testing.T) {
			key, ok, err := check.DurableSubjectKey(tc.Plugin, tc.Environment, tc.Address.address())
			require.NoError(t, err)
			require.Equal(t, tc.OK, ok)
			require.Equal(t, tc.Key, key)
			if !ok {
				return
			}

			again, _, err := check.DurableSubjectKey(tc.Plugin, tc.Environment, tc.Address.address())
			require.NoError(t, err)
			require.Equal(t, key, again)

			// Equal environments and addresses are one key, and every other subject has a key of its own.
			keyOf[tc.Name] = key
			if tc.SameAs != "" {
				require.Equal(t, keyOf[tc.SameAs], key, "the key must be the key of %q", tc.SameAs)
				return
			}
			owner, taken := ownerOf[key]
			require.False(t, taken, "the key is also the key of %q", owner)
			ownerOf[key] = tc.Name
		})
	}
}

// TestDurableSubjectKeyDecodesBackToItsParts reads a key as another implementation would: a tuple of four, led by the
// version, whose last element is the key of the address.
func TestDurableSubjectKeyDecodesBackToItsParts(t *testing.T) {
	for _, tc := range loadGolden(t).Subjects {
		if !tc.OK {
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			var (
				version, plugin, addressKey string
				pairs                       [][2]string
			)
			tuple := [4]any{&version, &plugin, &pairs, &addressKey}
			require.NoError(t, json.Unmarshal([]byte(tc.Key), &tuple))
			require.Equal(t, check.DurableSubjectKeyVersion, version)
			require.Equal(t, tc.Plugin, plugin)

			want, err := tc.Address.address().Key()
			require.NoError(t, err)
			require.Equal(t, want, addressKey)

			// The pairs are the strong fingerprints in the order the SDK gives them.
			var strong [][2]string
			for _, fingerprint := range resourcev2.StrongEnvironment(tc.Environment) {
				strong = append(strong, [2]string{fingerprint.Scheme, fingerprint.ID})
			}
			require.Equal(t, strong, pairs)
		})
	}
}

func TestDurableSubjectKeyRefusesAnAddressThatHasNoKey(t *testing.T) {
	golden := loadGolden(t)
	for _, tc := range golden.Invalid {
		t.Run(tc.Name, func(t *testing.T) {
			key, ok, err := check.DurableSubjectKey(tc.Plugin, tc.Environment, tc.Address.address())
			require.Error(t, err)
			require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
			require.False(t, ok)
			require.Empty(t, key)
		})
	}

	// JSON cannot carry text that is not UTF-8, so the file cannot list these.
	valid := golden.Subjects[0]
	for name, mutate := range map[string]func(*resourcev2.DurableAddress){
		"provider": func(a *resourcev2.DurableAddress) { a.Provider = "bad\xff" },
		"type":     func(a *resourcev2.DurableAddress) { a.Type = "\xed\xa0\x80" },
		"ID":       func(a *resourcev2.DurableAddress) { a.ID = "bad\xf0\x9f" },
		"dimension": func(a *resourcev2.DurableAddress) {
			a.Scope = []resourcev2.ScopeEntry{{Dimension: "bad\xff", Value: "one"}}
		},
		"value": func(a *resourcev2.DurableAddress) {
			a.Scope = []resourcev2.ScopeEntry{{Dimension: "dimension", Value: "bad\xff"}}
		},
	} {
		t.Run("invalid UTF-8 in the "+name, func(t *testing.T) {
			address := valid.Address.address()
			mutate(&address)
			key, ok, err := check.DurableSubjectKey(valid.Plugin, valid.Environment, address)
			require.Error(t, err)
			require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
			require.False(t, ok)
			require.Empty(t, key)
		})
	}
}

// Two connections to one environment declare its fingerprints in the order their plugin lists them. The key must not
// depend on that order, whatever the schemes and ids, and fingerprints of one scheme are ordered by their ids.
func TestDurableSubjectKeyDoesNotDependOnTheOrderOfTheEnvironment(t *testing.T) {
	strong := []resourcev2.EnvironmentIdentity{
		{Scheme: "b.v1", ID: "2", Strength: resourcev2.EnvironmentStrong},
		{Scheme: "a.v1", ID: "9", Strength: resourcev2.EnvironmentStrong},
		{Scheme: "a.v1", ID: "10", Strength: resourcev2.EnvironmentStrong, Exclusive: true},
		{Scheme: "a.v1", ID: "1", Strength: resourcev2.EnvironmentStrong},
	}
	weak := resourcev2.EnvironmentIdentity{Scheme: "0.v1", ID: "w", Strength: resourcev2.EnvironmentWeak}
	address := resourcev2.DurableAddress{Provider: "p", Type: "t", ID: "i"}
	const want = `["omniview.finding-subject.v1","plugin",[["a.v1","1"],["a.v1","10"],["a.v1","9"],["b.v1","2"]],` +
		`"[\"omniview.durable-address.v1\",\"p\",\"t\",[],\"i\"]"]`

	permutations := 0
	var permute func(prefix, rest []resourcev2.EnvironmentIdentity)
	permute = func(prefix, rest []resourcev2.EnvironmentIdentity) {
		if len(rest) == 0 {
			// The weak fingerprint goes at every place of the order, and it never decides.
			for place := range len(prefix) + 1 {
				environment := slices.Insert(slices.Clone(prefix), place, weak)
				key, ok, err := check.DurableSubjectKey("plugin", environment, address)
				require.NoError(t, err)
				require.True(t, ok)
				require.Equal(t, want, key)
			}
			permutations++
			return
		}
		for i := range rest {
			remaining := slices.Concat(rest[:i], rest[i+1:])
			permute(append(slices.Clone(prefix), rest[i]), remaining)
		}
	}
	permute(nil, strong)
	require.Equal(t, 24, permutations)
}

// A caller keeps its environment and its address. The key is made from a sorted copy.
func TestDurableSubjectKeyChangesNothingItIsGiven(t *testing.T) {
	environment := []resourcev2.EnvironmentIdentity{
		{Scheme: "b.v1", ID: "2", Strength: resourcev2.EnvironmentStrong},
		{Scheme: "a.v1", ID: "weak", Strength: resourcev2.EnvironmentWeak},
		{Scheme: "a.v1", ID: "1", Strength: resourcev2.EnvironmentStrong, Exclusive: true},
	}
	address := resourcev2.DurableAddress{
		Provider: "p", Type: "t", ID: "i",
		Scope: []resourcev2.ScopeEntry{{Dimension: "z", Value: "1"}, {Dimension: "a", Value: "2"}},
	}
	wantEnvironment := slices.Clone(environment)
	wantAddress := address
	wantAddress.Scope = slices.Clone(address.Scope)

	key, ok, err := check.DurableSubjectKey("plugin", environment, address)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, `["omniview.finding-subject.v1","plugin",[["a.v1","1"],["b.v1","2"]],`+
		`"[\"omniview.durable-address.v1\",\"p\",\"t\",[[\"a\",\"2\"],[\"z\",\"1\"]],\"i\"]"]`, key)
	require.Equal(t, wantEnvironment, environment)
	require.Equal(t, wantAddress, address)
}

// The key of a type that has a durable identity and the key of one that has none start with different versions, so
// that no fingerprint can come from both.
func TestTheTwoFormsOfKeyCannotCollide(t *testing.T) {
	firstElement := func(key string) string {
		var tuple []json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(key), &tuple))
		require.NotEmpty(t, tuple)
		var version string
		require.NoError(t, json.Unmarshal(tuple[0], &version))
		return version
	}

	require.NotEqual(t, resourcev2.AddressKeyVersion, check.DurableSubjectKeyVersion)
	for _, tc := range loadGolden(t).Subjects {
		if tc.OK {
			require.Equal(t, check.DurableSubjectKeyVersion, firstElement(tc.Key), tc.Name)
		}
	}
	local, err := resourcev2.AddressKey(resourcev2.ResourceAddress{
		Provider: "kubernetes", Authority: "local:one", Type: "core::v1::Pod", ID: "web-0",
	})
	require.NoError(t, err)
	require.Equal(t, resourcev2.AddressKeyVersion, firstElement(local))
}

// A finding on a resource keeps its fingerprint when the host retires the authority that reaches the resource, when
// another connection reaches it, and when the resource is deleted and created again. A fingerprint over the key that
// holds the authority does none of those.
func TestADurableKeyOutlivesAnAuthorityAndAnIncarnation(t *testing.T) {
	environment := []resourcev2.EnvironmentIdentity{
		{Scheme: "kubernetes.namespace-uid.v1", ID: "uid-1", Strength: resourcev2.EnvironmentStrong, Exclusive: true},
		{Scheme: "kubernetes.ca.v1", ID: "ca-1", Strength: resourcev2.EnvironmentStrong},
	}
	reference := func(authority string, incarnation *string) resourcev2.ResourceReference {
		return resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: authority, Type: "core::v1::Pod", ID: "web-0",
				Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
			},
			Incarnation: incarnation,
		}
	}
	fingerprintOf := func(subject string) string {
		return check.Fingerprint("kubernetes", "kubernetes/pod.no-memory-limit", 1, subject, nil)
	}
	durable := func(ref resourcev2.ResourceReference) string {
		observed, err := resourcev2.NewDurableReference(environment, ref)
		require.NoError(t, err)
		key, ok, err := check.DurableSubjectKey("kubernetes", observed.Environment, observed.Address)
		require.NoError(t, err)
		require.True(t, ok)
		return key
	}

	first := reference("local:one", nil)
	second := reference("local:two", new("incarnation-2"))
	require.Equal(t, durable(first), durable(second))
	require.Equal(t, fingerprintOf(durable(first)), fingerprintOf(durable(second)))

	firstLocal, err := resourcev2.AddressKey(first.Address)
	require.NoError(t, err)
	secondLocal, err := resourcev2.AddressKey(second.Address)
	require.NoError(t, err)
	require.NotEqual(t, firstLocal, secondLocal)
	require.NotEqual(t, fingerprintOf(firstLocal), fingerprintOf(secondLocal))
	require.NotEqual(t, fingerprintOf(firstLocal), fingerprintOf(durable(first)))
}
