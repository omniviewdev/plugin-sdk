//go:build unix

package contract_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

func writeSnapshots(t *testing.T, dir string, snapshots ...contract.Snapshot) {
	t.Helper()
	for _, snapshot := range snapshots {
		data, err := contract.MarshalSnapshot(snapshot)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, contract.SnapshotFile(snapshot.ID)), data, 0o600))
	}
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
