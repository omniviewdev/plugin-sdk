package release_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/release"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The release runs the whole proto check against the latest tag before it writes or prints anything: a new lint
// finding, a wire break, a buf or an apidiff that is not installed or does not run each refuse it. Nothing is skipped,
// and nothing is written for a release that is refused.
func TestTheReleaseRunsTheWholeProtoCheck(t *testing.T) {
	f := newFixture(t)
	fresh := finding("proto/b.proto", "RPC_REQUEST_STANDARD_NAME", "RPC request type B should be named C.", 7)
	for name, c := range map[string]*commands{
		"a new lint finding": {lintNow: []string{fresh}},
		"a wire break":       {fail: map[string]error{"buf breaking": errors.New("x")}},
		"no buf":             {missing: map[string]bool{"buf": true}},
		"no apidiff":         {missing: map[string]bool{"apidiff": true}},
		"apidiff fails":      {fail: map[string]error{"apidiff -m -w": errors.New("x")}},
		"apidiff compare":    {fail: map[string]error{"apidiff -incompatible": errors.New("x")}},
	} {
		t.Run(name, func(t *testing.T) {
			stamped := filepath.Join(t.TempDir(), "index.json")
			rec := &recorder{}
			tools := c.tools()
			tools.ContractCheck = rec.tools().ContractCheck
			var out bytes.Buffer
			_, err := release.Run(t.Context(), release.Options{
				Dir: f.dir, Version: "0.2.0", Write: true, IndexOut: stamped, NoFetch: true, Stdout: &out,
			}, tools)
			require.Equal(t, release.ReasonCheck, refusal(t, err))
			require.NotContains(t, out.String(), "git tag", "a refused release names no tag to cut")
			require.NoFileExists(t, filepath.Join(f.dir, "CHANGELOG.md"))
			require.NoFileExists(t, stamped)
			require.Empty(t, git(t, f.dir, "status", "--porcelain"))
			require.Len(t, rec.calls, 1, "the contract rules ran as one step of the check")
		})
	}

	// Clear, the check ran against the latest tag, and its report is in what the release says; apidiff's listing of
	// incompatible changes is information.
	c := &commands{apidiffReport: "- ./pkg/x.Y: removed\n"}
	tools := c.tools()
	tools.ContractCheck = (&recorder{}).tools().ContractCheck
	var out bytes.Buffer
	_, err := release.Run(t.Context(), release.Options{Dir: f.dir, Version: "0.2.0", NoFetch: true, Stdout: &out}, tools)
	require.NoError(t, err)
	require.Contains(t, c.ran, "buf breaking --against .git#tag=v0.1.0 --config "+wireJSON)
	require.Contains(t, out.String(), "- ./pkg/x.Y: removed")
}

// The breaking level of the version is always judged against the latest release tag: --previous names another tag for
// the CHANGELOG section and cannot make a moved major pass, however old or low that tag is, or however few snapshots it
// has.
func TestTheBreakingGateIsTheLatestTagWhateverIsPrevious(t *testing.T) {
	f := newFixture(t)
	f.tagBeforeTheSnapshots()
	f.commitSnapshots("bump", surface("sdk/a@2", 0, "rpc:a2"), surface("sdk/b@1", 0, "rpc:c"))
	f.push()

	for _, previous := range []string{"", "v0.0.5", "v0.1.0"} {
		rec := &recorder{}
		_, err := f.run(release.Options{Version: "0.1.1", Previous: previous, NoFetch: true}, rec.tools())
		require.Equal(t, release.ReasonMajorMoved, refusal(t, err), "previous %q", previous)
		require.Empty(t, rec.calls)
	}

	rec := &recorder{}
	plan, err := f.run(release.Options{Version: "0.2.0", Previous: "v0.0.5", NoFetch: true}, rec.tools())
	require.NoError(t, err)
	require.Equal(t, "v0.1.0", plan.Latest)
	require.Equal(t, "v0.0.5", plan.Previous)
	require.Equal(t, [][2]string{{f.dir, "v0.1.0"}}, rec.calls, "the checks are against the latest tag")
	require.Contains(t, plan.Section, "holds no contract snapshots", "the section compares with the tag named")
}

