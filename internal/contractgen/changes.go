package contractgen

import (
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// MigrationLog is the migration log of the SDK, from the module root. A major that ends has a heading in it.
const MigrationLog = "docs/plugins/MIGRATING.md"

// multiMajorName is the one surface that may have two majors in the table at once: the log service of the first
// generation and the second, until the signals work ends the first (K2-6).
const multiMajorName = "sdk/logs"

// Changes is what the change control compares: the snapshots of a release or a ref, and the table, the items and the
// code of this tree.
type Changes struct {
	// Baseline are the snapshots the change is judged against, by surface id.
	Baseline map[string]contract.Snapshot
	// Table are the surfaces of this tree.
	Table []contract.Surface
	// Fresh are the items that the code of this tree provides, by surface id (Result.Fresh).
	Fresh map[string][]string
	// Source is the root of the Go source to search for what a bump leaves behind. Nil searches nothing.
	Source fs.FS
	// Log is the migration log.
	Log []byte
}

// Finding is one thing the change control found, in a fixed form: the rule, the surface, and when it names one, the
// item; Detail says where, in words of this repository (a file and line, a name), never in the words of an input.
type Finding struct {
	Rule    string
	Surface string
	Item    string
	Detail  string
}

// maxItemText bounds an item as a finding writes it.
const maxItemText = 200

// String writes the finding on one line. An item is written in quotes with what a key could hold (a line break, a
// control or format character, any byte that is not text) escaped, and cut at maxItemText bytes, so a key that came
// from a baseline cannot put anything into a log through a finding.
func (f Finding) String() string {
	out := f.Rule + ": " + f.Surface
	if f.Item != "" {
		item := f.Item
		cut := ""
		if len(item) > maxItemText {
			item, cut = strings.ToValidUTF8(item[:maxItemText], ""), "…"
		}
		out += " " + strconv.QuoteToASCII(item) + cut
	}
	if f.Detail != "" {
		out += " (" + f.Detail + ")"
	}
	return out
}

// CheckChanges applies the rules of the contract's change control, and returns what it finds in ascending order:
//
//   - missing-item: an item of the baseline that the code of the same major no longer provides. An item leaves only
//     with a new major. optional-made-required names the one case where a property that was optional is now required.
//   - required-property-added: a required JSON property on an object that the baseline had, on a surface that a plugin
//     produces (produced or both), which breaks the producers built before it.
//   - surface-removed: a surface of the baseline whose name has no major left in the table.
//   - two-majors: a name with two majors in the table, except the named exception of sdk/logs.
//   - for a surface whose major ended while a new one stands in the table: shim-case (a case on the old major in code
//     that reads the surface's constant), shim-name (a function or type whose name ends in V<major> or v<major> in such
//     code), unreadable-source (a file the search could not parse), and no-migration-entry (no heading
//     ### `sdk/<name>@<old>` → `sdk/<name>@<new>` in the log).
func CheckChanges(c Changes) []Finding {
	table := map[string]contract.Surface{}
	byName := map[string][]string{}
	for _, surface := range c.Table {
		table[surface.ID] = surface
		name, _, _ := strings.Cut(surface.ID, "@")
		byName[name] = append(byName[name], surface.ID)
	}
	var findings []Finding

	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		ids := byName[name]
		if len(ids) > 1 && name != multiMajorName || len(ids) > 2 {
			slices.Sort(ids)
			findings = append(findings, Finding{Rule: "two-majors", Surface: ids[1]})
		}
	}

	baselineIDs := make([]string, 0, len(c.Baseline))
	for id := range c.Baseline {
		baselineIDs = append(baselineIDs, id)
	}
	slices.Sort(baselineIDs)
	for _, id := range baselineIDs {
		snapshot := c.Baseline[id]
		if surface, stands := table[id]; stands {
			findings = append(findings, missingItems(snapshot, c.Fresh[id])...)
			if surface.Direction != contract.Provided {
				findings = append(findings, addedRequired(snapshot, c.Fresh[id])...)
			}
			continue
		}
		name, _, _ := strings.Cut(id, "@")
		newer := byName[name]
		if len(newer) == 0 {
			findings = append(findings, Finding{Rule: "surface-removed", Surface: id})
			continue
		}
		findings = append(findings, c.checkBump(snapshot, newer)...)
	}
	slices.SortFunc(findings, func(a, b Finding) int { return strings.Compare(a.String(), b.String()) })
	return findings
}

