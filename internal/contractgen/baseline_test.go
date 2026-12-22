package contractgen_test

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

//nolint:gochecknoglobals // Test flags.
var (
	against = flag.String("against", "origin/main",
		"the git ref whose committed snapshots are the baseline of TestCommittedSnapshotsAgainstTheBaseline; empty skips")
	againstRequired = flag.Bool("against-required", false,
		"fail, instead of skipping, when git or the ref of -against is not there")
)

// TestCommittedSnapshotsAgainstTheBaseline compares the committed snapshots with the ones a git ref holds, which is
// what a working tree cannot say about itself: a snapshot file deleted before -update would start again at revision 0,
// and two branches that each add an item would both take the next revision. It is skipped where git or the ref is not
// there, unless -against-required is given, and a CI step runs it with that flag:
//
//	go test ./internal/contractgen -run TestCommittedSnapshotsAgainstTheBaseline -against origin/main -against-required
//
// A branch that is behind its base is told to rebase and regenerate. On the base itself, -against HEAD^ names a merge
// that took two parallel additions to one revision.
func TestCommittedSnapshotsAgainstTheBaseline(t *testing.T) {
	if *against == "" {
		t.Skip("-against is empty: no baseline to compare with")
	}
	baseline, err := contractgen.ReadBaseline(t.Context(), moduleRoot(t), *against)
	if errors.Is(err, contractgen.ErrNoBaseline) {
		if *againstRequired {
			require.FailNow(t, "the baseline is required", "%v", err)
		}
		t.Skipf("no baseline to compare with (-against %s): %v", *against, err)
	}
	require.NoError(t, err)

	result, err := contractgen.Generate(os.DirFS(moduleRoot(t)))
	require.NoError(t, err)
	require.Empty(t, contractgen.Against(result.Snapshots, baseline),
		"the snapshots break a rule against %s: rebase on it and run `go test ./internal/contractgen -update`", *against)
}

func snapshot(id string, revision int, items ...contract.Item) contract.Snapshot {
	return contract.Snapshot{ID: id, Revision: revision, Items: items}
}

func baselineOf(snapshots ...contract.Snapshot) map[string]contract.Snapshot {
	out := map[string]contract.Snapshot{}
	for _, s := range snapshots {
		out[s.ID] = s
	}
	return out
}

// The rules are about the same major only: an item never leaves, an item keeps the revision that introduced it, an item
// that is not in the baseline is above the baseline's revision, and a surface that is not in the baseline starts at
// revision 0.
func TestAgainstRules(t *testing.T) {
	const id = "sdk/resource@5"
	base := baselineOf(snapshot(id, 2, contract.Item{Key: "trait:a", Since: 0}, contract.Item{Key: "trait:b", Since: 2}))

	cases := map[string]struct {
		current  contract.Snapshot
		problems int
	}{
		"unchanged": {snapshot(id, 2, contract.Item{Key: "trait:a"}, contract.Item{Key: "trait:b", Since: 2}), 0},
		"an addition at the next revision": {snapshot(id, 3, contract.Item{Key: "trait:a"},
			contract.Item{Key: "trait:b", Since: 2}, contract.Item{Key: "trait:c", Since: 3}), 0},
		"a removal": {snapshot(id, 2, contract.Item{Key: "trait:a"}), 1},
		"an item that changed its revision": {snapshot(id, 2, contract.Item{Key: "trait:a", Since: 1},
			contract.Item{Key: "trait:b", Since: 2}), 1},
		"an addition at the baseline's own revision (a parallel addition)": {snapshot(id, 2,
			contract.Item{Key: "trait:a"}, contract.Item{Key: "trait:b", Since: 2}, contract.Item{Key: "trait:c", Since: 2}), 1},
		"an addition below the baseline's revision": {snapshot(id, 3, contract.Item{Key: "trait:a"},
			contract.Item{Key: "trait:b", Since: 2}, contract.Item{Key: "trait:c", Since: 1}), 1},
		// What a snapshot file deleted before -update leaves: the history starts again.
		"a history that started again": {snapshot(id, 0, contract.Item{Key: "trait:a"}, contract.Item{Key: "trait:b"}), 2},
		"a revision below the baseline's": {snapshot(id, 1, contract.Item{Key: "trait:a"},
			contract.Item{Key: "trait:b", Since: 2}), 1},
		"a new surface at revision 0":    {snapshot("sdk/resource@6", 0, contract.Item{Key: "trait:a"}), 0},
		"a new surface above revision 0": {snapshot("sdk/resource@6", 1, contract.Item{Key: "trait:a", Since: 1}), 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			problems := contractgen.Against([]contract.Snapshot{c.current}, base)
			require.Len(t, problems, c.problems)
			for _, problem := range problems {
				require.Contains(t, problem, c.current.ID, "a problem names its surface")
			}
		})
	}

	t.Run("a surface of the baseline that left the table is not this check's", func(t *testing.T) {
		require.Empty(t, contractgen.Against(nil, base))
	})
}

