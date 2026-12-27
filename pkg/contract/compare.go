package contract

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file answers one question about two builds: is this build compatible with that one? The builds are two contract
// indexes, or two folders of snapshots (which hold the detail an index leaves out). What it reads comes from another
// build or from a plugin archive, so it is untrusted: a document is read through the strict reader and the size cap
// first; the id, the keys and the numbers of every surface are checked before anything is compared; a surface that
// fails a check is unreadable and is never called compatible; and no message holds a byte of the input, except an item
// key or a surface id that passed the checks, which is bounded, printable and made of the characters the format allows.

// Bounds that a document must meet to be compared, in addition to MaxIndexBytes for an index and MaxSnapshotBytes for
// a snapshot.
const (
	// MaxSurfaces is the most surfaces an index, or a folder of snapshots, may hold.
	MaxSurfaces = 1024
	// MaxItems is the most items one surface may hold.
	MaxItems = 16384
	// MaxFolderBytes is the most that the files of one folder of snapshots may hold together: the sizes that the
	// listing gives are added before any file is opened. The committed snapshots are about half a MiB.
	MaxFolderBytes = 4 << 20

	maxKinds        = 16
	maxMajorDigits  = 9
	maxKeyBytes     = 512
	maxIDBytes      = 128
	maxTextBytes    = 128
	maxRevision     = 1 << 30
	minCommitLength = 7
	maxCommitLength = 40
)

// Verdict is the answer for one surface, or for all of them.
type Verdict string

const (
	// VerdictCompatible: the same major, the same revision and the same items.
	VerdictCompatible Verdict = "compatible"
	// VerdictNewer: that build is ahead. It provides every item this one does, and more, at a later revision.
	VerdictNewer Verdict = "newer"
	// VerdictOlder: that build is behind. This one provides every item that one does, and more.
	VerdictOlder Verdict = "older"
	// VerdictMixed is for the whole comparison only: that build is ahead on some surfaces and behind on others.
	VerdictMixed Verdict = "mixed"
	// VerdictPartial: nothing seen is wrong, and what was seen is not all there is. Two indexes hold the structure of
	// a surface and not its detail, so without the digest of the whole item set on both sides they cannot say that
	// the detail is the same, nor, at a later revision, that it only grew. It is never compatible, newer or older on
	// that ground. A difference that was seen stays a difference: partial is only for what could not be seen. A row
	// whose digest is that of its own items (a surface with no detail) is complete and needs no file.
	VerdictPartial Verdict = "partial"
	// VerdictIncompatible: an item is missing where it must be, two builds disagree on what a revision holds, or the
	// majors differ. The surface names the item or the id.
	VerdictIncompatible Verdict = "incompatible"
	// VerdictUnreadable: what a build says of the surface could not be read or failed a check. It is never
	// compatible.
	VerdictUnreadable Verdict = "unreadable"
)

// Reason says why a surface got its verdict, in a fixed word.
type Reason string

const (
	// ReasonAdditions: one build has items that the other lacks, added at later revisions.
	ReasonAdditions Reason = "additions"
	// ReasonItemMissing: an item that one build lacks and must have at that revision.
	ReasonItemMissing Reason = "item-missing"
	// ReasonItemsDiffer: two builds at one revision hold different items.
	ReasonItemsDiffer Reason = "items-differ"
	// ReasonHistory: an item that the builds introduced at different revisions, or that is new and claims to be old.
	ReasonHistory Reason = "history"
	// ReasonRevision: a later revision that holds no item that an earlier one lacks.
	ReasonRevision Reason = "revision"
	// ReasonDetailDiffers: the structure is the same and the digests of the whole item sets are not.
	ReasonDetailDiffers Reason = "detail-differs"
	// ReasonNoDetail: an index has no digest, so the detail that it leaves out cannot be compared.
	ReasonNoDetail Reason = "no-detail"
	// ReasonDetailUnproven: the digests differ at a later revision, which says the detail is not the same and not that
	// it only grew: from indexes alone a detail item may have been removed or replaced. The snapshot files settle it.
	ReasonDetailUnproven Reason = "detail-unproven"
	// ReasonMajor: the other build has another major of the surface.
	ReasonMajor Reason = "major"
	// ReasonSurfaceAbsent: the other build has no such surface.
	ReasonSurfaceAbsent Reason = "surface-absent"
	// ReasonUnreadable: the surface failed a check.
	ReasonUnreadable Reason = "unreadable"
)

