// Package release is the hand-run release of the SDK: the checks that stand between a version and a tag, the section of
// CHANGELOG.md that the contract snapshots write, and the index of the release. It is run by hack/release.sh and
// hack/proto-check.sh, by a person, never by a workflow.
//
// It is read-only. A dry run (the default) changes nothing, not a file, not a ref; --write adds one section to
// CHANGELOG.md and moves the package versions of the templates to the newest of their line, and, with --index-out,
// writes the stamped index to a path that the caller names. It never commits, never tags and never pushes: it prints
// the annotated `git tag` and `git push` commands for the person who cuts the tag. It reads no credential and no
// environment other than git's own, and talks to the network through `git fetch`, `npm view` and the check of the
// templates (hack/templates-check.sh), which installs a plugin from npm.
package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
)

// Reason is why a release was refused, in a fixed word.
type Reason string

// The reasons.
const (
	ReasonSemver      Reason = "version"       // The version is not a semantic version.
	ReasonDirty       Reason = "dirty"         // The tree has uncommitted or untracked files.
	ReasonBranch      Reason = "branch"        // The tree is not on main.
	ReasonNotAtOrigin Reason = "not-at-origin" // main is not at origin/main.
	ReasonNoPrevious  Reason = "no-previous"   // There is no previous tag, or the one named is not a release tag.
	ReasonExists      Reason = "exists"        // CHANGELOG.md has a section of the version that is not this tree's.
	ReasonNotGreater  Reason = "not-greater"   // The version is not above the previous tag and every other tag.
	ReasonMajorMoved  Reason = "major-moved"   // A surface major moved and the version does not break.
	ReasonCheck       Reason = "check"         // The proto check fails against the latest tag.
	ReasonPath        Reason = "path"          // A file that the release would write is not one that it may write.
	ReasonPins        Reason = "pins"          // What the templates pin is gone, old, unfit or unknown.
	ReasonReleased    Reason = "released"      // internal/compat lacks the files of the latest release.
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

// Options is one release.
type Options struct {
	// Dir is the root of the repository.
	Dir string
	// Version is the version to release, with or without the v.
	Version string
	// Previous names the tag that the CHANGELOG section compares with; empty is the one git describe finds. It is an
	// additional comparison: the checks that gate the release, and the breaking level of the version, are always
	// against the latest release tag.
	Previous string
	// Write writes the CHANGELOG.md section, the package versions of the templates and the files of the latest release
	// in internal/compat/released; without it nothing is written.
	Write bool
	// IndexOut is where the stamped index is written, if it is: a file that does not exist yet, outside the working
	// tree (nothing inside it, and nothing under .git, is a destination), in a folder that is there.
	IndexOut string
	// Date is the date of the section, YYYY-MM-DD; empty is today in UTC.
	Date string
	// NoFetch skips `git fetch`, for a tree that is offline.
	NoFetch bool
	// Now is the time the age of the templates' packages is counted to; zero is the clock.
	Now time.Time
	// Stdout receives what the release says.
	Stdout io.Writer
}

// Plan is what a release does, or would.
type Plan struct {
	Version string
	Tag     string
	// Latest is the highest release tag of the repository: what the release is checked against.
	Latest string
	// Previous is the tag that the section compares with: Latest unless --previous names another.
	Previous   string
	Commit     string
	Section    string
	NoBaseline bool
	// InChangelog is whether CHANGELOG.md already holds this section, written by an earlier --write and merged.
	InChangelog bool
	// Pinned is the version that the templates pin, or that --write moved them to.
	Pinned string
	// PinNote says how that version stands to the newest of its line, when they differ.
	PinNote string
	// CheckedAgainst is the version of the runtime whose app build a plugin of the template was checked against.
	CheckedAgainst string
	// MovedPins names the pins that --write replaced, as package@version; a release with such is not yet clear to tag.
	MovedPins []string
	// Released names the files of the latest release that --write added to internal/compat/released.
	Released []string
	// MovedSDK is the plugin-sdk that the Go template required before --write made it require this release.
	MovedSDK    string
	TagCommand  string
	PushCommand string
}

const originMain = "origin/main"

// documentMode is the mode of the files that a release writes: public documents.
const documentMode = 0o644

// Run checks the release in this order, stopping at the first refusal, and each check only reads: the version; a clean
// tree; the branch main; origin/main fetched and the tree exactly at it; where the stamped index would go; the latest
// release tag, and the version above it; without --write, the files of that release in internal/compat; a major that
// moved since the latest tag needing a breaking version; the package version of the templates (on npm, not too old, and
// fitting the newest app build); then the whole proto check (lint, breaking, contract rules, apidiff) against the
// latest tag, in which a tool that is missing or fails is a refusal. Only then does it build the section, write what
// --write asks for and say what it did.
func Run(ctx context.Context, opts Options, tools ProtoTools) (Plan, error) {
	target, ok := parseVersion(opts.Version)
	if !ok {
		return Plan{}, refuse(ReasonSemver,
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
	var indexOut destination
	defer func() { indexOut.close() }() // The destination is set below, after this line.
	if opts.IndexOut != "" {
		if indexOut, err = checkIndexOut(ctx, opts); err != nil {
			return Plan{}, err
		}
	}
	if plan.Latest, plan.Previous, err = selectTags(ctx, opts, target); err != nil {
		return Plan{}, err
	}
	latest, _ := parseVersion(plan.Latest)
	unheld, err := releasedMissing(opts.Dir, plan.Latest)
	if err != nil {
		return Plan{}, err
	}
	if unheld && !opts.Write {
		files := releasedFiles(plan.Latest)
		return Plan{}, refuse(ReasonReleased,
			"%s and .sum are not there: run hack/release.sh %s --write, which adds them", files[0], plan.Version)
	}

	snapshotsNow, err := contractgen.CommittedSnapshots(os.DirFS(opts.Dir))
	if err != nil {
		return Plan{}, fmt.Errorf("release: the committed snapshots cannot be read: %w", err)
	}
	snapshotsLatest, err := contractgen.ReadBaseline(ctx, opts.Dir, plan.Latest)
	if err != nil {
		return Plan{}, fmt.Errorf("release: the snapshots of %s cannot be read: %w", plan.Latest, err)
	}
	if moved(snapshotsLatest, snapshotsNow) && !target.breaks(latest) {
		return Plan{}, refuse(ReasonMajorMoved,
			"a surface major moved since %s, which is a break of the contract: %s is not a breaking version "+
				"(the major from 1.0.0, the minor in 0.x)",
			plan.Latest, plan.Tag)
	}
	template, err := checkPins(ctx, opts, tools)
	if err != nil {
		return Plan{}, err
	}
	plan.Pinned, plan.PinNote, plan.CheckedAgainst = template.version, template.note, template.app
	// An index is of the commit that is tagged, and pins that --write moves are not in this one.
	if len(template.old) > 0 && opts.IndexOut != "" {
		return Plan{}, refuse(ReasonPins,
			"--write moves %s to %s: merge that first, then ask for the index", templatePins, template.version)
	}
	sdk, err := checkSDKPin(opts.Dir, plan.Tag, opts.Write)
	if err != nil {
		return Plan{}, err
	}
	if sdk.was != "" && opts.IndexOut != "" {
		return Plan{}, refuse(ReasonPins,
			"--write moves %s to %s: merge that first, then ask for the index", templateGoMod, plan.Tag)
	}
	var report strings.Builder
	if err = ProtoCheck(ctx, ProtoOptions{Dir: opts.Dir, Previous: plan.Latest, Stdout: &report}, tools); err != nil {
		return Plan{}, refuse(ReasonCheck, "%v against %s: run hack/proto-check.sh for the report", err, plan.Latest)
	}
	snapshotsBefore := snapshotsLatest
	if plan.Previous != plan.Latest {
		if snapshotsBefore, err = contractgen.ReadBaseline(ctx, opts.Dir, plan.Previous); err != nil {
			return Plan{}, fmt.Errorf("release: the snapshots of %s cannot be read: %w", plan.Previous, err)
		}
	}
	plan.NoBaseline = len(snapshotsBefore) == 0

	plan.Section = section(plan.Tag, date, plan.Previous, snapshotsBefore, snapshotsNow)
	plan.TagCommand = fmt.Sprintf("git tag -a %s %s -m %q", plan.Tag, plan.Commit, "plugin-sdk "+plan.Tag)
	plan.PushCommand = "git push origin " + plan.Tag

	takeBack := func() {}
	if unheld {
		if plan.Released, takeBack, err = addReleased(ctx, opts.Dir, plan.Latest, tools); err != nil {
			return Plan{}, err
		}
	}
	if plan.InChangelog, err = settleChangelog(opts, plan); err != nil {
		takeBack()
		return Plan{}, err
	}
	if len(template.old) > 0 {
		if err = writePins(opts.Dir, template); err != nil {
			return Plan{}, err
		}
		plan.MovedPins = template.old
	}
	if sdk.was != "" {
		if err = writeSDKPin(opts.Dir, sdk); err != nil {
			return Plan{}, err
		}
		plan.MovedSDK = sdk.was
	}
	if opts.IndexOut != "" {
		if err = writeStampedIndex(opts.Dir, indexOut, plan); err != nil {
			return Plan{}, err
		}
	}
	say(opts, plan, report.String())
	return plan, nil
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

// selectTags is the latest release tag of the repository, which the release is checked against and which the version
// must be above (a tag that exists already never is), and the tag that the CHANGELOG section compares with: the one
// given, or the one git describe finds, as a release tag that is there. The two are the same tag in the usual case; a
// --previous that names another does not change what the release is checked against.
func selectTags(ctx context.Context, opts Options, target version) (string, string, error) {
	tagList, err := git(ctx, opts.Dir, "tag", "--list", "v*")
	if err != nil {
		return "", "", fmt.Errorf("release: %w", err)
	}
	tags := lines(tagList)
	latest, latestVersion := "", version{}
	for _, tag := range tags {
		v, valid := parseVersion(tag)
		if valid && strings.HasPrefix(tag, "v") && (latest == "" || v.compare(latestVersion) > 0) {
			latest, latestVersion = tag, v
		}
	}
	if latest == "" {
		return "", "", refuse(ReasonNoPrevious, "the repository has no release tag to check against")
	}
	if target.compare(latestVersion) <= 0 {
		return "", "", refuse(ReasonNotGreater, "v%s is not above the latest tag %s", target, latest)
	}

	previous := opts.Previous
	if previous == "" {
		found, describeErr := git(ctx, opts.Dir, "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*.[0-9]*.[0-9]*")
		if describeErr != nil {
			return "", "", refuse(ReasonNoPrevious, "no release tag is reachable from main; name one with --previous")
		}
		previous = highestAt(ctx, opts.Dir, found)
	}
	if _, ok := parseVersion(previous); !ok || !strings.HasPrefix(previous, "v") || !slices.Contains(tags, previous) {
		return "", "", refuse(ReasonNoPrevious, "%q is not a release tag of this repository", previous)
	}
	return latest, previous, nil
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

// say tells what the release did or would do, and the commands for the person who cuts the tag.
func say(opts Options, plan Plan, report string) {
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
		if len(plan.MovedPins) > 0 {
			wrote = append(wrote, templatePins)
		}
		wrote = append(wrote, plan.Released...)
		if plan.MovedSDK != "" {
			wrote = append(wrote, templateGoMod)
		}
		if opts.IndexOut != "" {
			wrote = append(wrote, opts.IndexOut)
		}
		mode = "wrote " + strings.Join(wrote, " and ")
	}
	_, _ = fmt.Fprintf(out, "release %s (%s)\n", plan.Tag, mode)
	_, _ = fmt.Fprintf(out, "  latest tag    %s (the release is checked against it)\n", plan.Latest)
	if plan.Previous != plan.Latest {
		_, _ = fmt.Fprintf(out, "  previous tag  %s (the section compares with it)\n", plan.Previous)
	}
	_, _ = fmt.Fprintf(out, "  commit        %s (%s)\n", plan.Commit, originMain)
	_, _ = fmt.Fprintf(out, "  proto check   passes against %s\n", plan.Latest)
	note := plan.PinNote
	if note != "" {
		note = "; " + note
	}
	_, _ = fmt.Fprintf(out, "  templates     pin %s, which fits the app build of %s@%s%s\n",
		plan.Pinned, runtimePackage, plan.CheckedAgainst, note)
	if plan.NoBaseline {
		_, _ = fmt.Fprintf(out, "  snapshots     %s holds none: every surface is new\n", plan.Previous)
	}
	_, _ = fmt.Fprintf(out, "\n%s\n", report)
	_, _ = fmt.Fprintf(out, "%s\n", plan.Section)
	if plan.MovedSDK != "" {
		_, _ = fmt.Fprintf(out, "%s requires plugin-sdk %s now (it required %s): merge it with the section.\n\n",
			templateGoMod, plan.Tag, plan.MovedSDK)
	}
	switch {
	case plan.InChangelog:
		_, _ = fmt.Fprintf(out, "CHANGELOG.md already has this section.\n\n")
	case !opts.Write:
		_, _ = fmt.Fprintf(out, "Add --write to put this section in CHANGELOG.md.\n\n")
	}
	if len(plan.Released) > 0 {
		_, _ = fmt.Fprintf(out, "%s go into the same pull request: the SDK suite is red without them.\n",
			strings.Join(plan.Released, " and "))
		if plan.InChangelog {
			_, _ = fmt.Fprintf(out, "Merge them and run this again. This commit is not the one to tag.\n\n")
		}
	}
	if len(plan.MovedPins) > 0 {
		_, _ = fmt.Fprintf(out, "%s moved from %s to %s: merge it through a pull request and run this again. "+
			"This commit is not the one to tag.\n", templatePins, strings.Join(plan.MovedPins, ", "), plan.Pinned)
		return
	}
	_, _ = fmt.Fprintf(out, "This script never tags and never pushes. "+
		"To cut the tag, once the section is on main:\n  %s\n  %s\n", plan.TagCommand, plan.PushCommand)
}
