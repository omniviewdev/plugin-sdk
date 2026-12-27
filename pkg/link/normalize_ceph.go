package link

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The values of the Ceph kinds, except the cluster's own, are "<fsid>/<name…>". The cluster identifier comes first, so
// two clusters that both have a pool "rbd" or a host "pve1" never hold the same value. A name of Ceph never holds "/"
// or "@" (rbd refuses both in a pool, a namespace and an image name, and writes a spec as "pool/namespace/image@snap"),
// so "/" separates the parts without doubt.

// cephSeparator is what the parts of a value of a Ceph kind are joined by.
const cephSeparator = "/"

// Parts of the name of an image: "pool/image" and "pool/namespace/image".
const (
	rbdPartsDefaultNamespace = 2
	rbdPartsNamespace        = 3
)

// normalizeCephFSID accepts the identifier of a cluster of Ceph, a UUID that `ceph fsid` writes in lower case with its
// hyphens, and writes it that way.
// It refuses the nil UUID and the maximum UUID, which a missing or a placeholder value is written as and which no
// cluster has.
func normalizeCephFSID(value string) (string, bool) {
	id, ok := normalizeUUID(value)
	if !ok || id == nilUUID || id == maxUUID {
		return "", false
	}
	return id, true
}

const (
	nilUUID = "00000000-0000-0000-0000-000000000000"
	maxUUID = "ffffffff-ffff-ffff-ffff-ffffffffffff"
)

// cephScope splits "<fsid>/<rest>" into the identifier of the cluster as normalizeCephFSID writes it, and the rest,
// which is not empty.
func cephScope(value string) (string, string, bool) {
	head, rest, found := strings.Cut(value, cephSeparator)
	if !found || rest == "" || strings.IndexFunc(head, unicode.IsSpace) >= 0 {
		return "", "", false
	}
	fsid, ok := normalizeCephFSID(head)
	return fsid, rest, ok
}

// normalizeCephHost accepts "<fsid>/<host>", where the host is one label of a host name, as `hostname -s` writes it: a
// CRUSH host bucket takes that name by default (crush_location), and the name of a node of Proxmox VE is the host name
// of the node. The label is written in lower case, for a host name is compared without its case. A name with dots is
// refused, not cut at the first dot: a fully qualified name that is cut says the same of two hosts of two domains.
func normalizeCephHost(value string) (string, bool) {
	fsid, host, ok := cephScope(value)
	if !ok || !validCephHostLabel(host) {
		return "", false
	}
	return fsid + cephSeparator + strings.ToLower(host), true
}

// validCephHostLabel reports whether s is a label of a host name in either case: letters, digits and hyphens, no
// hyphen at either end, at most 63 bytes.
func validCephHostLabel(s string) bool {
	if len(s) > maxDNSLabelBytes || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	return allBytes(s, func(c byte) bool { return isAlnum(c) || c == '-' })
}

// normalizeCephPool accepts "<fsid>/<pool name>". The name keeps its case, for pools "rbd" and "RBD" are two pools.
func normalizeCephPool(value string) (string, bool) {
	fsid, pool, ok := cephScope(value)
	if !ok || !validCephName(pool) {
		return "", false
	}
	return fsid + cephSeparator + pool, true
}

// normalizeRBDImage accepts "<fsid>/<pool>/<image>" and "<fsid>/<pool>/<namespace>/<image>". The default namespace of a
// pool has no name and no segment. Every name keeps its case.
func normalizeRBDImage(value string) (string, bool) {
	fsid, rest, ok := cephScope(value)
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, cephSeparator)
	if len(parts) != rbdPartsDefaultNamespace && len(parts) != rbdPartsNamespace {
		return "", false
	}
	for _, part := range parts {
		if !validCephName(part) {
			return "", false
		}
	}
	return fsid + cephSeparator + rest, true
}

// validCephName reports whether s can be the name of a pool, a namespace or an image: text that is not empty, has no
// "/" or "@" (the separators of a spec of rbd), no control character, and no space at either end. A value is never
// trimmed, so "vm-1" and "vm-1 " are never one key, and the invisible characters inside a name stay exact.
func validCephName(s string) bool {
	if s == "" || !utf8.ValidString(s) || strings.ContainsAny(s, "/@") || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return false
	}
	return strings.TrimSpace(s) == s
}
