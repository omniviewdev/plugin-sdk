package contractgen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// ErrNoBaseline reports that the snapshots of a ref cannot be read: git is not installed, the directory is not a
// repository, or the ref is not there (a shallow checkout does not fetch the base).
var ErrNoBaseline = errors.New("contractgen: the baseline cannot be read")

const (
	// maxBaselineFiles bounds the snapshot files read from a ref; the table has far fewer surfaces.
	maxBaselineFiles = 1024
	// maxRevParseBytes bounds the answer of git to a ref: a commit id.
	maxRevParseBytes = 256
	// maxListBytes bounds the listing of the snapshot folder of a ref.
	maxListBytes = 1 << 20
)

// Against checks snapshots against a baseline: the snapshots that a git ref holds, which a working tree cannot say
// about itself. It returns one problem for each broken rule, each naming its surface, in the order of the snapshots:
//
//   - a surface that is not in the baseline starts at its first revision: revision 0, every item since 0;
//   - a surface that is in the baseline never has a revision below it;
//   - no item of the baseline is missing, and each keeps the revision that introduced it;
//   - every item that is not in the baseline has a revision above the baseline's revision for the surface.
//
// The last rule is what two branches that each add an item break when the second to merge took the same revision as the
// first: the fix is a rebase and a regeneration, which moves the surface on by one. A surface of the baseline that is
// no longer in the snapshots left the table with its major, which is for the change-control test, not for this check.
func Against(snapshots []contract.Snapshot, baseline map[string]contract.Snapshot) []string {
	var problems []string
	for _, current := range snapshots {
		base, known := baseline[current.ID]
		if !known {
			problems = append(problems, newSurfaceProblems(current)...)
			continue
		}
		problems = append(problems, againstBase(current, base)...)
	}
	return problems
}

func newSurfaceProblems(current contract.Snapshot) []string {
	later := func(item contract.Item) bool { return item.Since != 0 }
	if current.Revision == 0 && !slices.ContainsFunc(current.Items, later) {
		return nil
	}
	return []string{current.ID + ": the baseline does not hold this surface, " +
		"so it starts at revision 0 with every item since 0"}
}

func againstBase(current, base contract.Snapshot) []string {
	var problems []string
	if current.Revision < base.Revision {
		problems = append(problems, fmt.Sprintf("%s: the revision %d is below the baseline's %d: the history started again",
			current.ID, current.Revision, base.Revision))
	}
	since := map[string]int{}
	for _, item := range current.Items {
		since[item.Key] = item.Since
	}
	inBase := map[string]bool{}
	for _, item := range base.Items {
		inBase[item.Key] = true
		introduced, kept := since[item.Key]
		switch {
		case !kept:
			problems = append(problems, fmt.Sprintf(
				"%s: %s is in the baseline and not here: an item leaves only with a new major", current.ID, item.Key))
		case introduced != item.Since:
			problems = append(problems, fmt.Sprintf("%s: %s is since %d here and since %d in the baseline",
				current.ID, item.Key, introduced, item.Since))
		}
	}
	for _, item := range current.Items {
		if !inBase[item.Key] && item.Since <= base.Revision {
			problems = append(problems, fmt.Sprintf("%s: %s is new at revision %d, which is not above the baseline's %d: "+
				"another change took that revision; rebase and regenerate to move the surface on",
				current.ID, item.Key, item.Since, base.Revision))
		}
	}
	return problems
}

// ReadBaseline reads the snapshots that the commit of ref holds under SnapshotDir, by surface id, with git. A ref
// from before the folder existed holds none. ErrNoBaseline reports what cannot be read; the message of git is not
// carried, since it can name paths.
func ReadBaseline(ctx context.Context, dir, ref string) (map[string]contract.Snapshot, error) {
	if ref == "" || strings.HasPrefix(ref, "-") {
		return nil, fmt.Errorf("%w: the ref is not a ref", ErrNoBaseline)
	}
	commit, err := gitOutput(ctx, dir, maxRevParseBytes,
		"rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("%w: git cannot resolve the ref", ErrNoBaseline)
	}
	sha := strings.TrimSpace(string(commit))
	listing, err := gitOutput(ctx, dir, maxListBytes, "ls-tree", "-r", "-z", "--name-only", sha, "--", SnapshotDir)
	if err != nil {
		return nil, fmt.Errorf("%w: git cannot list the snapshots", ErrNoBaseline)
	}
	names := strings.Split(strings.TrimSuffix(string(listing), "\x00"), "\x00")
	if len(names) == 1 && names[0] == "" {
		return map[string]contract.Snapshot{}, nil
	}
	if len(names) > maxBaselineFiles {
		return nil, fmt.Errorf("%w: the ref holds more snapshot files than the limit", ErrNoBaseline)
	}
	baseline := map[string]contract.Snapshot{}
	for _, name := range names {
		if path.Dir(name) != SnapshotDir || !strings.HasSuffix(name, ".json") {
			return nil, fmt.Errorf("%w: the ref holds a file in the snapshot folder that is not a snapshot", ErrNoBaseline)
		}
		data, showErr := gitOutput(ctx, dir, contract.MaxSnapshotBytes, "show", sha+":"+name)
		if showErr != nil {
			return nil, fmt.Errorf("%w: git cannot read a snapshot", ErrNoBaseline)
		}
		snapshot, parseErr := contract.ParseSnapshot(data)
		if parseErr != nil {
			return nil, fmt.Errorf("%s: %w", path.Base(name), parseErr)
		}
		if checkErr := checkCompared(path.Base(name), snapshot); checkErr != nil {
			return nil, checkErr
		}
		baseline[snapshot.ID] = snapshot
	}
	return baseline, nil
}

// checkCompared is the checks of the format for a snapshot that another build, or another commit, wrote and that is to
// be compared with: its own checks, and that its file is the file of its id. The error names the file and none of the
// content.
func checkCompared(file string, snapshot contract.Snapshot) error {
	if err := contract.ValidateSnapshot(snapshot); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if contract.SnapshotFile(snapshot.ID) != file {
		return fmt.Errorf("%s holds the snapshot of another surface", file)
	}
	return nil
}

// GitEnvironment is the environment of a program that reads the repository of a directory it is given: the caller's,
// without the variables that relocate a repository (so that the answer is the directory's own and no other), with git
// never asking for a password, and with extra (KEY=value) set last.
func GitEnvironment(extra ...string) []string {
	// The variables with which git is pointed at another repository, another work tree, another index or other
	// objects than the ones of the directory it runs in.
	locationVariables := []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_PREFIX", "GIT_INDEX_VERSION", "GIT_QUARANTINE_PATH",
	}
	env := make([]string, 0, len(os.Environ())+len(extra)+1)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(locationVariables, name) {
			env = append(env, entry)
		}
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	return append(env, extra...)
}

// gitOutput runs git on the repository of dir (named with -C) and returns its standard output, read through a limit.
func gitOutput(ctx context.Context, dir string, limit int, args ...string) ([]byte, error) {
	// A fixed argument list: no shell, and the callers pass refs they have checked.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // See above.
	cmd.Env = GitEnvironment()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	_, readErr := io.Copy(&out, io.LimitReader(stdout, int64(limit)+1))
	tooLarge := out.Len() > limit
	if tooLarge {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	switch {
	case tooLarge:
		return nil, contract.ErrIndexTooLarge
	case readErr != nil:
		return nil, readErr
	case waitErr != nil:
		return nil, waitErr
	}
	return out.Bytes(), nil
}