// SurfaceVerdict is the answer for one surface.
type SurfaceVerdict struct {
	// ID is the surface id, or empty when the id itself failed the checks and is not fit to be written down.
	ID      string
	Verdict Verdict
	Reason  Reason
	// Item is the item that the reason names, or empty. It passed the checks for an item key.
	Item string
}

// String writes the verdict on one line for a log: the id and the item in quotes, with anything that is not printable
// ASCII escaped, and the item cut at 128 bytes. An id and an item passed the checks of the format already; this is the
// second line, for a verdict that a caller built itself or a format that later allows more.
func (s SurfaceVerdict) String() string {
	out := string(s.Verdict)
	if s.Reason != "" {
		out += " (" + string(s.Reason) + ")"
	}
	if s.ID != "" {
		out += " " + strconv.QuoteToASCII(clip(s.ID, maxTextBytes))
	}
	if s.Item != "" {
		out += " " + strconv.QuoteToASCII(clip(s.Item, maxTextBytes))
	}
	return out
}

// clip cuts text at limit bytes, on a character boundary, and marks the cut.
func clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "") + "…"
}

// Report is the comparison of two builds.
type Report struct {
	// Surfaces are in ascending order of id; the surfaces that could not be named come last.
	Surfaces []SurfaceVerdict
	// Err is set when a document as a whole could not be read: the builds are then unreadable and Surfaces is empty.
	Err error
}

// Verdict is the answer for the two builds: unreadable if anything was, else incompatible if any surface is, else
// partial if any surface is, else mixed if the other build is ahead on some surfaces and behind on others, else newer,
// older or compatible.
func (r Report) Verdict() Verdict {
	if r.Err != nil {
		return VerdictUnreadable
	}
	var newer, older, incompatible, partial bool
	for _, surface := range r.Surfaces {
		switch surface.Verdict {
		case VerdictUnreadable:
			return VerdictUnreadable
		case VerdictIncompatible:
			incompatible = true
		case VerdictNewer:
			newer = true
		case VerdictOlder:
			older = true
		case VerdictPartial:
			partial = true
		case VerdictCompatible, VerdictMixed:
		}
	}
	switch {
	case incompatible:
		return VerdictIncompatible
	case partial:
		return VerdictPartial
	case newer && older:
		return VerdictMixed
	case newer:
		return VerdictNewer
	case older:
		return VerdictOlder
	}
	return VerdictCompatible
}

// ErrInvalid reports a document that is of the format and fails a check of what it says. The error holds the check and
// none of the document.
var ErrInvalid = errors.New("contract: the document fails a check of the format")

// ErrUnreadable reports a document that could not be read at all: it is not JSON of the format.
var ErrUnreadable = errors.New("contract: the document cannot be read")

func invalid(check string) error { return fmt.Errorf("%w: %s", ErrInvalid, check) }

// validKinds are the kinds that schema/contract/index/v1.json allows.
func validKind(kind string) bool {
	switch kind {
	case "schema", "proto", "wire-json", "header", "frame", "traits", "enum", "css", "ts", "shared-module", "protocol":
		return true
	}
	return false
}

func validDirection(direction string) bool {
	return direction == Provided || direction == Produced || direction == Both
}