// A snapshot holds every item of its surface, so it may be larger than an index: the committed files and the files of
// a ref are both read through the limit of a snapshot.
func TestASnapshotAboveTheIndexLimitIsRead(t *testing.T) {
	items := []contract.Item{}
	for i := range 6000 {
		items = append(items, contract.Item{Key: fmt.Sprintf("member:Widget%06d.property", i)})
	}
	large := contract.Snapshot{
		ID: "host/kit@0", Native: "kit", Kind: []string{"ts"}, Direction: contract.Provided,
		Digest: contract.ItemsDigest(items), Items: items,
	}
	data, err := contract.MarshalSnapshot(large)
	require.NoError(t, err)
	require.Greater(t, len(data), contract.MaxIndexBytes)

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, contractgen.SnapshotDir), 0o750))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, contractgen.SnapshotDir, contract.SnapshotFile(large.ID)), data, 0o600))
	committed, err := contractgen.CommittedSnapshots(os.DirFS(dir))
	require.NoError(t, err)
	require.Equal(t, large, committed[large.ID])

	git(t, dir, "init", "-q")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "one")
	baseline, err := contractgen.ReadBaseline(t.Context(), dir, "HEAD")
	require.NoError(t, err)
	require.Equal(t, large, baseline[large.ID])
}

// git runs a git command in dir with no user configuration, and fails the test when it fails.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{
		"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false",
	}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func writeFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, filePermissions))
}

// The baseline is the committed content of a ref, not the working tree.
func TestReadBaselineReadsTheCommittedFilesOfARef(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")

	// Before the snapshots are there: the baseline holds none, and every surface is new.
	writeFile(t, dir, "README", []byte("x"))
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "first")
	git(t, dir, "tag", "before")

	const id = "sdk/capabilities@1"
	committed := contract.Snapshot{
		ID: id, Native: "CapabilitiesMajor", Revision: 4, Kind: []string{contract.KindEnum},
		Direction: contract.Produced, Items: []contract.Item{{Key: "capability:a", Since: 4}},
	}
	data, err := contract.MarshalSnapshot(committed)
	require.NoError(t, err)
	writeFile(t, dir, path.Join(contractgen.SnapshotDir, contract.SnapshotFile(id)), data)
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "second")

	// What is changed and not committed is not the baseline.
	changed, err := contract.MarshalSnapshot(snapshot(id, 9))
	require.NoError(t, err)
	writeFile(t, dir, path.Join(contractgen.SnapshotDir, contract.SnapshotFile(id)), changed)

	empty, err := contractgen.ReadBaseline(t.Context(), dir, "before")
	require.NoError(t, err)
	require.Empty(t, empty)

	got, err := contractgen.ReadBaseline(t.Context(), dir, "HEAD")
	require.NoError(t, err)
	require.Equal(t, map[string]contract.Snapshot{id: committed}, got)

	// A snapshot that fails the checks of the format is refused, whatever it holds, and the error holds none of it.
	hostile := committed
	hostile.Items = []contract.Item{{Key: "capability:secret-token-123\n\x1b[31m", Since: 4}}
	data, err = contract.MarshalSnapshot(hostile)
	require.NoError(t, err)
	writeFile(t, dir, path.Join(contractgen.SnapshotDir, contract.SnapshotFile(id)), data)
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "third")
	_, err = contractgen.ReadBaseline(t.Context(), dir, "HEAD")
	require.ErrorIs(t, err, contract.ErrInvalid)
	require.NotContains(t, err.Error(), "secret-token-123")

	_, err = contractgen.ReadBaseline(t.Context(), dir, "no-such-ref")
	require.ErrorIs(t, err, contractgen.ErrNoBaseline)
	_, err = contractgen.ReadBaseline(t.Context(), dir, "--output=x")
	require.ErrorIs(t, err, contractgen.ErrNoBaseline, "a ref is never read as an option")
	_, err = contractgen.ReadBaseline(t.Context(), t.TempDir(), "HEAD")
	require.ErrorIs(t, err, contractgen.ErrNoBaseline, "not a repository")
}

// A checkout that converts line endings would change the bytes of the embedded index and of the snapshots, and the
// drift test would fail on a machine that did nothing wrong: the files are pinned to LF.
func TestGeneratedFilesArePinnedToLF(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, name := range []string{
		contractgen.IndexPath,
		path.Join(contractgen.SnapshotDir, contract.SnapshotFile("sdk/resource@5")),
	} {
		cmd := exec.CommandContext(t.Context(), "git", "check-attr", "eol", "text", "--", name)
		cmd.Dir = moduleRoot(t)
		out, err := cmd.Output()
		if err != nil {
			t.Skipf("not a git checkout: %v", err)
		}
		require.Contains(t, string(out), "eol: lf", name)
		require.Contains(t, string(out), "text: set", name)
	}
}

// countingFS counts the bytes that are read from the files it opens. It has no ReadFile of its own, so a reader that
// asks for the whole file is counted for the whole file.
type countingFS struct {
	files fstest.MapFS
	read  *int
}

func (c countingFS) Open(name string) (fs.File, error) {
	file, err := c.files.Open(name)
	if err != nil {
		return nil, err
	}
	return countingFile{File: file, read: c.read}, nil
}

func (c countingFS) ReadDir(name string) ([]fs.DirEntry, error) { return c.files.ReadDir(name) }

type countingFile struct {
	fs.File
	read *int
}

func (f countingFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	*f.read += n
	return n, err
}

var _ io.Reader = countingFile{}

// A snapshot file is read through the limit of a snapshot, so a file of any size costs at most that much.
func TestSnapshotsAreReadThroughTheLimit(t *testing.T) {
	var read int
	files := fstest.MapFS{
		path.Join(contractgen.SnapshotDir, contract.SnapshotFile("sdk/capabilities@1")): {
			Data: make([]byte, 8*contract.MaxSnapshotBytes),
		},
	}
	_, err := contractgen.GenerateFrom(countingFS{files: files, read: &read}, nil)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
	require.LessOrEqual(t, read, contract.MaxSnapshotBytes+1)
}