// goArguments runs the contract check of the real tools with a stand-in for the go program on the path, and returns
// what it was run with.
func goArguments(t *testing.T, f *fixture, previous string) []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	bin := t.TempDir()
	record := filepath.Join(bin, "arguments")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> '" + record + "'; done\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	require.NoError(t, release.DefaultProtoTools().ContractCheck(t.Context(), f.dir, previous))
	data, err := os.ReadFile(record)
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// The contract rules of a release run the whole of internal/contractgen, never a chosen few of its tests: a stale
// committed index (TestCommittedFilesAreAFreshGeneration) is found whatever the baseline is. With a baseline the
// previous tag is named and required; without one, -against is given empty and explicitly, because left out it
// defaults to origin/main, which is not the previous tag.
func TestTheContractRulesRunWholeAndNameTheirBaseline(t *testing.T) {
	f := newFixture(t)
	require.Equal(t,
		[]string{"test", "./internal/contractgen", "-count=1", "-against=v0.1.0", "-against-required"},
		goArguments(t, f, "v0.1.0"))

	f.tagBeforeTheSnapshots()
	require.Equal(t,
		[]string{"test", "./internal/contractgen", "-count=1", "-against="},
		goArguments(t, f, "v0.0.5"))
}

// A previous tag that holds snapshots that cannot be read is a failure, never a tag with no baseline.
func TestASnapshotThatCannotBeReadIsNotAnEmptyBaseline(t *testing.T) {
	f := newFixture(t)
	write(t, f.dir, filepath.Join("pkg", "contract", "snapshots", contract.SnapshotFile("sdk/a@1")), "{not json")
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "a snapshot that is broken")
	git(t, f.dir, "tag", "-a", "v0.2.0", "-m", "v0.2.0")

	err := release.DefaultProtoTools().ContractCheck(t.Context(), f.dir, "v0.2.0")
	require.Error(t, err)
	require.Contains(t, err.Error(), "snapshots of v0.2.0 cannot be read")
}

