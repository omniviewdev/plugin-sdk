package contract

import (
	"slices"
	"strconv"
	"strings"
)

// The facts check, tier 1: does this build of Omniview, or of the SDK, offer what this plugin says it uses. It is the
// check that every gate runs (install, load, auto-update, the listing, `ov plugin verify`), so it is cheap and total:
//
//   - The input is untrusted. A facts document is read through ParseFacts (size cap, strict members, required
//     members, bounded counts); the index is checked for the rows that the facts use; every name that a report shows
//     passed the format's checks and is shown escaped and cut.
//   - It reads nothing but its two arguments: no file, no network. The embedded index is parsed once (SDKIndex).
//   - The answer is conservative. A surface or item the index lacks, another major, and a revision above the build's
//     are errors, and an error is a refusal; a plugin with no facts is not checked, which is not a refusal; and
//     nothing that could not be read is called a pass.
//
// Who produces and who consumes a surface (its direction) does not change a verdict: a host that is older than the
// plugin cannot serve what the plugin asks for, and cannot read what the plugin writes, so both are errors, and a
// build that is newer than the plugin is compatible, because additions never break (change control, PR 19). The
// direction chooses the hint: who has to update. The one exception is what is negotiated: a trait or a capability is
// enabled only when both sides state it, so a plugin that lists one the build lacks loses that feature and loads, and
// the finding is a warning.

// tier is the tier of the facts check.
const tier = 1

// stageContract is the stage of the findings of this check.
const stageContract = "contract"

// maxListed is how many ids a message lists before it counts the rest.
const maxListed = 4

// unknownText stands in a report where the subject or the target cannot be written as it was given.
const unknownText = "unknown"

// negotiatedKind is whether an item key is of a kind that is negotiated: a trait, or a capability.
func negotiatedKind(key string) bool {
	kind, _, _ := strings.Cut(key, ":")
	return kind == "trait" || kind == "capability"
}

// CheckDocument checks the facts file of a plugin archive against an index. document is the bytes of contract.json, or
// nothing when the archive has none, which is K007 and not a refusal. A document that is there and cannot be read is
// a refusal (contract.facts-invalid): the archive is defective. subject names the plugin for a report that has no
// readable facts; it is written only if it is fit to be.
func CheckDocument(subject Plugin, document []byte, index Index) VerifyReport {
	if len(document) == 0 {
		return Check(NoFacts(subject), index)
	}
	facts, err := ParseFacts(document)
	if err != nil {
		report := newReport(subject, index)
		return report.Add(stageFinding(RuleFactsInvalid))
	}
	return Check(facts, index)
}

// Check checks facts against an index and reports, per surface the plugin uses:
//
//	K001  the index has no such surface (under any major)
//	K002  the index has the surface at other majors only
//	K003  the plugin needs a revision above the index's (a plugin that is newer than the build)
//	K004  an item that the plugin lists is not in the index at that major
//
// and K007 for facts that are absent. Facts that fail ValidateFacts, and an index row that fails its checks, are
// refusals of their own. The findings are ordered by surface, then K003 before the items, items in ascending order,
// errors before the rest, at most MaxFindings of them. A detail item (a field, a value) is not in an index, so it is
// covered by the revision and not judged by name.
func Check(facts Facts, index Index) VerifyReport {
	report := newReport(facts.Plugin, index)
	if facts.Format == "" {
		return report.Add(stageFinding("K007"))
	}
	if err := validateHeader(index); err != nil {
		return report.Add(stageFinding(RuleIndexInvalid))
	}
	if err := ValidateFacts(facts); err != nil {
		return report.Add(stageFinding(RuleFactsInvalid))
	}
	c := collector{}
	ref := newReference(index)
	for _, use := range orderedUses(facts.Uses) {
		if !ref.check(&c, use) {
			return report.Add(stageFinding(RuleIndexInvalid))
		}
	}
	report.Findings = c.findings()
	report.Verdict = verdictOf(report.Findings) // Errors come first in the list, so one is there when any was found.
	return report
}