// missingItems are the items of a baseline snapshot that the code no longer provides.
func missingItems(snapshot contract.Snapshot, fresh []string) []Finding {
	var findings []Finding
	for _, item := range snapshot.Items {
		if slices.Contains(fresh, item.Key) {
			continue
		}
		rule := "missing-item"
		required, wasOptional := strings.CutSuffix(item.Key, ":optional")
		if wasOptional && slices.Contains(fresh, required) {
			rule = "optional-made-required"
		}
		findings = append(findings, Finding{Rule: rule, Surface: snapshot.ID, Item: item.Key})
	}
	return findings
}

// addedRequired are the JSON properties that the code now has, required, on an object that the baseline already had,
// when a plugin writes the object: a producer built before the property does not write it, so the host that requires
// it refuses what the plugin sends. A property that is new on an object that is new, one that is optional, and one that
// was optional (optional-made-required says that) are not.
func addedRequired(snapshot contract.Snapshot, fresh []string) []Finding {
	had := map[string]bool{}
	objects := map[string]bool{}
	for _, item := range snapshot.Items {
		had[item.Key] = true
		if object, isProp := propObject(item.Key); isProp {
			objects[object] = true
		}
	}
	var findings []Finding
	for _, key := range fresh {
		object, isProp := propObject(key)
		if !isProp || had[key] || strings.HasSuffix(key, ":optional") || had[key+":optional"] || !objects[object] {
			continue
		}
		findings = append(findings, Finding{
			Rule: "required-property-added", Surface: snapshot.ID, Item: key,
			Detail: "make it optional, or move the major",
		})
	}
	return findings
}

// propObject is the object that a property key belongs to: prop:<object>.<name>:<shape>.
func propObject(key string) (string, bool) {
	rest, isProp := strings.CutPrefix(key, "prop:")
	if !isProp {
		return "", false
	}
	name, _, _ := strings.Cut(rest, ":")
	object, _, found := cutLast(name, ".")
	return object, found
}

func cutLast(text, separator string) (string, string, bool) {
	i := strings.LastIndex(text, separator)
	if i < 0 {
		return text, "", false
	}
	return text[:i], text[i+len(separator):], true
}

// checkBump is the rules for an old major that left the table while another major of its name stands.
func (c Changes) checkBump(old contract.Snapshot, newer []string) []Finding {
	_, oldMajor, _ := strings.Cut(old.ID, "@")
	slices.SortFunc(newer, func(a, b string) int { return strings.Compare(majorOf(a), majorOf(b)) })
	next := newer[len(newer)-1]
	if majorOf(next) <= majorOf(old.ID) {
		// A successor goes up. Replacing @5 with @4 is a downgrade, whatever the log says, and the baseline comparison
		// skips both ids.
		return []Finding{{Rule: "major-not-greater", Surface: old.ID, Detail: "the successor is " + next}}
	}
	var findings []Finding
	if !hasHeading(c.Log, old.ID, next) {
		findings = append(findings,
			Finding{Rule: "no-migration-entry", Surface: old.ID, Detail: "add " + heading(old.ID, next)})
	}
	return append(findings, searchShims(c.Source, old, oldMajor)...)
}

// majorOf is the major of an id, as a number padded so that text order is number order.
func majorOf(id string) string {
	_, major, _ := strings.Cut(id, "@")
	return fmt.Sprintf("%09s", major)
}

// heading is the heading of a surface major's entry in the migration log.
func heading(old, next string) string {
	return "### `" + old + "` → `" + next + "`"
}

// hasHeading is whether a log has the heading of the bump from old to next, alone on a line.
func hasHeading(log []byte, old, next string) bool {
	want := heading(old, next)
	for _, line := range strings.Split(string(log), "\n") {
		if strings.TrimRight(line, " \r\t") == want {
			return true
		}
	}
	return false
}
