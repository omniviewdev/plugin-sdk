package link

import (
	"net"
	"slices"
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
// cannot be told from such a commit. GitHub has SHA-256 repositories (public preview since 2026-12-03), so a commit of
// one gets no link. The null id, all zeros, names no commit.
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

// repositoryPorts are the ports that the schemes of a Git URL mean when they name none, so that they are not written.
// 22 and 443 are dropped whatever the scheme is, since a value has no scheme left to say which was meant.
//
//nolint:gochecknoglobals // Read-only table.
var repositoryPorts = map[string]string{
	"": "", "https": "", "http": "80", "ssh": "", "git": "9418", "git+https": "", "git+ssh": "",
}

// normalizeGitRepository accepts the URL of a Git repository and writes it as "host/path", with no scheme, user,
// default port, fragment, trailing slash or ".git": a URL of https, http, ssh, git, git+https or git+ssh, the
// scp form "user@host:path", "host/path" itself, and the source of a Terraform module, with "git::" before the URL and
// "//<subdirectory>" after it. A query and "//" are read only in a Terraform source: one with "git::", or with no
// scheme in the scp form or on a known host. Elsewhere they may tell two repositories apart, so the value is refused.
// The host has a dot, so
// "owner/repository", a path of a file system and a word are refused, as is every other scheme, such as "oci".
// Nothing of a user or a password is ever written.
//
// The host is written in lower case. The path keeps its case, except on github.com, gitlab.com and bitbucket.org,
// which take a name in any case: folding it everywhere would join two repositories of a server that tells them apart,
// and a link that is missing is better than one that is wrong. So two spellings that differ in case are two values on
// any other host. The three are a fixed list, never guessed from a name or an answer.
// So are the two forms of a server that writes its SSH and HTTPS paths differently, as Azure DevOps does, or serves SSH
// on a port of its own. github.com and bitbucket.org have an owner and a name, and gitlab.com
// groups and a name, up to "/-/": anything else there names no repository.
//
// Some servers take a token in the path, so a segment that looks like a secret refuses the value: a known token prefix,
// a UUID, or 16 or more letters and digits with no separator that change between digits and letters or cases 6 times.
// The rule is a best effort: a random token of 16 letters and digits passes about 1 time in 4, one of letters only,
// of digits only or broken up by separators passes too. It also refuses a repository named by a hash or a UUID. So
// declare the kind only on a field that names a Git repository, and never on the field of a Helm repository. The
// paths of dl.cloudsmith.io hold tokens, and the host is refused.
//
// The record of the repository on its Git host holds the value, and what is built or deployed from it refers to it,
// with a relationship. A fork is another repository.
func normalizeGitRepository(value string) (string, bool) {
	text := strings.TrimSpace(value)
	// ASCII only, checked before the case is folded: the Kelvin sign folds to "k".
	if strings.ContainsFunc(text, func(r rune) bool { return r <= ' ' || r >= unicode.MaxASCII }) {
		return "", false
	}
	text, module := strings.CutPrefix(text, "git::")
	scheme, rest, hasScheme := strings.Cut(text, "://")
	if !hasScheme {
		scheme, rest = "", text
	}
	scheme = strings.ToLower(scheme)
	defaultPort, known := repositoryPorts[scheme]
	if !known {
		return "", false
	}
	query := false
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		// An "@" here may end a password that holds a "?" or a "#", whose start would be read as a path.
		if strings.ContainsRune(rest[i:], '@') {
			return "", false
		}
		query, rest = rest[i] == '?', rest[:i]
	}
	// The scp form, with no scheme, names its user before the first "/".
	authority, _, _ := strings.Cut(rest, "/")
	scp := !hasScheme && strings.ContainsRune(authority, '@')
	host, path, ok := splitRepository(rest, hasScheme)
	if !ok {
		return "", false
	}
	host, port, ok := repositoryHost(host, defaultPort)
	if !ok {
		return "", false
	}
	// A query and "//" are what a Terraform source writes. With no "git::", only the scp form and the known hosts
	// are read as one: on another server they may name the repository.
	terraform := module || !hasScheme && (scp || knownHost(host))
	if query && !terraform {
		return "", false
	}
	path, ok = withoutSubdirectory(path, module, terraform)
	if !ok {
		return "", false
	}
	path, ok = hostedPath(host, path)
	if !ok {
		return "", false
	}
	return host + port + "/" + path, true
}

// The hosts whose paths are known: their shapes, and that they take a name in any case.
const (
	hostGitHub    = "github.com"
	hostGitLab    = "gitlab.com"
	hostBitbucket = "bitbucket.org"
)

// repositoryHost writes the host of an authority with no user, and its port as the value holds it: empty, or ":<port>".
func repositoryHost(authority, defaultPort string) (string, string, bool) {
	host, port, hasPort := strings.Cut(strings.ToLower(authority), ":")
	host = strings.TrimSuffix(host, ".")
	if hasPort && (port == "" || !allBytes(port, isDigit)) || !validRepositoryHost(host) {
		return "", "", false
	}
	switch host {
	case "ssh.github.com":
		host = hostGitHub
	case "altssh.gitlab.com":
		host = hostGitLab
	case "altssh.bitbucket.org":
		host = hostBitbucket
	}
	// A host of downloads, whose paths hold a token.
	if host == "dl.cloudsmith.io" {
		return "", "", false
	}
	if !hasPort || port == "22" || port == "443" || port == defaultPort {
		return host, "", true
	}
	return host, ":" + port, true
}

