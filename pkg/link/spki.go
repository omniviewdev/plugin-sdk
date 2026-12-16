package link

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"slices"
)

// pemCertificate is the type of the PEM block of a certificate.
const pemCertificate = "CERTIFICATE"

// SPKIDigests returns the public key of each certificate of a PEM bundle, written as a value of the kind
// [KindX509SPKI]: the SHA-256 of the DER of the SubjectPublicKeyInfo of the certificate, as 64 lower-case hex digits,
// which is the form that [Kind.Normalize] writes. A plugin that holds a certificate authority as a key hashes it with
// this function and no other, because two hashes that differ link nothing and say nothing of why.
//
// It reads each block of type CERTIFICATE that parses as a certificate. It skips every other block, a damaged
// certificate and every byte outside a block, so a bundle that holds a private key, a comment or one bad certificate
// still gives the public key of each good one. It returns nil when there is none or when the entire input exceeds
// [MaxSPKIBundleBytes] (1 MiB); it never takes keys from a truncated bundle.
//
// The digests are sorted and distinct: the same certificates give the same result in any order of the bundle, and a
// certificate that the bundle repeats counts once. There are at most [MaxConnectionKeys] of them, the first in that
// order, so the result fits the keys of one connection.
func SPKIDigests(pemData []byte) []string {
	if len(pemData) > MaxSPKIBundleBytes {
		return nil
	}
	// Binary order is the order of lower-case hex. Encode only the digests that survive the scan.
	var smallest [MaxConnectionKeys][sha256.Size]byte
	sums := smallest[:0]
	for rest := pemData; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != pemCertificate {
			continue
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(certificate.RawSubjectPublicKeyInfo)
		i, found := slices.BinarySearchFunc(sums, sum, func(a, b [sha256.Size]byte) int {
			return slices.Compare(a[:], b[:])
		})
		if found || i == MaxConnectionKeys {
			continue
		}
		if len(sums) == MaxConnectionKeys {
			sums = sums[:MaxConnectionKeys-1]
		}
		sums = slices.Insert(sums, i, sum)
	}
	if len(sums) == 0 {
		return nil
	}
	digests := make([]string, len(sums))
	for i := range sums {
		digests[i] = hex.EncodeToString(sums[i][:])
	}
	return digests
}
