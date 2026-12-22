//go:build unix

package contract_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// CheckWithFolder over a folder on disk (os.DirFS) follows no link and opens no pipe: what is not a regular file is
// refused before it is opened.
func TestCheckWithFolderOpensRegularFilesOnly(t *testing.T) {
	detail := item("field:x.M.f=1:singular:string:json=f", 1)
	full := surfaceOf(hostRow, 2, detail, item(rpcA, 0))
	index := indexOf(rowOf(full))
	facts := factsOf(use(hostRow, 1, detail.Key))
	name := contract.SnapshotFile(hostRow)

	outside := t.TempDir()
	writeSnapshots(t, outside, full)
	linked, piped := t.TempDir(), t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(outside, name), filepath.Join(linked, name)))
	require.NoError(t, syscall.Mkfifo(filepath.Join(piped, name), 0o600))

	for what, dir := range map[string]string{"a link out of the folder": linked, "a pipe": piped} {
		folder, ok := os.DirFS(dir).(fs.ReadLinkFS)
		require.True(t, ok)
		var opened []string
		contract.CheckWithFolder(facts, index, guardedFS{ReadLinkFS: folder, opened: &opened})
		require.Empty(t, opened, what)

		report := contract.CheckWithFolder(facts, index, folder)
		require.Equal(t, []string{"contract.detail-unverifiable info"}, rulesOf(report), what)
	}
}

// RootedFolder is a directory on disk for CheckWithFolder, read inside its os.Root as CheckWithSnapshots reads one.
func TestRootedFolderReadsWithinItsRoot(t *testing.T) {
	detail := item("field:x.M.f=1:singular:string:json=f", 1)
	full := surfaceOf(hostRow, 2, detail, item(rpcA, 0))
	index := indexOf(rowOf(full))
	facts := factsOf(use(hostRow, 1, detail.Key))
	name := contract.SnapshotFile(hostRow)
	check := func(dir string) contract.VerifyReport {
		root, err := os.OpenRoot(dir)
		require.NoError(t, err)
		defer root.Close()
		return contract.CheckWithFolder(facts, index, contract.RootedFolder(root))
	}

	regular, linked, piped := t.TempDir(), t.TempDir(), t.TempDir()
	writeSnapshots(t, regular, full)
	require.NoError(t, os.Symlink(filepath.Join(regular, name), filepath.Join(linked, name)))
	require.NoError(t, syscall.Mkfifo(filepath.Join(piped, name), 0o600))

	require.Equal(t, contract.VerifyPass, check(regular).Verdict)
	require.Equal(t, contract.VerifyUnverified, check(linked).Verdict, "a link")
	require.Equal(t, contract.VerifyUnverified, check(piped).Verdict, "a pipe")
}

func writeSnapshots(t *testing.T, dir string, snapshots ...contract.Snapshot) {
	t.Helper()
	for _, snapshot := range snapshots {
		data, err := contract.MarshalSnapshot(snapshot)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, contract.SnapshotFile(snapshot.ID)), data, 0o600))
	}
}