// withoutSubdirectory cuts the "//<subdirectory>" of the source of a module from the path. It follows a repository,
// which has an owner or says ".git", unless "git::" says that the source is one: another "//" is refused.
func withoutSubdirectory(path string, module, terraform bool) (string, bool) {
	before, _, found := strings.Cut(path, "//")
	if !found {
		return path, true
	}
	if !terraform || !module && !strings.Contains(before, "/") && !strings.HasSuffix(before, ".git") {
		return "", false
	}
	return before, true
}

func knownHost(host string) bool {
	return host == hostGitHub || host == hostGitLab || host == hostBitbucket
}

// hostedPath writes the path of a repository of host, and refuses one that has not the shape of the host.
func hostedPath(host, path string) (string, bool) {
	if host == hostGitLab {
		path, _, _ = strings.Cut(strings.TrimSuffix(path, "/-"), "/-/")
	}
	path, ok := repositoryPath(path)
	if !ok {
		return "", false
	}
	if !knownHost(host) {
		return path, true
	}
	// Folded after the path is judged: the case of a token is part of what gives it away.
	path = strings.ToLower(path)
	// The first segments that the hosts keep for pages of their own.
	switch first, _, _ := strings.Cut(path, "/"); first {
	case "orgs", "settings", "groups", "-":
		return "", false
	}
	switch host {
	case hostGitHub, hostBitbucket:
		ok = strings.Count(path, "/") == 1
	case hostGitLab:
		ok = strings.Contains(path, "/")
	}
	return path, ok
}

// splitRepository splits what follows the scheme into the host, with its port, and the path, and drops the user.
func splitRepository(rest string, hasScheme bool) (string, string, bool) {
	authority, path, hasPath := strings.Cut(rest, "/")
	at := strings.LastIndexByte(authority, '@')
	if hasScheme || at < 0 {
		return authority[at+1:], path, hasPath
	}
	// The scp form: a user with no password, then "host:path".
	if strings.ContainsRune(authority[:at], ':') {
		return "", "", false
	}
	host, first, ok := strings.Cut(rest[at+1:], ":")
	// The path of the scp form may be written from the root.
	return host, strings.TrimPrefix(first, "/"), ok && !strings.Contains(host, "/")
}

// validRepositoryHost reports whether s is the name of a host with a dot, or an IPv4 address.
func validRepositoryHost(s string) bool {
	labels := strings.Split(s, ".")
	if !strings.Contains(s, ".") {
		return false
	}
	for _, label := range labels {
		if label == "" || !allBytes(label, func(c byte) bool { return isLower(c) || isDigit(c) || c == '-' }) {
			return false
		}
	}
	// A version, such as "1.2", is no host.
	return isLower(labels[len(labels)-1][0]) || net.ParseIP(s) != nil
}

func isPathByte(c byte) bool { return isAlnum(c) || c == '.' || c == '_' || c == '-' || c == '~' }

// tokenPrefixes begin the tokens of GitHub, GitLab, Atlassian, Slack, npm, Hugging Face, AWS, Docker, Google, Vault
// and Stripe.
//
//nolint:gochecknoglobals // Read-only table.
var tokenPrefixes = []string{
	"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "gldt-", "glrt-", "ATBB", "ATATT", "xoxb-",
	"xoxp-", "npm_", "hf_", "AKIA", "dckr_pat_", "AIza", "hvs.", "sk_live_",
}

// The bounds of a segment of a path that looks like a secret.
const (
	minTokenBytes  = 20 // with a known prefix
	minSecretRun   = 16
	minSecretTurns = 6
)

// looksSecret reports whether a segment of a path may be a token.
func looksSecret(segment string) bool {
	if len(segment) >= minTokenBytes && slices.ContainsFunc(tokenPrefixes, func(prefix string) bool {
		return strings.HasPrefix(segment, prefix)
	}) {
		return true
	}
	if _, isUUID := normalizeUUID(segment); isUUID && strings.Contains(segment, "-") {
		return true
	}
	separator := func(r rune) bool { return r == '-' || r == '_' || r == '.' || r == '~' }
	for run := range strings.FieldsFuncSeq(segment, separator) {
		if len(run) >= minSecretRun && looksRandom(run) {
			return true
		}
	}
	return false
}

// looksRandom reports whether a run of letters and digits has both and changes often between digits, lower case and
// upper case. A capital before lower case is the start of a word, and is not counted.
func looksRandom(run string) bool {
	turns := 0
	for i := 1; i < len(run); i++ {
		was, is := run[i-1], run[i]
		if isDigit(was) != isDigit(is) || isLower(was) && !isLower(is) {
			turns++
		}
	}
	return turns >= minSecretTurns && strings.ContainsFunc(run, unicode.IsDigit) &&
		strings.ContainsFunc(run, unicode.IsLetter)
}

// repositoryPath drops the trailing slashes and ".git" of a path and checks what is left.
func repositoryPath(path string) (string, bool) {
	for {
		trimmed := strings.TrimSuffix(strings.TrimRight(path, "/"), ".git")
		if trimmed == path {
			break
		}
		path = trimmed
	}
	// A lone number is the prefix length of a network, such as "10.0.0.0/8".
	if path == "" || allBytes(path, isDigit) {
		return "", false
	}
	for segment := range strings.SplitSeq(path, "/") {
		if segment == "" || segment == "." || segment == ".." || !allBytes(segment, isPathByte) || looksSecret(segment) {
			return "", false
		}
	}
	return path, true
}