// newReport is the report with its header and no findings: the subject if it is fit to be written, and the target of
// the index if its header is.
func newReport(subject Plugin, index Index) VerifyReport {
	if !validPlugin(subject) {
		subject = Plugin{ID: unknownText, Version: unknownText}
	}
	target := Target{Owner: "host", Version: unknownText}
	if validateHeader(index) == nil {
		target = Target{Owner: index.Build.Owner, Version: index.Build.Version, Commit: index.Build.Commit}
	}
	return VerifyReport{
		Format: VerifyFormat, Subject: subject, Target: target, Tier: tier, Verdict: VerifyPass,
		Findings: []Finding{},
	}
}

// stageFinding is the finding of a rule whose sentence has nothing to fill in.
func stageFinding(id string) Finding {
	rule, _ := LookupRule(id)
	return Finding{Stage: stageContract, Rule: id, Severity: rule.Severity, Message: rule.Sentence}
}

// collector keeps the findings of a report, bounded: errors and the rest each up to MaxFindings, however many there
// are, and a count of what did not fit.
type collector struct {
	errs, rest []Finding
	left       int
}

func (c *collector) add(finding Finding) {
	if finding.Severity == SeverityError {
		if len(c.errs) < MaxFindings {
			c.errs = append(c.errs, finding)
		} else {
			c.left++
		}
		return
	}
	if len(c.rest) < MaxFindings {
		c.rest = append(c.rest, finding)
	} else {
		c.left++
	}
}

// findings are the errors, then the rest, to MaxFindings, and a final information finding when any were left out.
func (c *collector) findings() []Finding {
	room := MaxFindings - len(c.errs)
	left := c.left
	if len(c.rest) > room {
		left += len(c.rest) - room
		c.rest = c.rest[:room]
	}
	out := make([]Finding, 0, len(c.errs)+len(c.rest)+1)
	out = append(out, c.errs...)
	out = append(out, c.rest...)
	if left > 0 {
		truncated := stageFinding(RuleTruncated)
		truncated.Message = sentence(RuleTruncated, "n", strconv.Itoa(left))
		out = append(out, truncated)
	}
	return out
}

// reference is an index as the check reads it: its rows by id, and, when a surface is missing, its majors by name.
type reference struct {
	index  Index
	rows   map[string]int
	majors map[string][]string
}

func newReference(index Index) *reference {
	rows := make(map[string]int, len(index.Surfaces))
	for i, row := range index.Surfaces {
		if _, twice := rows[row.ID]; twice {
			rows[row.ID] = -1 // Two rows of one id: neither can be believed.
		} else {
			rows[row.ID] = i
		}
	}
	return &reference{index: index, rows: rows}
}

// majorsOf are the ids that the index has of a surface name, in ascending order of major.
func (r *reference) majorsOf(name string) []string {
	if r.majors == nil {
		r.majors = map[string][]string{}
		for _, row := range r.index.Surfaces {
			if prefix, _, found := strings.Cut(row.ID, "@"); found && validID(row.ID) {
				r.majors[prefix] = append(r.majors[prefix], row.ID)
			}
		}
		for _, ids := range r.majors {
			slices.SortFunc(ids, compareMajors)
		}
	}
	return r.majors[name]
}

// compareMajors orders two ids of one name by the number after the @.
func compareMajors(a, b string) int {
	_, majorA, _ := strings.Cut(a, "@")
	_, majorB, _ := strings.Cut(b, "@")
	if len(majorA) != len(majorB) {
		return len(majorA) - len(majorB)
	}
	return strings.Compare(majorA, majorB)
}