// CheckWithSnapshots takes the directory of the snapshots of the build and reads it as CompareDirectories does: through
// an os.Root, regular files only and refused before they are opened (a link, inside or outside the folder, and a pipe
// are not opened, and a pipe cannot hold the check up), within the folder bound. Anything it cannot use leaves the
// detail unverifiable, which is not a pass; a directory that is not there is the same.
func TestCheckWithSnapshotsReadsADirectoryWithinItsRoot(t *testing.T) {
	detail := item("field:x.M.f=1:singular:string:json=f", 1)
	full := surfaceOf(hostRow, 2, detail, item(rpcA, 0))
	index := indexOf(rowOf(full))
	facts := factsOf(use(hostRow, 1, detail.Key))
	unverifiable := func(report contract.VerifyReport, name string) {
		t.Helper()
		require.Equal(t, contract.VerifyUnverified, report.Verdict, name)
		require.Equal(t, []string{"contract.detail-unverifiable info"}, rulesOf(report), name)
	}

	dir := t.TempDir()
	writeSnapshots(t, dir, full)
	pass := contract.CheckWithSnapshots(facts, index, dir)
	require.Equal(t, contract.VerifyPass, pass.Verdict, "%+v", pass.Findings)

	outside := t.TempDir()
	writeSnapshots(t, outside, full)
	linked := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(outside, contract.SnapshotFile(hostRow)),
		filepath.Join(linked, contract.SnapshotFile(hostRow))))
	unverifiable(contract.CheckWithSnapshots(facts, index, linked), "a link out of the folder")

	inside := t.TempDir()
	writeSnapshots(t, inside, full)
	require.NoError(t, os.Rename(filepath.Join(inside, contract.SnapshotFile(hostRow)),
		filepath.Join(inside, "real.json")))
	require.NoError(t, os.Symlink("real.json", filepath.Join(inside, contract.SnapshotFile(hostRow))))
	unverifiable(contract.CheckWithSnapshots(facts, index, inside), "a link inside the folder")

	piped := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(piped, contract.SnapshotFile(hostRow)), 0o600))
	unverifiable(contract.CheckWithSnapshots(facts, index, piped), "a pipe, which is not opened")

	unverifiable(contract.CheckWithSnapshots(facts, index, filepath.Join(dir, "absent")), "a directory that is not there")
	unverifiable(contract.CheckWithSnapshots(facts, index, filepath.Join(dir, contract.SnapshotFile(hostRow))),
		"a path that is a file")
}

// A folder on disk is read through the root of the folder, as regular files only: a link, to a file outside the folder
// or inside it, and a pipe, are unreadable and never opened (a pipe with no writer would block the open).
func TestADirectoryIsReadWithinItsRoot(t *testing.T) {
	good := surfaceOf("sdk/a@1", 0, item("rpc:x.S.A:i->o", 0))
	this, that := t.TempDir(), t.TempDir()
	writeSnapshots(t, this, good)
	writeSnapshots(t, that, good)
	report := contract.CompareDirectories(this, that)
	require.NoError(t, report.Err)
	require.Equal(t, contract.VerdictCompatible, report.Verdict())

	outside := t.TempDir()
	writeSnapshots(t, outside, good)
	secret := filepath.Join(outside, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("secret-token-123"), 0o600))

	linked := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(outside, contract.SnapshotFile(good.ID)),
		filepath.Join(linked, contract.SnapshotFile(good.ID))))
	report = contract.CompareDirectories(linked, that)
	require.Equal(t, contract.VerdictUnreadable, report.Verdict(), "a link to a snapshot outside the folder")
	require.Equal(t, contract.VerdictUnreadable, verdictOf(t, report, good.ID).Verdict)

	inside := t.TempDir()
	writeSnapshots(t, inside, surfaceOf("sdk/b@1", 0))
	require.NoError(t, os.Symlink(contract.SnapshotFile("sdk/b@1"), filepath.Join(inside, contract.SnapshotFile(good.ID))))
	report = contract.CompareDirectories(inside, that)
	require.Equal(t, contract.VerdictUnreadable, verdictOf(t, report, good.ID).Verdict, "a link inside the folder too")

	piped := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(piped, contract.SnapshotFile(good.ID)), 0o600))
	report = contract.CompareDirectories(piped, that)
	require.Equal(t, contract.VerdictUnreadable, verdictOf(t, report, good.ID).Verdict, "a pipe is not opened to be read")

	// A folder that is not one, and a folder that is not there, are errors, and name nothing of the path.
	for _, path := range []string{secret, filepath.Join(this, "absent")} {
		report = contract.CompareDirectories(path, that)
		require.ErrorIs(t, report.Err, contract.ErrUnreadable)
		require.NotContains(t, report.Err.Error(), path)
	}
}
