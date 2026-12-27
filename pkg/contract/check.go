package contract

import (
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The facts check, tier 1: does this build of Omniview, or of the SDK, offer what this plugin says it uses. It is the
// check that every gate runs (install, load, auto-update, the listing, `ov plugin verify`), so it is cheap and total:
//
//   - The input is untrusted. A facts document is read through ParseFacts (size cap, strict members, required
//     members, bounded counts); the index is checked for the rows that the facts use; every name that a report shows
//     passed the format's checks and is shown escaped and cut.
//   - It reads nothing but its arguments: no file, no network. The embedded index and snapshots are memory, and each
//     is parsed once per process.
//   - The answer is conservative. A surface or item the index lacks, another major, and a revision above the build's
//     are errors, and an error fails the verdict; a plugin with no facts, an index that cannot be believed and an
//     item that
//     cannot be resolved are not the plugin's fault and are not refused, but they are never a pass: the verdict is
//     unverified and a finding says why.
//
// Who produces and who consumes a surface (its direction) does not change a verdict: a host that is older than the
// plugin cannot serve what the plugin asks for, and cannot read what the plugin writes, so both are errors, and a
// build that is newer than the plugin is compatible, because additions never break (change control, PR 19). The
// direction chooses the hint: who has to update. The one exception is a trait that the index marks as negotiated
// (negotiated:trait:<name>, written by the generator from the code that knows): a host announces it and a plugin
// states it only in answer, so a plugin that lists one the build lacks loses that feature and loads, and the finding
// is a warning. The marker is read from the SDK index of this build, never inferred from the prefix of a key: a
// capability is never negotiated, and a trait that no index marks is an error.
//
// The other exception is a surface whose row, in the index that is given, holds negotiated:additions: that build leaves
// out what it does not know of the surface, so a higher revision and an item it lacks (K003, K004) are warnings.
// Another major (K002) stays an error.

// tier is the tier of the facts check.
const tier = 1

// additionsKey marks, as an item of an index row, a surface of which the build leaves out what it does not know.
const additionsKey = NegotiatedKind + ":additions"

// hostOwner is the owner of an app's own surfaces and of its index.
const hostOwner = "host"

// stageContract is the stage of the findings of this check.
const stageContract = "contract"

// maxListed is how many ids a message lists before it counts the rest.
const maxListed = 4

// unknownText stands in a report where the subject or the target cannot be written as it was given.
const unknownText = "unknown"

// sdkMarkers are the negotiated markers of this build's SDK index, by surface id: the keys of the items that it marks.
//
//nolint:gochecknoglobals // The once of the markers.
var sdkMarkers = sync.OnceValue(func() map[string]map[string]bool {
	markers := map[string]map[string]bool{}
	index, err := SDKIndex()
	if err != nil {
		return markers
	}
	for _, row := range index.Surfaces {
		for _, it := range row.Items {
			if marked, isMarker := strings.CutPrefix(it.Key, NegotiatedKind+":"); isMarker {
				if markers[row.ID] == nil {
					markers[row.ID] = map[string]bool{}
				}
				markers[row.ID][marked] = true
			}
		}
	}
	return markers
})

// markedNegotiated is whether the SDK index of this build marks the item of the surface as negotiated.
func markedNegotiated(surface, key string) bool { return sdkMarkers()[surface][key] }

// CheckDocument checks the facts file of a plugin archive against an index. document is the bytes of contract.json, or
// nil when the archive has none, which is K007 and not a refusal. A file that is there and cannot be read, an empty
// one included, fails the verdict (contract.facts-invalid): the archive is defective. The Fit is then unknown, so a
// host does not refuse it. subject names the plugin for a report
// that has no readable facts; it is written only if it is fit to be.
func CheckDocument(subject Plugin, document []byte, index Index) VerifyReport {
	return checkDocument(subject, document, index, embeddedDetails)
}

// CheckDocumentWithFolder is CheckDocument for a host that holds the snapshot files of its own surfaces in folder,
// which it reads as CheckWithFolder does. A file that is there and cannot be read is the same refusal, never the
// unverified of an archive with no facts.
func CheckDocumentWithFolder(subject Plugin, document []byte, index Index, folder fs.FS) VerifyReport {
	return checkDocument(subject, document, index, hostDetails(folder))
}

func checkDocument(subject Plugin, document []byte, index Index, details detailSource) VerifyReport {
	if document == nil {
		return check(NoFacts(subject), index, details)
	}
	facts, err := ParseFacts(document)
	if err != nil {
		report := newReport(subject, index)
		return report.Add(stageFinding(RuleFactsInvalid))
	}
	return check(facts, index, details)
}

// Check checks facts against an index and reports, per surface the plugin uses:
//
//	K001  the index has no such surface (under any major)
//	K002  the index has the surface at other majors only
//	K003  the plugin needs a revision above the index's (a plugin that is newer than the build)
//	K004  an item that the plugin lists is not in the index at that major
//
// and K007 for facts that are absent. A detail item (a field, a value, a reservation, a JSON property, a member of a
// type) is not in an index; it is looked up in the snapshot of the build that the row describes, which Check has for
// the surfaces of this SDK build (the row must be that build's: the same revision and digest); a host that has its own
// surfaces passes their snapshots to CheckWithFolder. Where no snapshot stands in, the item is unverifiable, a finding
// of its own that makes the verdict unverified: it is never passed. Facts that fail ValidateFacts are a refusal of
// their own; an index row that cannot be believed is the checker's failure (contract.index-invalid), a warning with the
// verdict unverified. The findings are ordered by surface, then K003 before the items, items in ascending order, errors
// before the rest, at most MaxFindings of them, the notice that says more were left out included.
func Check(facts Facts, index Index) VerifyReport { return check(facts, index, embeddedDetails) }

// CheckWithFolder is Check for a host that holds the snapshot files of its own surfaces in folder, such as one it
// embeds. A detail item is looked up in the snapshot of this SDK build where that is the one its row describes, and
// else in folder; either is used only if it has the row's revision and digest, and its own digest is right. folder is
// the folder of the snapshot files themselves (for an embedded tree, fs.Sub(files, "snapshots")): one that holds them
// anywhere else resolves nothing, and the items are unverifiable. It is read as ReadSnapshot reads one, at most
// MaxFolderBytes in all, and each call reads it again. A directory on disk is given as RootedFolder.
//
// CheckWithSnapshots, which takes a directory, does not look in the embedded snapshots.
func CheckWithFolder(facts Facts, index Index, folder fs.FS) VerifyReport {
	return check(facts, index, hostDetails(folder))
}

// CheckWithSnapshots is Check with the snapshot files of the build that the index describes, in a directory on disk
// (a host's, an archive's). The directory is opened as a root and read as CompareDirectories reads one: an entry that
// is not a regular file (a link, a pipe, a device) is refused before it is opened, a file is opened without blocking,
// nothing leads out of the directory, and at most MaxFolderBytes are read in all. A snapshot is read only for a
// surface that has a detail item, and is used only if it is the one the row describes: the same revision and digest,
// and its own digest right. Anything else, a directory that cannot be opened included, leaves the item unverifiable.
//
// Only the directory is looked in: unlike CheckWithFolder, it does not answer a row of this SDK build from the embedded
// snapshots, so the directory is to hold those too. An index that merges a host's rows with the SDK's, with a directory
// of the host's snapshots only, goes to CheckWithFolder with RootedFolder.
func CheckWithSnapshots(facts Facts, index Index, dir string) VerifyReport {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return check(facts, index, noDetails)
	}
	defer root.Close()
	return check(facts, index, folderDetails(rootFolder{root}))
}

