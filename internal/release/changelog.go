package release

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// MigrationLog is the migration log that a moved major is explained in, from the module root.
const MigrationLog = "docs/plugins/MIGRATING.md"

const changelogHeader = "# Changelog\n\n" +
	"The contract changes of each release of the SDK, from the snapshots of its surfaces (pkg/contract/snapshots).\n" +
	"Written by hack/release.sh; do not edit a section by hand.\n"

func nameOf(id string) string {
	name, _, _ := strings.Cut(id, "@")
	return name
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// moved is whether any surface major moved between two sets of snapshots: a surface of the previous one is gone (a
// bump, or a removal), or a surface of the new one is another major of a name the previous one had.
func moved(previous, current map[string]contract.Snapshot) bool {
	previousNames := map[string]bool{}
	for id := range previous {
		previousNames[nameOf(id)] = true
		if _, stands := current[id]; !stands {
			return true
		}
	}
	for id := range current {
		if _, known := previous[id]; !known && previousNames[nameOf(id)] {
			return true
		}
	}
	return false
}

// added is the number of items of the current snapshot that the previous one does not have.
func added(previous, current contract.Snapshot) int {
	had := make(map[string]bool, len(previous.Items))
	for _, item := range previous.Items {
		had[item.Key] = true
	}
	count := 0
	for _, item := range current.Items {
		if !had[item.Key] {
			count++
		}
	}
	return count
}

// change is one line of the section and the id that orders it.
type change struct{ id, line string }

// section is the CHANGELOG section of a release: one line per surface that changed, by id, from the snapshots of the
// previous tag (none: every surface is new) and the snapshots of the tree.
func section(tag, date, previousTag string, previous, current map[string]contract.Snapshot) string {
	var changes []change
	paired := map[string]bool{} // the new ids that a moved major accounts for
	for id, was := range previous {
		now, stands := current[id]
		if stands {
			if now.Revision != was.Revision || now.Digest != was.Digest {
				changes = append(changes, change{id, fmt.Sprintf("- `%s`: revision %d → %d, %s added",
					id, was.Revision, now.Revision, plural(added(was, now), "item"))})
			}
			continue
		}
		successor := successorOf(id, previous, current)
		if successor == "" {
			changes = append(changes, change{id, fmt.Sprintf("- `%s`: removed", id)})
			continue
		}
		paired[successor] = true
		format := "- `%s` → `%s`: the major moved; see the heading ``### `%s` → `%s` `` in [%s](%s)"
		changes = append(changes, change{id, fmt.Sprintf(format, id, successor, id, successor, MigrationLog, MigrationLog)})
	}
	for id, now := range current {
		if _, known := previous[id]; !known && !paired[id] {
			changes = append(changes, change{id, fmt.Sprintf("- `%s`: new, revision %d, %s", id, now.Revision,
				plural(len(now.Items), "item"))})
		}
	}
	slices.SortFunc(changes, func(a, b change) int { return strings.Compare(a.id, b.id) })

	var out strings.Builder
	out.WriteString("## " + tag + " - " + date + "\n\n### Contract changes\n\n")
	switch {
	case len(previous) == 0 && len(current) > 0:
		out.WriteString("The previous tag, " + previousTag + ", holds no contract snapshots: every surface is new.\n\n")
	case len(changes) == 0:
		out.WriteString("No contract changes.\n")
		return out.String()
	}
	for _, c := range changes {
		out.WriteString(c.line + "\n")
	}
	return out.String()
}

// successorOf is the id of the highest major of the name of id that the new snapshots have and the previous ones did
// not: the major that replaced it. Empty when there is none.
func successorOf(id string, previous, current map[string]contract.Snapshot) string {
	best := ""
	for candidate := range current {
		if _, known := previous[candidate]; known || nameOf(candidate) != nameOf(id) {
			continue
		}
		if best == "" || majorLess(best, candidate) {
			best = candidate
		}
	}
	return best
}

func majorLess(a, b string) bool {
	_, majorA, _ := strings.Cut(a, "@")
	_, majorB, _ := strings.Cut(b, "@")
	if len(majorA) != len(majorB) {
		return len(majorA) < len(majorB)
	}
	return majorA < majorB
}

// existingSection is the section of a tag that CHANGELOG.md has, from its heading to the next one, and whether it has
// one.
func existingSection(changelog, tag string) (string, bool) {
	all := strings.Split(changelog, "\n")
	for i, line := range all {
		if line != "## "+tag && !strings.HasPrefix(line, "## "+tag+" ") {
			continue
		}
		end := len(all)
		for j := i + 1; j < len(all); j++ {
			if strings.HasPrefix(all[j], "## ") {
				end = j
				break
			}
		}
		return strings.Join(all[i:end], "\n"), true
	}
	return "", false
}

// sameBody is whether two sections say the same: everything but the heading, which holds the date.
func sameBody(a, b string) bool {
	body := func(text string) string {
		_, rest, _ := strings.Cut(strings.TrimRight(text, "\n"), "\n")
		return strings.TrimRight(rest, "\n")
	}
	return body(a) == body(b)
}

// withSection is the CHANGELOG with the section above the ones that are there, under the header; with no file the
// header is written.
func withSection(changelog, sectionText string) string {
	if changelog == "" {
		return changelogHeader + "\n" + sectionText
	}
	if at := strings.Index(changelog, "\n## "); at >= 0 {
		return changelog[:at+1] + sectionText + "\n" + changelog[at+1:]
	}
	if strings.HasPrefix(changelog, "## ") {
		return sectionText + "\n" + changelog
	}
	return strings.TrimRight(changelog, "\n") + "\n\n" + sectionText
}
