package release

import (
	"regexp"
	"strconv"
	"strings"
)

// version is a semantic version as the repository's tags have it: v<major>.<minor>.<patch>, with a pre-release part
// when it is a candidate. Build metadata is not part of a tag, so it is refused.
type version struct {
	major, minor, patch int
	pre                 []string
}

// versionPattern is the whole of what a version may be: three numbers of at most nine digits with no leading zero, and
// an optional pre-release of dot-separated identifiers of letters, digits and hyphens. Nothing else reaches git.
var versionPattern = regexp.MustCompile(
	`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)

const maxPreBytes = 64

// parseVersion reads a version that may start with v. ok is false for anything that is not one.
func parseVersion(text string) (version, bool) {
	text = strings.TrimPrefix(text, "v")
	match := versionPattern.FindStringSubmatch(text)
	if match == nil {
		return version{}, false
	}
	var v version
	v.major, _ = strconv.Atoi(match[1])
	v.minor, _ = strconv.Atoi(match[2])
	v.patch, _ = strconv.Atoi(match[3])
	if match[4] != "" {
		if len(match[4]) > maxPreBytes {
			return version{}, false
		}
		v.pre = strings.Split(match[4], ".")
		for _, id := range v.pre {
			if len(id) > 1 && id[0] == '0' && strings.Trim(id, "0123456789") == "" {
				return version{}, false // A numeric identifier has no leading zero.
			}
		}
	}
	return v, true
}

// String is the version without a v.
func (v version) String() string {
	text := strconv.Itoa(v.major) + "." + strconv.Itoa(v.minor) + "." + strconv.Itoa(v.patch)
	if len(v.pre) > 0 {
		text += "-" + strings.Join(v.pre, ".")
	}
	return text
}

// compare orders versions as semver does: by number, and a pre-release below its release; pre-release identifiers by
// number when both are numbers, a number below a word, else by text.
func (v version) compare(other version) int {
	for _, pair := range [][2]int{{v.major, other.major}, {v.minor, other.minor}, {v.patch, other.patch}} {
		if pair[0] != pair[1] {
			return sign(pair[0] - pair[1])
		}
	}
	switch {
	case len(v.pre) == 0 && len(other.pre) == 0:
		return 0
	case len(v.pre) == 0:
		return 1
	case len(other.pre) == 0:
		return -1
	}
	for i := 0; i < len(v.pre) && i < len(other.pre); i++ {
		if c := compareIdentifier(v.pre[i], other.pre[i]); c != 0 {
			return c
		}
	}
	return sign(len(v.pre) - len(other.pre))
}

func compareIdentifier(a, b string) int {
	numA, errA := strconv.Atoi(a)
	numB, errB := strconv.Atoi(b)
	switch {
	case errA == nil && errB == nil:
		return sign(numA - numB)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// breaks is whether next is a release that may carry a break of the contract after prev: from 1.0.0 the major must go
// up, and in 0.x, where the minor is the breaking level, the minor (or the major) must.
func (v version) breaks(prev version) bool {
	if prev.major >= 1 {
		return v.major > prev.major
	}
	return v.major > prev.major || v.minor > prev.minor
}