// noDetails is the source that has no snapshot.
func noDetails(Snapshot) (Snapshot, bool) { return Snapshot{}, false }

// detailSource gives the snapshot of the build that a row describes, if it has it.
type detailSource func(row Snapshot) (Snapshot, bool)

func check(facts Facts, index Index, details detailSource) VerifyReport {
	report := newReport(facts.Plugin, index)
	if facts.Format == "" {
		return report.Add(stageFinding("K007"))
	}
	if err := ValidateFacts(facts); err != nil {
		return report.Add(stageFinding(RuleFactsInvalid))
	}
	if err := validateHeader(index); err != nil {
		return report.Add(stageFinding(RuleIndexInvalid))
	}
	c := collector{}
	ref := newReference(index, details)
	for _, use := range orderedUses(facts.Uses) {
		if !ref.check(&c, use) {
			return report.Add(stageFinding(RuleIndexInvalid))
		}
	}
	report.Findings = c.findings()
	report.Verdict = c.verdict()
	report.Fit, report.Reason = c.fit()
	return report
}

// matches is whether a snapshot is the one a row describes: the same revision and digest, and a digest that is that
// of its own items.
func matches(snapshot, row Snapshot) bool {
	return row.Digest != "" && snapshot.Revision == row.Revision && snapshot.Digest == row.Digest &&
		validateSnapshot(snapshot, true) == nil
}

// embeddedSnapshots caches the parsed embedded snapshots by surface id: at most the surfaces of the table.
var embeddedSnapshots sync.Map //nolint:gochecknoglobals // The cache of the embedded snapshots.

