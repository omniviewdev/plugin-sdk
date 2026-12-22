package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// maxChangelog bounds the CHANGELOG.md that is read: a changelog of one section per release is far smaller.
const maxChangelog = 8 << 20

const (
	changelogFile = "CHANGELOG.md"
	// changelogTemp is where the new CHANGELOG.md is written before it takes the place of the old one. It is made with
	// O_EXCL: a file left there by something else is a failure, not something to write through.
	changelogTemp = ".CHANGELOG.md.release.tmp"
)

// destination is where the stamped index goes: a folder that was resolved (no symbolic link left in it), and the name of
// a file that is not there yet.
type destination struct {
	dir, name string
}

// within is whether path is base or below it.
func within(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkIndexOut is the rule for --index-out, checked before anything is written. The index of the release is an artifact
// that leaves the repository, so the destination is:
//   - an absolute path, named by the caller (the command line makes a relative one absolute from its own directory);
//   - in a folder that is there, outside the working tree and outside the git directory, which keeps the committed
//     files (the index and the snapshots among them), .git and the rest of the tree out of reach;
//   - a file that is not there yet and is never overwritten, nor written through a symbolic link.
func checkIndexOut(ctx context.Context, opts Options) (destination, error) {
	path := opts.IndexOut
	if !filepath.IsAbs(path) {
		return destination{}, refuse(ReasonPath, "--index-out is an absolute path")
	}
	path = filepath.Clean(path)
	name := filepath.Base(path)
	if name == "." || name == string(filepath.Separator) {
		return destination{}, refuse(ReasonPath, "--index-out names a file")
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return destination{}, refuse(ReasonPath, "the folder of --index-out is not there")
	}
	if info, statErr := os.Stat(dir); statErr != nil || !info.IsDir() {
		return destination{}, refuse(ReasonPath, "the folder of --index-out is not there")
	}
	protected, err := protectedFolders(ctx, opts.Dir)
	if err != nil {
		return destination{}, err
	}
	for _, folder := range protected {
		if within(dir, folder) {
			return destination{}, refuse(ReasonPath,
				"--index-out is inside the working tree or the git directory: name a file outside the repository")
		}
	}
	if _, err = os.Lstat(filepath.Join(dir, name)); err == nil {
		return destination{}, refuse(ReasonPath, "--index-out is a file that is there already: it is never overwritten")
	} else if !errors.Is(err, os.ErrNotExist) {
		return destination{}, refuse(ReasonPath, "--index-out cannot be checked")
	}
	return destination{dir: dir, name: name}, nil
}

// protectedFolders are the folders that a release never writes into outside of CHANGELOG.md: the working tree, and the
// git directory of the repository and of the one it shares, which is outside the tree for a linked work tree.
func protectedFolders(ctx context.Context, dir string) ([]string, error) {
	tree, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("release: %w", err)
	}
	folders := []string{tree}
	for _, query := range []string{"--absolute-git-dir", "--git-common-dir"} {
		answer, gitErr := git(ctx, dir, "rev-parse", query)
		if gitErr != nil {
			return nil, fmt.Errorf("release: %w", gitErr)
		}
		if !filepath.IsAbs(answer) {
			answer = filepath.Join(dir, answer)
		}
		resolved, resolveErr := filepath.EvalSymlinks(answer)
		if resolveErr != nil {
			return nil, fmt.Errorf("release: %w", resolveErr)
		}
		folders = append(folders, resolved)
	}
	return folders, nil
}

// writeStampedIndex writes the committed index with the version and the commit of this release in its build record. The
// committed file holds neither: it is generated from the tree, and a commit cannot hold its own hash. The file is made
// new, through the resolved folder, so that nothing is overwritten and no link is followed.
func writeStampedIndex(dir string, out destination, plan Plan) error {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("release: %w", err)
	}
	defer tree.Close()
	data, err := tree.ReadFile(filepath.Join("pkg", "contract", "index.json"))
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
	folder, err := os.OpenRoot(out.dir)
	if err != nil {
		return refuse(ReasonPath, "the folder of --index-out cannot be opened")
	}
	defer folder.Close()
	file, err := folder.OpenFile(out.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, documentMode)
	if err != nil {
		return refuse(ReasonPath, "--index-out cannot be created: it is a new file, never an overwrite")
	}
	if _, err = file.Write(stamped); err != nil {
		_ = file.Close()
		_ = folder.Remove(out.name)
		return fmt.Errorf("release: the index cannot be written: %w", err)
	}
	if err = file.Close(); err != nil {
		return fmt.Errorf("release: the index cannot be written: %w", err)
	}
	return nil
}

// settleChangelog is whether CHANGELOG.md already holds the section of this tree for the tag, and writes it when it does
// not and --write asks. A section that is there and says something else is a refusal: it was written by hand, or by
// another tree. The file is read and replaced inside the working tree only if it is a regular file (never a link), and
// replaced whole: the new text is written to a new file that is renamed over the old one.
func settleChangelog(opts Options, plan Plan) (bool, error) {
	tree, err := os.OpenRoot(opts.Dir)
	if err != nil {
		return false, fmt.Errorf("release: %w", err)
	}
	defer tree.Close()
	mode := os.FileMode(documentMode)
	var existing []byte
	switch info, statErr := tree.Lstat(changelogFile); {
	case errors.Is(statErr, os.ErrNotExist):
	case statErr != nil:
		return false, fmt.Errorf("release: %s cannot be read: %w", changelogFile, statErr)
	case !info.Mode().IsRegular():
		return false, refuse(ReasonPath, "%s is not a regular file (a link, a folder): a release does not write it", changelogFile)
	default:
		mode = info.Mode().Perm()
		if existing, err = readBounded(tree, changelogFile); err != nil {
			return false, err
		}
	}
	if found, has := existingSection(string(existing), plan.Tag); has {
		if !sameBody(found, plan.Section) {
			return false, refuse(ReasonExists,
				"%s has a section of %s that is not the contract changes of this tree: fix or remove it", changelogFile, plan.Tag)
		}
		return true, nil // The section is written and is right: the release is clear to tag.
	}
	if opts.Write {
		if err = replaceFile(tree, changelogFile, []byte(withSection(string(existing), plan.Section)), mode); err != nil {
			return false, err
		}
	}
	return false, nil
}

// readBounded reads a file of the tree through the limit.
func readBounded(tree *os.Root, name string) ([]byte, error) {
	file, err := tree.Open(name)
	if err != nil {
		return nil, fmt.Errorf("release: %s cannot be read: %w", name, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxChangelog+1))
	if err != nil {
		return nil, fmt.Errorf("release: %s cannot be read: %w", name, err)
	}
	if len(data) > maxChangelog {
		return nil, fmt.Errorf("release: %s is larger than the limit", name)
	}
	return data, nil
}

// replaceFile writes data to a new file next to name and renames it over name.
func replaceFile(tree *os.Root, name string, data []byte, mode os.FileMode) error {
	file, err := tree.OpenFile(changelogTemp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("release: %s cannot be written: %w", name, err)
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = tree.Rename(changelogTemp, name)
	}
	if err != nil {
		_ = tree.Remove(changelogTemp)
		return fmt.Errorf("release: %s cannot be written: %w", name, err)
	}
	return nil
}