// --index-out is a new file outside the repository: never one inside the working tree or the git directory (the
// committed index, the snapshots and .git among them), never one that is there already, never one reached through a
// link, and always named by an absolute path. A refused destination is refused before anything is written, and what it
// named is left as it was.
func TestIndexOutIsANewFileOutsideTheRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges there")
	}
	f := newFixture(t)
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	require.NoError(t, os.WriteFile(victim, []byte("keep"), 0o600))
	existing := filepath.Join(outside, "exists.json")
	require.NoError(t, os.WriteFile(existing, []byte("keep"), 0o600))
	link := filepath.Join(outside, "link.json")
	require.NoError(t, os.Symlink(victim, link))
	toTree := filepath.Join(outside, "to-tree")
	require.NoError(t, os.Symlink(filepath.Join(f.dir, "pkg", "contract"), toTree))
	toGit := filepath.Join(outside, "to-git")
	require.NoError(t, os.Symlink(filepath.Join(f.dir, ".git"), toGit))

	committedIndex := filepath.Join(f.dir, "pkg", "contract", "index.json")
	snapshot := filepath.Join(f.dir, "pkg", "contract", "snapshots", contract.SnapshotFile("sdk/a@1"))
	guarded := []string{victim, existing, committedIndex, snapshot, filepath.Join(f.dir, ".git", "config")}
	contents := func() map[string][]byte {
		held := map[string][]byte{}
		for _, path := range guarded {
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			held[path] = data
		}
		return held
	}
	before := contents()

	for name, out := range map[string]string{
		"the git config":              filepath.Join(f.dir, ".git", "config"),
		"a new file under .git":       filepath.Join(f.dir, ".git", "hooks", "pre-commit"),
		"the committed index":         committedIndex,
		"a snapshot":                  snapshot,
		"a new file in the tree":      filepath.Join(f.dir, "index.json"),
		"through a link to the tree":  filepath.Join(toTree, "index.json"),
		"through a link to .git":      filepath.Join(toGit, "config"),
		"a link to a file":            link,
		"a file that is there":        existing,
		"a relative path":             "index.json",
		"a folder that is not there":  filepath.Join(outside, "missing", "index.json"),
		"a folder in place of a file": outside,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.run(release.Options{Version: "0.2.0", Write: true, IndexOut: out, NoFetch: true}, (&recorder{}).tools())
			require.Equal(t, release.ReasonPath, refusal(t, err))
			require.NoFileExists(t, filepath.Join(f.dir, "CHANGELOG.md"), "nothing is written for a refused destination")
			require.NoFileExists(t, filepath.Join(f.dir, "index.json"))
			require.NoFileExists(t, filepath.Join(f.dir, ".git", "hooks", "pre-commit"))
			require.Equal(t, before, contents())
			require.Empty(t, git(t, f.dir, "status", "--porcelain"))
		})
	}

	// A new file outside the repository is written, once.
	fresh := filepath.Join(outside, "release-index.json")
	_, err := f.run(release.Options{Version: "0.2.0", IndexOut: fresh, NoFetch: true}, (&recorder{}).tools())
	require.NoError(t, err)
	data, err := os.ReadFile(fresh)
	require.NoError(t, err)
	index, err := contract.ParseIndex(data)
	require.NoError(t, err)
	require.Equal(t, "0.2.0", index.Build.Version)
	_, err = f.run(release.Options{Version: "0.2.0", IndexOut: fresh, NoFetch: true}, (&recorder{}).tools())
	require.Equal(t, release.ReasonPath, refusal(t, err), "it is never overwritten")
	again, err := os.ReadFile(fresh)
	require.NoError(t, err)
	require.Equal(t, data, again)
}

// The folder of --index-out is opened once and the file is created through that handle: a folder that is swapped for a
// link to the working tree while the long checks run (here, in the contract rules) does not redirect the file.
func TestIndexOutIsWrittenThroughTheFolderThatWasChecked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges there")
	}
	f := newFixture(t)
	outside := t.TempDir()
	dest := filepath.Join(outside, "dest")
	moved := filepath.Join(outside, "dest-moved")
	require.NoError(t, os.Mkdir(dest, 0o750))

	tools := (&recorder{}).tools()
	tools.ContractCheck = func(context.Context, string, string) error {
		require.NoError(t, os.Rename(dest, moved))
		require.NoError(t, os.Symlink(f.dir, dest))
		return nil
	}
	_, err := f.run(release.Options{Version: "0.2.0", IndexOut: filepath.Join(dest, "index.json"), NoFetch: true}, tools)
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(moved, "index.json"), "written to the folder that was checked")
	require.NoFileExists(t, filepath.Join(f.dir, "index.json"), "not to what its path became")
	require.Empty(t, git(t, f.dir, "status", "--porcelain"))
}

// The destination is compared with the working tree by identity, not by name: on a file system that does not tell
// upper from lower case, another spelling of the tree's path is still the tree.
func TestIndexOutInTheTreeIsFoundWhateverItsSpelling(t *testing.T) {
	f := newFixture(t)
	spelled := filepath.Join(filepath.Dir(f.dir), strings.ToUpper(filepath.Base(f.dir)))
	treeInfo, err := os.Stat(f.dir)
	require.NoError(t, err)
	if info, statErr := os.Stat(spelled); statErr != nil || !os.SameFile(info, treeInfo) {
		t.Skip("this file system tells upper from lower case")
	}
	_, err = f.run(release.Options{
		Version: "0.2.0", IndexOut: filepath.Join(spelled, "index.json"), NoFetch: true,
	}, (&recorder{}).tools())
	require.Equal(t, release.ReasonPath, refusal(t, err))
	require.NoFileExists(t, filepath.Join(f.dir, "index.json"))
}