// check adds the findings of one use. It is false when the index row for the surface cannot be believed.
func (r *reference) check(c *collector, use Use) bool {
	at, found := r.rows[use.Surface]
	if !found {
		c.add(r.missing(use))
		return true
	}
	if at < 0 {
		return false
	}
	row := r.index.Surfaces[at]
	if validateSnapshot(row, false) != nil {
		return false
	}
	hint := hintFor(row.Direction)
	items := orderedKeys(use.Items)
	if use.Required > row.Revision {
		finding := Finding{
			Stage: stageContract, Rule: "K003", Severity: SeverityError, Surface: use.Surface, Hint: hint,
			Message: sentence("K003", "surface", shown(use.Surface), "n", strconv.Itoa(use.Required),
				"m", strconv.Itoa(row.Revision)),
		}
		if allNegotiated(items) {
			finding.Severity = SeverityWarning
		}
		c.add(finding)
	}
	for _, key := range items {
		if IsDetail(key) {
			continue
		}
		if _, present := slices.BinarySearchFunc(row.Items, key, func(it Item, key string) int {
			return strings.Compare(it.Key, key)
		}); present {
			continue
		}
		finding := Finding{
			Stage: stageContract, Rule: "K004", Severity: SeverityError, Surface: use.Surface, Item: key, Hint: hint,
			Message: sentence("K004", "item", shown(key), "surface", shown(use.Surface)),
		}
		if negotiatedKind(key) {
			finding.Severity = SeverityWarning
		}
		c.add(finding)
	}
	return true
}

// missing is the finding for a surface that the index lacks: K002 when it has the name at other majors, else K001.
func (r *reference) missing(use Use) Finding {
	name, _, _ := strings.Cut(use.Surface, "@")
	have := r.majorsOf(name)
	if len(have) == 0 {
		return Finding{
			Stage: stageContract, Rule: "K001", Severity: SeverityError, Surface: use.Surface,
			Message: sentence("K001", "surface", shown(use.Surface)),
		}
	}
	link := "docs/contract/MIGRATING.md"
	hint := ""
	if strings.HasPrefix(use.Surface, IndexOwnerSDK+"/") {
		link = "docs/plugins/MIGRATING.md"
		hint = "Rebuild the plugin against the current plugin SDK."
	}
	return Finding{
		Stage: stageContract, Rule: "K002", Severity: SeverityError, Surface: use.Surface, Hint: hint,
		Message: sentence("K002", "surface", shown(use.Surface), "host", list(have), "migrating", link),
	}
}

// list writes ids as "a", "a and b", "a, b and c", at most four of them and the number of the rest.
func list(ids []string) string {
	more := 0
	if len(ids) > maxListed {
		more, ids = len(ids)-maxListed, ids[:maxListed]
	}
	var text strings.Builder
	for i, id := range ids {
		switch {
		case i == 0:
		case i == len(ids)-1 && more == 0:
			text.WriteString(" and ")
		default:
			text.WriteString(", ")
		}
		text.WriteString(shown(id))
	}
	if more > 0 {
		text.WriteString(" and " + strconv.Itoa(more) + " more")
	}
	return text.String()
}

// hintFor is who has to update, by who produces the surface.
func hintFor(direction string) string {
	if direction == Provided {
		return "This Omniview supplies this surface. Update Omniview."
	}
	return "The plugin writes what this Omniview reads. Update Omniview, or install a plugin built for it."
}

func allNegotiated(keys []string) bool {
	return len(keys) > 0 && !slices.ContainsFunc(keys, func(key string) bool { return !negotiatedKind(key) })
}

// orderedUses are the uses in ascending order of surface, as they are when the build wrote them; a list that is not is
// sorted as a copy.
func orderedUses(uses []Use) []Use {
	if slices.IsSortedFunc(uses, func(a, b Use) int { return strings.Compare(a.Surface, b.Surface) }) {
		return uses
	}
	sorted := slices.Clone(uses)
	slices.SortFunc(sorted, func(a, b Use) int { return strings.Compare(a.Surface, b.Surface) })
	return sorted
}

// orderedKeys are keys in ascending order, as a copy only when they are not.
func orderedKeys(keys []string) []string {
	if slices.IsSorted(keys) {
		return keys
	}
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	return sorted
}
