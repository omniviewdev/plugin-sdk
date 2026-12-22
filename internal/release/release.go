// Package release is the hand-run release of the SDK: the checks that stand between a version and a tag, the section of
// CHANGELOG.md that the contract snapshots write, and the index of the release. It is run by hack/release.sh and
// hack/proto-check.sh, by a person, never by a workflow.
//
// It is read-only. A dry run (the default) changes nothing, not a file, not a ref; --write adds one section to
// CHANGELOG.md and, with --index-out, writes the stamped index to a path that the caller names. It never commits, never
// tags and never pushes: it prints the annotated `git tag` and `git push` commands for the person who cuts the tag. It
// reads no credential and no environment other than git's own, and talks to the network only through `git fetch`.
package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// Reason is why a release was refused, in a fixed word.
type Reason string

// The reasons.
const (
	ReasonVersion     Reason = "version"       // The version is not a semantic version.
	ReasonDirty       Reason = "dirty"         // The tree has uncommitted or untracked files.
	ReasonBranch      Reason = "branch"        // The tree is not on main.
	ReasonNotAtOrigin Reason = "not-at-origin" // main is not at origin/main.
	ReasonNoPrevious  Reason = "no-previous"   // There is no previous tag, or the one named is not a release tag.
	ReasonExists      Reason = "exists"        // CHANGELOG.md has a section of the version that is not this tree's.
	ReasonNotGreater  Reason = "not-greater"   // The version is not above the previous tag and every other tag.
	ReasonMajorMoved  Reason = "major-moved"   // A surface major moved and the version does not break.
	ReasonContract    Reason = "contract"      // The contract rules fail against the previous tag.
)

// RefusalError is the error of a release that was refused. Its message says what to change; it holds no file content.
type RefusalError struct {
	Reason  Reason
	Message string
}

func (r *RefusalError) Error() string {
	return "release: refused (" + string(r.Reason) + "): " + r.Message
}