// embeddedDetails is the source of Check: the embedded snapshot of the row's surface, if the row is that build's.
func embeddedDetails(row Snapshot) (Snapshot, bool) {
	if row.Digest == "" {
		return Snapshot{}, false
	}
	cached, found := embeddedSnapshots.Load(row.ID)
	if !found {
		snapshot, err := EmbeddedSnapshot(row.ID)
		if err != nil || validateSnapshot(snapshot, true) != nil {
			return Snapshot{}, false // Not cached: an id of the facts that is not a surface costs nothing to keep.
		}
		cached, _ = embeddedSnapshots.LoadOrStore(row.ID, snapshot)
	}
	snapshot, _ := cached.(Snapshot)
	return snapshot, matches(snapshot, row)
}

// hostDetails is the source of CheckWithFolder: the embedded snapshot of the row if the row is this build's, else the
// folder's.
func hostDetails(folder fs.FS) detailSource {
	host := folderDetails(folder)
	return func(row Snapshot) (Snapshot, bool) {
		if snapshot, found := embeddedDetails(row); found {
			return snapshot, true
		}
		return host(row)
	}
}

// folderDetails reads the files of a folder, within MaxFolderBytes in all: the source of CheckWithSnapshots and, behind
// the embedded snapshots, of CheckWithFolder.
func folderDetails(folder fs.FS) detailSource {
	budget := MaxFolderBytes
	return func(row Snapshot) (Snapshot, bool) {
		if row.Digest == "" || budget <= 0 {
			return Snapshot{}, false
		}
		snapshot, read, err := readSnapshot(folder, row.ID, min(MaxSnapshotBytes, budget))
		budget -= read
		if err != nil || !matches(snapshot, row) {
			return Snapshot{}, false
		}
		return snapshot, true
	}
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
		Findings: []Finding{}, Fit: FitUnknown,
	}
}

// stageFinding is the finding of a rule whose sentence has nothing to fill in.
func stageFinding(id string) Finding {
	rule, _ := LookupRule(id)
	return Finding{Stage: stageContract, Rule: id, Severity: rule.Severity, Message: rule.Sentence}
}

// collector keeps the findings of a report, bounded: errors and the rest each up to MaxFindings, however many there
// are, a count of what did not fit, and whether any finding was an error or left the plugin unverified, which the
// verdict is made from whatever was kept.
type collector struct {
	errs, rest []Finding
	left       int
	failed     bool
	unverified bool
	// The first thing that each kind of error was of: a newer build would have it, an older one would, or nothing
	// says which.
	newer, older, silent string
}

// lean keeps which way an error points: FitTooNew, FitTooOld or FitMissing.
func (c *collector) lean(way Fit, reason string) {
	first := &c.silent
	switch way {
	case FitTooNew:
		first = &c.newer
	case FitTooOld:
		first = &c.older
	case FitFits, FitMissing, FitUnknown:
	}
	if *first == "" {
		*first = reason
	}
}

// fit is which way the findings say the plugin does not fit, and what decided it.
func (c *collector) fit() (Fit, string) {
	switch {
	case !c.failed && c.unverified:
		return FitUnknown, ""
	case !c.failed:
		return FitFits, ""
	case c.newer != "" && c.older == "":
		return FitTooNew, c.newer
	case c.older != "" && c.newer == "":
		return FitTooOld, c.older
	case c.silent != "":
		return FitMissing, c.silent
	case c.newer != "":
		return FitMissing, c.newer
	}
	return FitUnknown, "" // No error says anything about this build.
}

