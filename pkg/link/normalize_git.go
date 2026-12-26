package link

import (
	"strings"
	"unicode"
)

// Shapes of the revisions that name a commit.
const (
	commitHexBytes   = 40
	commitAlgorithm  = "sha1:"
	commitRefMarker  = "@" + commitAlgorithm
	nullCommitObject = "0000000000000000000000000000000000000000"
)

// normalizeGitCommit accepts the full object id of a commit, 40 hex digits, plain (as the revision of an Argo CD
// application and the commit of a Terraform configuration version are) or as Flux writes a revision, "sha1:<id>" and
// "<ref>@sha1:<id>", and writes the id in lower case. The ref may be empty, as a command that names the branch of a
// detached HEAD writes it.
//
// The record of a run or of the commit itself holds the value, and what was made from the commit refers to it, with a
// relationship. Two resources that both hold it, or both refer to it, are not linked. A commit and its copy in a fork
// have one id, and that is not a false match: it names the same tree and the same history, so a link never says which
// repository. A checksum of 40 digits has the same shape, so never declare the kind on a checksum or a token.
//
// An abbreviated id is refused, since what it names depends on the repository that reads it. So is the id of 64 digits
// of a SHA-256 repository: Flux writes the digest of an OCI artifact or of a bucket as "[<tag>@]sha256:<hex>", which
// cannot be told from such a commit. The null id, all zeros, names no commit.
func normalizeGitCommit(value string) (string, bool) {
	text := strings.TrimSpace(value)
	if at := strings.LastIndex(text, commitRefMarker); at >= 0 {
		if strings.ContainsFunc(text[:at], isSpaceOrControl) {
			return "", false
		}
		text = text[at+len(commitRefMarker):]
	} else {
		text = strings.TrimPrefix(text, commitAlgorithm)
	}
	if len(text) != commitHexBytes {
		return "", false
	}
	id := strings.ToLower(text)
	if !allBytes(id, isLowerHex) || id == nullCommitObject {
		return "", false
	}
	return id, true
}

func isSpaceOrControl(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }
