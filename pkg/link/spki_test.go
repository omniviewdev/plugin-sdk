package link_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

// authority makes a certificate authority from a key and a serial number. Two serial numbers on one key are a
// certificate and its renewal: two certificates with one public key.
func authority(t *testing.T, signer crypto.Signer, serial int64) []byte {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: "authority"},
		NotBefore:             time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, signer.Public(), signer)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// edKey is the same key for the same seed byte.
func edKey(seed byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
}

// digestOf is the value of x509.spki for a public key, made from the key and not from a certificate: the SHA-256 of
// the DER of its SubjectPublicKeyInfo.
func digestOf(t *testing.T, public crypto.PublicKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(public)
	require.NoError(t, err)
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

func TestSPKIDigestsOfABundleAreTheSortedDistinctPublicKeys(t *testing.T) {
	ed := edKey(1)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	bundle := slices.Concat(authority(t, ed, 1), authority(t, ec, 1))

	want := []string{digestOf(t, ed.Public()), digestOf(t, ec.Public())}
	slices.Sort(want)
	assert.Equal(t, want, link.SPKIDigests(bundle))

	reversed := slices.Concat(authority(t, ec, 1), authority(t, ed, 1))
	assert.Equal(t, want, link.SPKIDigests(reversed), "the order of the bundle does not matter")
}

func TestSPKIDigestsCountACertificateOnceAndItsRenewalOnce(t *testing.T) {
	key := edKey(2)
	certificate := authority(t, key, 1)
	renewal := authority(t, key, 2)
	require.NotEqual(t, certificate, renewal)

	want := []string{digestOf(t, key.Public())}
	assert.Equal(t, want, link.SPKIDigests(renewal), "the renewed certificate hashes to the same SPKI")
	assert.Equal(t, want, link.SPKIDigests(slices.Concat(certificate, certificate)), "a repeated certificate")
	assert.Equal(t, want, link.SPKIDigests(slices.Concat(certificate, renewal)), "a renewal keeps the key")
}

func TestSPKIDigestsSkipWhatIsNotACertificate(t *testing.T) {
	key := edKey(3)
	good := authority(t, key, 1)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	public, err := x509.MarshalPKIXPublicKey(key.Public())
	require.NoError(t, err)
	damaged := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")})

	bundle := slices.Concat(
		[]byte("# a comment\n"),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}),
		pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: good}),
		damaged,
		good,
		[]byte("-----BEGIN CERTIFICATE-----\ntruncated"),
	)
	assert.Equal(t, []string{digestOf(t, key.Public())}, link.SPKIDigests(bundle))
}

func TestSPKIDigestsOfGarbageAreNone(t *testing.T) {
	block, _ := pem.Decode(authority(t, edKey(4), 1))
	require.NotNil(t, block)
	for name, input := range map[string][]byte{
		"nil":                nil,
		"empty":              {},
		"text":               []byte("not a bundle"),
		"binary":             {0x00, 0xff, 0x30, 0x82},
		"a damaged block":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2, 3}}),
		"a block of no type": pem.EncodeToMemory(&pem.Block{Type: "", Bytes: []byte{1, 2, 3}}),
		"the DER of one":     block.Bytes,
	} {
		assert.Empty(t, link.SPKIDigests(input), name)
	}
}

func TestSPKIDigestsAreTheValuesOfX509SPKIAsItWritesThem(t *testing.T) {
	spki, ok := link.Core().Lookup(link.KindX509SPKI)
	require.True(t, ok)
	for _, seed := range []byte{5, 6, 7} {
		digests := link.SPKIDigests(authority(t, edKey(seed), 1))
		require.Len(t, digests, 1)
		assert.Len(t, digests[0], 64)
		normalized, accepted := spki.Normalize(digests[0])
		assert.True(t, accepted)
		assert.Equal(t, digests[0], normalized, "the kind writes the value as it is")
		keys := []link.ConnectionKey{{Kind: link.KindX509SPKI, Value: digests[0]}}
		require.NoError(t, link.ValidateConnectionKeys(keys))
	}
}

func TestSPKIDigestsRefuseAnOversizeBundleRatherThanHashAPrefix(t *testing.T) {
	key := edKey(8)
	bundle := make([]byte, link.MaxSPKIBundleBytes+1)
	copy(bundle, authority(t, key, 1))
	assert.Equal(t, []string{digestOf(t, key.Public())}, link.SPKIDigests(bundle[:link.MaxSPKIBundleBytes]))
	assert.Nil(t, link.SPKIDigests(bundle))
}

func TestSPKIDigestsAreAtMostWhatAConnectionHolds(t *testing.T) {
	var bundle []byte
	var all []string
	for i := range link.MaxConnectionKeys + 4 {
		key := edKey(byte(100 + i))
		certificate := authority(t, key, 1)
		bundle = append(bundle, certificate...)
		bundle = append(bundle, certificate...)
		all = append(all, digestOf(t, key.Public()))
	}
	slices.Sort(all)

	got := link.SPKIDigests(bundle)
	require.Len(t, got, link.MaxConnectionKeys)
	assert.Equal(t, all[:link.MaxConnectionKeys], got, "the first of the sorted digests")
}