// printableASCII is whether text is 1 to max bytes of the printable ASCII characters, space included.
func printableASCII(text string, limit int) bool {
	if len(text) == 0 || len(text) > limit {
		return false
	}
	for i := range len(text) {
		if text[i] < ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}

// validID is whether an id is owner/name@major, in the characters the schema allows.
func validID(id string) bool {
	if len(id) > maxIDBytes {
		return false
	}
	path, major, found := strings.Cut(id, "@")
	owner, name, slash := strings.Cut(path, "/")
	if !found || !slash || !validSegment(owner) || !validSegment(name) || major == "" {
		return false
	}
	if major != "0" && major[0] == '0' {
		return false
	}
	for i := range len(major) {
		if major[i] < '0' || major[i] > '9' {
			return false
		}
	}
	return len(major) <= maxMajorDigits
}

func validSegment(segment string) bool {
	if segment == "" {
		return false
	}
	for i := range len(segment) {
		c := segment[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// ValidKey is whether an item key is a kind prefix and a name: UTF-8, bounded, with no space, control or format
// character, which could hide text or move a cursor where the key is shown. A surface's snapshot and a plugin's
// facts list only such keys.
func ValidKey(key string) bool {
	if len(key) < 3 || len(key) > maxKeyBytes || !utf8.ValidString(key) {
		return false
	}
	kind, name, found := strings.Cut(key, ":")
	if !found || name == "" || kind == "" || kind[0] < 'a' || kind[0] > 'z' {
		return false
	}
	for i := range len(kind) {
		if c := kind[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return false
		}
	}
	return true
}

// ValidateSnapshot checks a snapshot file that another build wrote: its id, kinds, direction and native; its revision;
// its items, which are keys of the format, in ascending order with none twice, each introduced at a revision from 0
// to the snapshot's; and its digest, if it has one, which is that of its items. The error names the check and holds
// nothing of the snapshot.
func ValidateSnapshot(snapshot Snapshot) error { return validateSnapshot(snapshot, true) }

// validateSnapshot is ValidateSnapshot, or, for a surface of an index (full is false), the same without the check that
// the digest is that of the items: an index leaves detail out, and the digest is of all of it.
func validateSnapshot(snapshot Snapshot, full bool) error {
	switch {
	case !validID(snapshot.ID):
		return invalid("the id is not owner/name@major")
	case !printableASCII(snapshot.Native, maxTextBytes):
		return invalid("the native name is not printable text")
	case snapshot.Revision < 0 || snapshot.Revision > maxRevision:
		return invalid("the revision is out of range")
	case len(snapshot.Kind) == 0 || len(snapshot.Kind) > maxKinds:
		return invalid("the kind list is empty or too long")
	case !validDirection(snapshot.Direction):
		return invalid("the direction is not one the format names")
	case len(snapshot.Items) > MaxItems:
		return invalid("the surface holds too many items")
	case snapshot.Digest != "" && !validDigest(snapshot.Digest):
		return invalid("the digest is not a sha256 digest")
	}
	for i, kind := range snapshot.Kind {
		if !validKind(kind) || slices.Contains(snapshot.Kind[:i], kind) {
			return invalid("a kind is not one the format names, or is there twice")
		}
	}
	for i, item := range snapshot.Items {
		switch {
		case !ValidKey(item.Key):
			return invalid("an item key is not a kind prefix and a name")
		case item.Since < 0 || item.Since > snapshot.Revision:
			return invalid("an item is introduced at a revision the surface does not have")
		case i > 0 && snapshot.Items[i-1].Key >= item.Key:
			return invalid("the items are not in ascending order without repeats")
		}
	}
	if full && snapshot.Digest != "" && snapshot.Digest != ItemsDigest(snapshot.Items) {
		return invalid("the digest is not that of the items")
	}
	return nil
}

// validateHeader checks what an index says about itself, apart from its surfaces.
// ValidateIndexHeader is what a checker asks of the header of an index before it believes it: the format, a known
// owner, a printable version, a commit that is empty or a hex digest, and a bounded count of surfaces.
func ValidateIndexHeader(index Index) error { return validateHeader(index) }

// ValidateIndex is ValidateIndexHeader with each surface, and that no two have one id: what a check needs to believe
// every row of an index, whichever a plugin uses.
func ValidateIndex(index Index) error {
	if err := validateHeader(index); err != nil {
		return err
	}
	held := make(map[string]bool, len(index.Surfaces))
	for _, surface := range index.Surfaces {
		if held[surface.ID] {
			return invalid("two surfaces have one id")
		}
		held[surface.ID] = true
		if err := validateSnapshot(surface, false); err != nil {
			return err
		}
	}
	return nil
}

func validateHeader(index Index) error {
	switch {
	case index.Format != IndexFormat:
		return invalid("the format is not the contract index format")
	case index.Build.Owner != IndexOwnerSDK && index.Build.Owner != "host":
		return invalid("the owner is not one the format names")
	case !printableASCII(index.Build.Version, maxTextBytes):
		return invalid("the version is not printable text")
	case len(index.Surfaces) > MaxSurfaces:
		return invalid("the index holds too many surfaces")
	}
	if commit := index.Build.Commit; commit != "" {
		if len(commit) < minCommitLength || len(commit) > maxCommitLength || strings.Trim(commit, "0123456789abcdef") != "" {
			return invalid("the commit is not a hex digest")
		}
	}
	return nil
}

// side is what one build says, sorted into what could be read, what could not, and how many surfaces could not even be
// named.
type side struct {
	read       map[string]Snapshot
	unreadable map[string]bool
	unnamed    int
	// full is whether the snapshots hold every item, detail included (a folder of files), or the structure only (an
	// index).
	full bool
}

func newSide(full bool) *side {
	return &side{read: map[string]Snapshot{}, unreadable: map[string]bool{}, full: full}
}

func (s *side) add(snapshot Snapshot) {
	switch {
	case !validID(snapshot.ID):
		s.unnamed++
	case s.unreadable[snapshot.ID]:
	default:
		if _, twice := s.read[snapshot.ID]; twice || validateSnapshot(snapshot, s.full) != nil {
			delete(s.read, snapshot.ID)
			s.unreadable[snapshot.ID] = true
			return
		}
		s.read[snapshot.ID] = snapshot
	}
}

func (s *side) has(id string) bool { _, ok := s.read[id]; return ok || s.unreadable[id] }

// majorsOf are the majors that a side has of a surface name (owner/name).
func (s *side) majorsOf(name string) map[string]bool {
	majors := map[string]bool{}
	note := func(id string) {
		if prefix, major, _ := strings.Cut(id, "@"); prefix == name {
			majors[major] = true
		}
	}
	for id := range s.read {
		note(id)
	}
	for id := range s.unreadable {
		note(id)
	}
	return majors
}

// CompareIndexes compares two contract indexes: this build with that one. A header that fails its checks, or an index
// with too many surfaces, is an error and no surface is compared. The build's version and commit are not compared: they
// say what built the index and nothing of what it provides. See CompareSnapshots for the rules for one surface.
func CompareIndexes(this, that Index) Report {
	for _, index := range []Index{this, that} {
		if err := validateHeader(index); err != nil {
			return Report{Err: err}
		}
	}
	mine, theirs := newSide(false), newSide(false)
	for _, snapshot := range this.Surfaces {
		mine.add(snapshot)
	}
	for _, snapshot := range that.Surfaces {
		theirs.add(snapshot)
	}
	return compareSides(mine, theirs)
}

// CompareDocuments compares two index documents. Each is read through ParseIndex, which refuses what is above the size
// limit, what has a member the format does not name or twice or in another case, and what is not one JSON value; a
// document that is refused makes the whole comparison unreadable, with an error that holds none of it.
func CompareDocuments(this, that []byte) Report {
	first, err := ParseIndex(this)
	if err != nil {
		return Report{Err: unreadable(err)}
	}
	second, err := ParseIndex(that)
	if err != nil {
		return Report{Err: unreadable(err)}
	}
	return CompareIndexes(first, second)
}

// unreadable is the error for a document that was refused: the size limit, or a fixed sentence that holds none of the
// document.
func unreadable(err error) error {
	if errors.Is(err, ErrIndexTooLarge) {
		return ErrIndexTooLarge
	}
	return ErrUnreadable
}

// CompareFolders compares two folders of snapshot files, such as the snapshots/ folder of a build or of an archive: the
// snapshots hold every item, detail included, so no digest is needed. Each folder is listed to its end, and at most
// MaxSurfaces entries and MaxFolderBytes (by the sizes of the listing) are accepted; more is an error and no surface
// is compared. Only a regular file is opened, so an entry that is a link, a pipe or a directory is an unreadable
// surface (named, if its name is that of a snapshot) and is never opened. A file is read through the limit of
// ReadSnapshot and what is left of MaxFolderBytes; a file that cannot be read, or fails the checks, is an unreadable
// surface; a file that only one folder has is an absent surface. A folder on disk is to be opened with
// CompareDirectories, which also keeps a link from leading out of it.
func CompareFolders(this, that fs.FS) Report {
	folders := [2]fs.FS{this, that}
	sides := [2]*side{newSide(true), newSide(true)}
	var listed [2]map[string]bool
	names := map[string]bool{}
	for i, folder := range folders {
		entries, err := listFolder(folder)
		if err != nil {
			return Report{Err: err}
		}
		listed[i] = sides[i].sort(entries)
		for id := range listed[i] {
			names[id] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for id := range names {
		sorted = append(sorted, id)
	}
	slices.Sort(sorted)
	remaining := [2]int{MaxFolderBytes, MaxFolderBytes}
	for _, id := range sorted {
		for i, folder := range folders {
			if listed[i][id] {
				remaining[i] -= readInto(sides[i], folder, id, remaining[i])
			}
		}
	}
	return compareSides(sides[0], sides[1])
}

// sort sorts the entries of a listing into the side: an entry that is not named like a snapshot file is counted and
// not named, one that is named like one and is not a regular file is an unreadable surface and is never opened, and
// the rest are returned, by surface id, to be read.
func (s *side) sort(entries []fs.DirEntry) map[string]bool {
	toRead := map[string]bool{}
	for _, entry := range entries {
		id, ok := idFromFile(entry.Name())
		switch {
		case !ok:
			s.unnamed++
		case !entry.Type().IsRegular():
			s.unreadable[id] = true
		default:
			toRead[id] = true
		}
	}
	return toRead
}

// readInto reads the snapshot of an id from a folder into a side, through a limit of what is left to read of the
// folder, and returns the bytes read.
func readInto(s *side, folder fs.FS, id string, remaining int) int {
	snapshot, read, err := readSnapshot(folder, id, min(MaxSnapshotBytes, remaining))
	if err != nil || validateSnapshot(snapshot, true) != nil {
		s.unreadable[id] = true
		return read
	}
	s.read[id] = snapshot
	return read
}

// listFolder lists a folder of snapshot files to its end, and takes at most MaxSurfaces entries and MaxFolderBytes of
// regular files: one call of ReadDir may return fewer entries than there are.
func listFolder(folder fs.FS) ([]fs.DirEntry, error) {
	dir, err := folder.Open(".")
	if err != nil {
		return nil, ErrUnreadable
	}
	defer dir.Close()
	lister, ok := dir.(fs.ReadDirFile)
	if !ok {
		return nil, ErrUnreadable
	}
	var entries []fs.DirEntry
	for len(entries) <= MaxSurfaces {
		batch, readErr := lister.ReadDir(MaxSurfaces + 1 - len(entries))
		entries = append(entries, batch...)
		if errors.Is(readErr, io.EOF) || (readErr == nil && len(batch) == 0) {
			break
		}
		if readErr != nil {
			return nil, ErrUnreadable
		}
	}
	if len(entries) > MaxSurfaces {
		return nil, invalid("the folder holds too many files")
	}
	var total int64
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil, ErrUnreadable
		}
		if total += info.Size(); total > MaxFolderBytes {
			return nil, invalid("the files of the folder are larger than the limit together")
		}
	}
	return entries, nil
}

// idFromFile is the surface id of a snapshot file name, the inverse of SnapshotFile.
func idFromFile(name string) (string, bool) {
	base, found := strings.CutSuffix(name, ".json")
	owner, rest, split := strings.Cut(base, "__")
	if !found || !split {
		return "", false
	}
	id := owner + "/" + rest
	if SnapshotFile(id) != name || !validID(id) {
		return "", false
	}
	return id, true
}

func compareSides(this, that *side) Report {
	ids := map[string]bool{}
	for _, s := range []*side{this, that} {
		for id := range s.read {
			ids[id] = true
		}
		for id := range s.unreadable {
			ids[id] = true
		}
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	slices.Sort(sorted)

	var report Report
	for _, id := range sorted {
		report.Surfaces = append(report.Surfaces, compareSurface(id, this, that))
	}
	for range this.unnamed + that.unnamed {
		report.Surfaces = append(report.Surfaces, SurfaceVerdict{Verdict: VerdictUnreadable, Reason: ReasonUnreadable})
	}
	return report
}

func compareSurface(id string, this, that *side) SurfaceVerdict {
	if this.unreadable[id] || that.unreadable[id] {
		return SurfaceVerdict{ID: id, Verdict: VerdictUnreadable, Reason: ReasonUnreadable}
	}
	mine, inThis := this.read[id]
	theirs, inThat := that.read[id]
	if inThis && inThat {
		return compareSnapshots(mine, theirs, this.full && that.full)
	}
	name, major, _ := strings.Cut(id, "@")
	absent, present, ahead := that, this, VerdictOlder
	if inThat {
		absent, present, ahead = this, that, VerdictNewer
	}
	// The other build has a major of this surface that this one lacks: they disagree on the major, which is not a
	// matter of one being behind.
	for other := range absent.majorsOf(name) {
		if other != major && !present.has(name+"@"+other) {
			return SurfaceVerdict{ID: id, Verdict: VerdictIncompatible, Reason: ReasonMajor}
		}
	}
	return SurfaceVerdict{ID: id, Verdict: ahead, Reason: ReasonSurfaceAbsent}
}

// CompareSnapshots compares one surface of this build with the same surface of that one. The snapshots are checked
// first, and a snapshot that fails is unreadable, as is a pair that is not of one id. Then, in this order:
//
//   - an item that both have, introduced at a different revision, is incompatible (history);
//   - at one revision, the same items are compatible, and different items are incompatible: two builds that each added
//     something at that revision;
//   - at a later revision on that side, an item that this has and that lacks is incompatible (it left, which needs a
//     new major); otherwise that is newer, if each item that is new there says it was introduced after this revision;
//   - at an earlier revision on that side, the same, the other way round, and the verdict is older.
//
// A later revision that adds no item is incompatible too: a revision moves only when items are added. The item that a
// verdict names is the first, in ascending key order, that breaks the rule.
func CompareSnapshots(this, that Snapshot) SurfaceVerdict { return compareSnapshots(this, that, true) }

// detailState is what a comparison knows of the detail, which an index leaves out.
type detailState int

const (
	// detailSeen: the items hold all the detail.
	detailSeen detailState = iota
	detailSame
	detailChanged
	detailUnknown
)

// detailOf is what two snapshots say of their detail: seen when they are full, or when each row's digest is that of
// the items the row holds (the surface has no detail items, so the row is complete), else what their digests say.
func detailOf(this, that Snapshot, full bool) detailState {
	switch {
	case full || (complete(this) && complete(that)):
		return detailSeen
	case this.Digest == "" || that.Digest == "":
		return detailUnknown
	case this.Digest == that.Digest:
		return detailSame
	}
	return detailChanged
}

// complete is whether the digest of a snapshot is that of its own items: it has every item it provides.
func complete(snapshot Snapshot) bool {
	return snapshot.Digest != "" && snapshot.Digest == ItemsDigest(snapshot.Items)
}

// compareSnapshots is CompareSnapshots for two snapshots that are full (hold every item) or are rows of an index. For
// a row the structure is compared as for a file, and the digests stand for the detail: the same digest is the same
// detail, another is changed detail, and a missing one is detail that is not known, which no verdict of compatible,
// newer or older can rest on.
func compareSnapshots(this, that Snapshot, full bool) SurfaceVerdict {
	unreadableVerdict := SurfaceVerdict{Verdict: VerdictUnreadable, Reason: ReasonUnreadable}
	if validateSnapshot(this, full) != nil || validateSnapshot(that, full) != nil || this.ID != that.ID {
		if validID(this.ID) && this.ID == that.ID {
			unreadableVerdict.ID = this.ID
		}
		return unreadableVerdict
	}
	onlyThis, onlyThat, history := diffItems(this.Items, that.Items)
	verdict := func(v Verdict, reason Reason, key string) SurfaceVerdict {
		return SurfaceVerdict{ID: this.ID, Verdict: v, Reason: reason, Item: key}
	}
	if history != "" {
		return verdict(VerdictIncompatible, ReasonHistory, history)
	}
	detail := detailOf(this, that, full)
	switch {
	case this.Revision == that.Revision:
		if key := firstOf(onlyThis, onlyThat); key != "" {
			return verdict(VerdictIncompatible, ReasonItemsDiffer, key)
		}
		switch detail {
		case detailChanged:
			return verdict(VerdictIncompatible, ReasonDetailDiffers, "")
		case detailUnknown:
			return verdict(VerdictPartial, ReasonNoDetail, "")
		case detailSeen, detailSame:
		}
		return verdict(VerdictCompatible, "", "")
	case that.Revision > this.Revision:
		return ahead(verdict, VerdictNewer, this.Revision, onlyThis, onlyThat, detail)
	}
	return ahead(verdict, VerdictOlder, that.Revision, onlyThat, onlyThis, detail)
}

// ahead is the verdict when one build, the behind one, is at revision behind: the ahead build must have every item of
// the behind one (missing is what the behind one has and the ahead one lacks), and each item that only the ahead one
// has must say it was introduced after the behind revision. A revision that adds no item the comparison can see is
// one that added detail, which only a changed digest says.
func ahead(
	verdict func(Verdict, Reason, string) SurfaceVerdict, v Verdict, behind int, missing, added []Item, detail detailState,
) SurfaceVerdict {
	if len(missing) > 0 {
		return verdict(VerdictIncompatible, ReasonItemMissing, missing[0].Key)
	}
	for _, item := range added {
		if item.Since <= behind {
			return verdict(VerdictIncompatible, ReasonHistory, item.Key)
		}
	}
	switch {
	case detail == detailUnknown:
		return verdict(VerdictPartial, ReasonNoDetail, "")
	case detail == detailChanged:
		// The digests differ, which says that the detail is not the same and not that it only grew.
		return verdict(VerdictPartial, ReasonDetailUnproven, "")
	case len(added) == 0:
		return verdict(VerdictIncompatible, ReasonRevision, "")
	case detail == detailSame:
		return verdict(VerdictIncompatible, ReasonDetailDiffers, "")
	}
	return verdict(v, ReasonAdditions, "")
}

// diffItems merges two ascending lists: the items only the first has, the items only the second has, and the first
// key that both have with a different revision.
func diffItems(this, that []Item) ([]Item, []Item, string) {
	var onlyThis, onlyThat []Item
	var history string
	i, j := 0, 0
	for i < len(this) || j < len(that) {
		switch {
		case j == len(that) || (i < len(this) && this[i].Key < that[j].Key):
			onlyThis = append(onlyThis, this[i])
			i++
		case i == len(this) || that[j].Key < this[i].Key:
			onlyThat = append(onlyThat, that[j])
			j++
		default:
			if history == "" && this[i].Since != that[j].Since {
				history = this[i].Key
			}
			i++
			j++
		}
	}
	return onlyThis, onlyThat, history
}

// firstOf is the smaller key of the first item of each list, or empty when both are empty.
func firstOf(a, b []Item) string {
	switch {
	case len(a) == 0 && len(b) == 0:
		return ""
	case len(a) == 0:
		return b[0].Key
	case len(b) == 0:
		return a[0].Key
	}
	return min(a[0].Key, b[0].Key)
}