func refuse(reason Reason, format string, args ...any) error {
	return &RefusalError{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// ErrUsage is the error of arguments that are not a command.
var ErrUsage = errors.New("release: usage")

// Tools are the parts of a release that run other programs, so that a test can say what they answer.
type Tools struct {
	// ContractCheck runs the contract rules of the tree in dir against the snapshots of the previous tag.
	ContractCheck func(ctx context.Context, dir, previous string) error
}

// Options is one release.
type Options struct {
	// Dir is the root of the repository.
	Dir string
	// Version is the version to release, with or without the v.
	Version string
	// Previous names the tag to compare with; empty is the one git describe finds.
	Previous string
	// Write writes the CHANGELOG.md section; without it nothing is written.
	Write bool
	// IndexOut is where the stamped index is written, if it is.
	IndexOut string
	// Date is the date of the section, YYYY-MM-DD; empty is today in UTC.
	Date string
	// NoFetch skips `git fetch`, for a tree that is offline.
	NoFetch bool
	// Stdout receives what the release says.
	Stdout io.Writer
}

// Plan is what a release does, or would.
type Plan struct {
	Version    string
	Tag        string
	Previous   string
	Commit     string
	Section    string
	NoBaseline bool
	// InChangelog is whether CHANGELOG.md already holds this section, written by an earlier --write and merged.
	InChangelog bool
	TagCommand  string
	PushCommand string
}

const originMain = "origin/main"

// documentMode is the mode of the files that a release writes: public documents.
const documentMode = 0o644

// Run checks the release in this order, stopping at the first refusal, and each check only reads: the version; a clean
// tree; the branch main; origin/main fetched and the tree exactly at it; the previous tag, and the version above every
// tag; a major that moved needing a breaking version; the contract rules
// against the previous tag. Then it builds the section, writes what --write asks for and says what it did.
func Run(ctx context.Context, opts Options, tools Tools) (Plan, error) {
	target, ok := parseVersion(opts.Version)
	if !ok {
		return Plan{}, refuse(ReasonVersion,
			"%q is not a version: use MAJOR.MINOR.PATCH, with an optional -prerelease", opts.Version)
	}
	date, err := dateOf(opts.Date)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{Version: target.String(), Tag: "v" + target.String()}

	if plan.Commit, err = checkTree(ctx, opts); err != nil {
		return Plan{}, err
	}
	plan.Previous, err = previousTag(ctx, opts, target)
	if err != nil {
		return Plan{}, err
	}
	previous, _ := parseVersion(plan.Previous)

	snapshotsBefore, err := contractgen.ReadBaseline(ctx, opts.Dir, plan.Previous)
	if err != nil {
		return Plan{}, fmt.Errorf("release: the snapshots of %s cannot be read: %w", plan.Previous, err)
	}
	snapshotsNow, err := contractgen.CommittedSnapshots(os.DirFS(opts.Dir))
	if err != nil {
		return Plan{}, fmt.Errorf("release: the committed snapshots cannot be read: %w", err)
	}
	plan.NoBaseline = len(snapshotsBefore) == 0
	if moved(snapshotsBefore, snapshotsNow) && !target.breaks(previous) {
		return Plan{}, refuse(ReasonMajorMoved,
			"a surface major moved since %s, which is a break of the contract: %s is not a breaking version "+
				"(the major from 1.0.0, the minor in 0.x)",
			plan.Previous, plan.Tag)
	}
	if err = tools.ContractCheck(ctx, opts.Dir, plan.Previous); err != nil {
		return Plan{}, refuse(ReasonContract, "the contract rules fail against %s: %v", plan.Previous, err)
	}

	plan.Section = section(plan.Tag, date, plan.Previous, snapshotsBefore, snapshotsNow)
	plan.TagCommand = fmt.Sprintf("git tag -a %s %s -m %q", plan.Tag, plan.Commit, "plugin-sdk "+plan.Tag)
	plan.PushCommand = "git push origin " + plan.Tag

	if plan.InChangelog, err = settleChangelog(opts, plan); err != nil {
		return Plan{}, err
	}
	if opts.IndexOut != "" {
		if err = writeStampedIndex(opts.Dir, opts.IndexOut, plan); err != nil {
			return Plan{}, err
		}
	}
	say(opts, plan)
	return plan, nil
}

// settleChangelog is whether CHANGELOG.md already holds the section of this tree for the tag, and writes it when it
// does not and --write asks. A section that is there and says something else is a refusal: it was written by hand, or
// by another tree.
func settleChangelog(opts Options, plan Plan) (bool, error) {
	changelogPath := filepath.Join(opts.Dir, "CHANGELOG.md")
	existing, err := os.ReadFile(changelogPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("release: CHANGELOG.md cannot be read: %w", err)
	}
	if found, has := existingSection(string(existing), plan.Tag); has {
		if !sameBody(found, plan.Section) {
			return false, refuse(ReasonExists,
				"CHANGELOG.md has a section of %s that is not the contract changes of this tree: fix or remove it", plan.Tag)
		}
		return true, nil // The section is written and is right: the release is clear to tag.
	}
	if opts.Write {
		written := []byte(withSection(string(existing), plan.Section))
		if err = os.WriteFile(changelogPath, written, documentMode); err != nil { //nolint:gosec // A public document.
			return false, fmt.Errorf("release: CHANGELOG.md cannot be written: %w", err)
		}
	}
	return false, nil
}

// dateOf is the date of the section: the one given, checked, or today in UTC.
func dateOf(text string) (string, error) {
	if text == "" {
		return time.Now().UTC().Format(time.DateOnly), nil
	}
	if _, err := time.Parse(time.DateOnly, text); err != nil {
		return "", fmt.Errorf("%w: the date is YYYY-MM-DD", ErrUsage)
	}
	return text, nil
}

// checkTree refuses a tree that is not clean, not on main, or not exactly at origin/main, and returns the commit.
func checkTree(ctx context.Context, opts Options) (string, error) {
	status, err := git(ctx, opts.Dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", fmt.Errorf("release: %w", err)
	}
	if status != "" {
		return "", refuse(ReasonDirty, "the tree has uncommitted or untracked files; commit or remove them")
	}
	branch, err := git(ctx, opts.Dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || branch != "main" {
		return "", refuse(ReasonBranch, "release from the branch main (this tree is not on it)")
	}
	if !opts.NoFetch {
		if _, err = git(ctx, opts.Dir, "fetch", "--quiet", "origin", "main", "--tags"); err != nil {
			return "", fmt.Errorf("release: %w", err)
		}
	}
	head, err := git(ctx, opts.Dir, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("release: %w", err)
	}
	origin, err := git(ctx, opts.Dir, "rev-parse", "--verify", "--quiet", originMain+"^{commit}")
	if err != nil || origin != head {
		return "", refuse(ReasonNotAtOrigin, "main is not at %s: pull or push until it is", originMain)
	}
	return head, nil
}

// previousTag is the tag to compare with: the one given, or the one git describe finds, as a release tag that is there;
// and it refuses a version that is not above every tag of the repository, which a tag that exists already never is.
func previousTag(ctx context.Context, opts Options, target version) (string, error) {
	tagList, err := git(ctx, opts.Dir, "tag", "--list", "v*")
	if err != nil {
		return "", fmt.Errorf("release: %w", err)
	}
	tags := lines(tagList)

	previous := opts.Previous
	if previous == "" {
		found, describeErr := git(ctx, opts.Dir, "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*.[0-9]*.[0-9]*")
		if describeErr != nil {
			return "", refuse(ReasonNoPrevious, "no release tag is reachable from main; name one with --previous")
		}
		previous = highestAt(ctx, opts.Dir, found)
	}
	prev, ok := parseVersion(previous)
	if !ok || !strings.HasPrefix(previous, "v") || !slices.Contains(tags, previous) {
		return "", refuse(ReasonNoPrevious, "%q is not a release tag of this repository", previous)
	}
	for _, other := range tags {
		if v, valid := parseVersion(other); valid && strings.HasPrefix(other, "v") && v.compare(prev) > 0 {
			prev = v
		}
	}
	if target.compare(prev) <= 0 {
		return "", refuse(ReasonNotGreater, "v%s is not above the latest tag v%s", target, prev)
	}
	return previous, nil
}

// highestAt is the highest release tag that names the commit of tag: git describe finds one tag, and a commit may have
// more than one.
func highestAt(ctx context.Context, dir, tag string) string {
	best, bestVersion := tag, version{}
	if v, ok := parseVersion(tag); ok {
		bestVersion = v
	}
	out, err := git(ctx, dir, "tag", "--points-at", tag+"^{commit}", "--list", "v*")
	if err != nil {
		return best
	}
	for _, candidate := range lines(out) {
		if v, ok := parseVersion(candidate); ok && v.compare(bestVersion) > 0 {
			best, bestVersion = candidate, v
		}
	}
	return best
}

// writeStampedIndex writes the committed index with the version and the commit of this release in its build record. The
// committed file holds neither: it is generated from the tree, and a commit cannot hold its own hash.
func writeStampedIndex(dir, out string, plan Plan) error {
	data, err := os.ReadFile(filepath.Join(dir, "pkg", "contract", "index.json"))
	if err != nil {
		return fmt.Errorf("release: the committed index cannot be read: %w", err)
	}
	index, err := contract.ParseIndex(data)
	if err != nil {
		return fmt.Errorf("release: the committed index cannot be read: %w", err)
	}
	index.Build = contract.Build{Owner: contract.IndexOwnerSDK, Version: plan.Version, Commit: plan.Commit}
	stamped, err := contract.MarshalIndex(index)
	if err != nil {
		return fmt.Errorf("release: the index cannot be written: %w", err)
	}
	if err = os.WriteFile(out, stamped, documentMode); err != nil { //nolint:gosec // The release artifact is public.
		return fmt.Errorf("release: the index cannot be written: %w", err)
	}
	return nil
}

// say tells what the release did or would do, and the commands for the person who cuts the tag.
func say(opts Options, plan Plan) {
	out := opts.Stdout
	if out == nil {
		return
	}
	mode := "dry run: nothing is changed"
	if opts.Write || opts.IndexOut != "" {
		var wrote []string
		if opts.Write {
			wrote = append(wrote, "CHANGELOG.md")
		}
		if opts.IndexOut != "" {
			wrote = append(wrote, opts.IndexOut)
		}
		mode = "wrote " + strings.Join(wrote, " and ")
	}
	_, _ = fmt.Fprintf(out, "release %s (%s)\n", plan.Tag, mode)
	_, _ = fmt.Fprintf(out, "  previous tag  %s\n  commit        %s (%s)\n  contract      the rules pass against %s\n",
		plan.Previous, plan.Commit, originMain, plan.Previous)
	if plan.NoBaseline {
		_, _ = fmt.Fprintf(out, "  snapshots     %s holds none: every surface is new\n", plan.Previous)
	}
	_, _ = fmt.Fprintf(out, "\n%s\n", plan.Section)
	switch {
	case plan.InChangelog:
		_, _ = fmt.Fprintf(out, "CHANGELOG.md already has this section.\n\n")
	case !opts.Write:
		_, _ = fmt.Fprintf(out, "Add --write to put this section in CHANGELOG.md.\n\n")
	}
	_, _ = fmt.Fprintf(out, "This script never tags and never pushes. "+
		"To cut the tag, once the section is on main:\n  %s\n  %s\n", plan.TagCommand, plan.PushCommand)
}