func (c *collector) add(finding Finding) {
	c.unverified = c.unverified || unverifying(finding.Rule)
	if finding.Severity == SeverityError {
		c.failed = true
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

func (c *collector) verdict() VerifyVerdict {
	switch {
	case c.failed:
		return VerifyFail
	case c.unverified:
		return VerifyUnverified
	}
	return VerifyPass
}

// findings are the errors, then the rest, within the one bound of the report.
func (c *collector) findings() []Finding {
	all := make([]Finding, 0, len(c.errs)+len(c.rest)+1)
	all = append(all, c.errs...)
	all = append(all, c.rest...)
	if c.left > 0 {
		all = append(all, truncation(c.left))
	}
	return bound(all)
}

// reference is an index as the check reads it: its rows by id, and, when a surface is missing, its majors by name.
type reference struct {
	index   Index
	rows    map[string]int
	majors  map[string][]string
	details detailSource
}

func newReference(index Index, details detailSource) *reference {
	rows := make(map[string]int, len(index.Surfaces))
	for i, row := range index.Surfaces {
		if _, twice := rows[row.ID]; twice {
			rows[row.ID] = -1 // Two rows of one id: neither can be believed.
		} else {
			rows[row.ID] = i
		}
	}
	return &reference{index: index, rows: rows, details: details}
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

// hasKey is whether an ascending list of items has the key.
func hasKey(items []Item, key string) bool {
	_, found := slices.BinarySearchFunc(items, key, func(it Item, key string) int { return strings.Compare(it.Key, key) })
	return found
}

// check adds the findings of one use. It is false when the index row for the surface cannot be believed.
func (r *reference) check(c *collector, use Use) bool {
	at, found := r.rows[use.Surface]
	if !found {
		c.add(r.missing(c, use))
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
	leftOut := hasKey(row.Items, additionsKey)
	if use.Required > row.Revision {
		finding := Finding{
			Stage: stageContract, Rule: "K003", Severity: SeverityError, Surface: use.Surface, Hint: hint,
			Message: sentence("K003", "surface", shown(use.Surface), "n", strconv.Itoa(use.Required),
				"m", strconv.Itoa(row.Revision)),
		}
		if leftOut || lostNegotiated(use.Surface, row, items) {
			finding.Severity = SeverityWarning
		} else {
			c.lean(FitTooNew, shown(use.Surface)+" needs "+strconv.Itoa(use.Required)+", has "+strconv.Itoa(row.Revision))
		}
		c.add(finding)
	}
	view := detailView{source: r.details, row: row}
	unverifiable := 0
	for _, key := range items {
		switch {
		case IsDetail(key):
			snapshot, resolved := view.snapshot()
			if !resolved {
				unverifiable++
				continue
			}
			if hasKey(snapshot.Items, key) {
				continue
			}
		case hasKey(row.Items, key):
			continue
		}
		finding := Finding{
			Stage: stageContract, Rule: "K004", Severity: SeverityError, Surface: use.Surface, Item: key, Hint: hint,
			Message: sentence("K004", "item", shown(key), "surface", shown(use.Surface)),
		}
		if leftOut || markedNegotiated(use.Surface, key) {
			finding.Severity = SeverityWarning
		} else {
			// A name that a later revision has is told by the K003 of its surface; on its own it says no way.
			c.lean(FitMissing, shown(key)+" is not in "+shown(use.Surface))
		}
		c.add(finding)
	}
	if unverifiable > 0 {
		finding := stageFinding(RuleDetailUnverifiable)
		finding.Surface = use.Surface
		finding.Message = sentence(RuleDetailUnverifiable, "count", countOf(unverifiable), "surface", shown(use.Surface))
		c.add(finding)
	}
	return true
}

// countOf writes a number of items.
func countOf(n int) string {
	if n == 1 {
		return "1 item"
	}
	return strconv.Itoa(n) + " items"
}

// lostNegotiated is whether the plugin lists items and every one is a feature the build lacks that the SDK index
// marks as negotiated: the plugin then loses those features and loads. One item that is not (or that the build has,
// which makes the claim of a newer revision an inflated one) leaves the finding an error.
func lostNegotiated(surface string, row Snapshot, items []string) bool {
	for _, key := range items {
		if !markedNegotiated(surface, key) || hasKey(row.Items, key) {
			return false
		}
	}
	return len(items) > 0
}

// detailView resolves the detail items of one use against the snapshot of the row, at most once.
type detailView struct {
	source   detailSource
	row      Snapshot
	resolved bool
	have     bool
	found    Snapshot
}

// snapshot is the snapshot that holds the detail of the row, if there is one: the row itself when it holds every item
// (its digest is that of its own items), else the one the source has for the row.
func (v *detailView) snapshot() (Snapshot, bool) {
	if !v.resolved {
		v.resolved = true
		if complete(v.row) {
			v.found, v.have = v.row, true
		} else {
			v.found, v.have = v.source(v.row)
		}
	}
	return v.found, v.have
}

// missing is the finding for a surface that the index lacks: K002 when it has the name at other majors, else K001. A
// major above all of those the index has is of a newer build, one below all of them of an older one.
func (r *reference) missing(c *collector, use Use) Finding {
	name, _, _ := strings.Cut(use.Surface, "@")
	have := r.majorsOf(name)
	if len(have) == 0 {
		// Only the app's own surfaces and the SDK's are in an index: another plugin's says nothing about this build.
		if owner, _, _ := strings.Cut(use.Surface, "/"); owner == hostOwner || owner == IndexOwnerSDK {
			c.lean(FitMissing, shown(use.Surface)+" is not here")
		}
		return Finding{
			Stage: stageContract, Rule: "K001", Severity: SeverityError, Surface: use.Surface,
			Message: sentence("K001", "surface", shown(use.Surface)),
		}
	}
	way := FitMissing
	switch {
	case !validID(use.Surface):
	case compareMajors(use.Surface, have[len(have)-1]) > 0:
		way = FitTooNew
	case compareMajors(use.Surface, have[0]) < 0:
		way = FitTooOld
	}
	c.lean(way, shown(use.Surface)+", has "+list(have))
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