// CHANGELOG.md is read and replaced only as a regular file: a link (to a file outside the tree, say) or a folder is
// refused, read-only run or not; and the new text is written to a new file that takes the old one's place, so that
// another name for the same file (a hard link) keeps what it had instead of being written through.
func TestTheChangelogIsReplacedAndNeverWrittenThrough(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges there")
	}
	t.Run("a hard link keeps its text", func(t *testing.T) {
		f := newFixture(t)
		write(t, f.dir, "CHANGELOG.md", "# Changelog\n")
		git(t, f.dir, "add", "-A")
		git(t, f.dir, "commit", "-q", "-m", "changelog")
		f.push()
		other := filepath.Join(t.TempDir(), "other-name.md")
		require.NoError(t, os.Link(filepath.Join(f.dir, "CHANGELOG.md"), other))

		_, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, (&recorder{}).tools())
		require.NoError(t, err)
		kept, err := os.ReadFile(other)
		require.NoError(t, err)
		require.Equal(t, "# Changelog\n", string(kept), "the file was replaced, not written through")
		now, err := os.ReadFile(filepath.Join(f.dir, "CHANGELOG.md"))
		require.NoError(t, err)
		require.Contains(t, string(now), "## v0.2.0")
		require.NoFileExists(t, filepath.Join(f.dir, ".CHANGELOG.md.release.tmp"))
	})

	t.Run("a link and a folder are refused", func(t *testing.T) {
		f := newFixture(t)
		victim := filepath.Join(t.TempDir(), "victim.md")
		require.NoError(t, os.WriteFile(victim, []byte("keep"), 0o600))
		require.NoError(t, os.Symlink(victim, filepath.Join(f.dir, "CHANGELOG.md")))
		git(t, f.dir, "add", "-A")
		git(t, f.dir, "commit", "-q", "-m", "a link")
		f.push()
		for _, writing := range []bool{false, true} {
			_, err := f.run(release.Options{Version: "0.2.0", Write: writing, NoFetch: true}, (&recorder{}).tools())
			require.Equal(t, release.ReasonPath, refusal(t, err), "write %v", writing)
		}
		kept, err := os.ReadFile(victim)
		require.NoError(t, err)
		require.Equal(t, "keep", string(kept))

		git(t, f.dir, "rm", "-q", "CHANGELOG.md")
		write(t, f.dir, filepath.Join("CHANGELOG.md", "inside"), "x")
		git(t, f.dir, "add", "-A")
		git(t, f.dir, "commit", "-q", "-m", "a folder")
		f.push()
		_, err = f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, (&recorder{}).tools())
		require.Equal(t, release.ReasonPath, refusal(t, err))
	})
}

// A release reads the repository it is given: a git that the caller's environment points elsewhere (GIT_DIR,
// GIT_WORK_TREE, GIT_INDEX_FILE) is not followed.
func TestARelocatedGitEnvironmentIsNotFollowed(t *testing.T) {
	f := newFixture(t)
	other := t.TempDir()
	git(t, other, "init", "-q", "-b", "other")
	git(t, other, "commit", "-q", "--allow-empty", "-m", "elsewhere")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, "index-elsewhere"))

	plan, err := f.run(release.Options{Version: "0.2.0"}, (&recorder{}).tools())
	require.NoError(t, err, "this tree is on main at origin/main, whatever the environment says")
	require.Equal(t, f.head(), plan.Commit)
}

// The fixture is its own world: a caller's git environment and configuration do not reach it, and it refuses to run git
// anywhere but in a temporary folder.
func TestTheFixtureIsIsolatedFromTheCaller(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_0", "/nonexistent")
	f := newFixture(t)
	require.Equal(t, "main", git(t, f.dir, "symbolic-ref", "--short", "HEAD"))
	require.Equal(t, "unset", git(t, f.dir, "config", "--default", "unset", "--get", "core.hooksPath"))
}
