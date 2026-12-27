package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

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

// destination is where the stamped index goes: the folder, opened once, and the name of a file that is not there yet.
// The file is created through that handle and no other: the folder that was checked is the folder that is written to,
// whatever happens to its path meanwhile (a link put in its place, a rename).
type destination struct {
	folder *os.Root
	name   string
}

// close lets go of the folder, if there is one.
func (d destination) close() {
	if d.folder != nil {
		_ = d.folder.Close()
	}
}

// sameAsAny is whether the folder is one of the others, by identity (the same device and file) and not by name, which a
// case-insensitive file system, a link or a mount can make differ.
func sameAsAny(folder os.FileInfo, others []os.FileInfo) bool {
	for _, other := range others {
		if os.SameFile(folder, other) {
			return true
		}
	}
	return false
}

// checkIndexOut is the rule for --index-out, checked before anything is written. The index of the release is an
// artifact that leaves the repository, so the destination is:
//   - an absolute path, named by the caller (the command line makes a relative one absolute from its own directory);
//   - in a folder that is there, outside the working tree and outside the git directory, which keeps the committed
//     files (the index and the snapshots among them), .git and the rest of the tree out of reach. The folder is opened
//     once, kept open through the checks and written through, and it is compared with the tree and the git directory
//     (and each of their parents) by identity, not by name;
//   - a file that is not there yet and is never overwritten, nor written through a symbolic link.
//
// The caller closes the destination.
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
	parent := filepath.Dir(path)
	folder, err := os.OpenRoot(parent)
	if err != nil {
		return destination{}, refuse(ReasonPath, "the folder of --index-out is not there")
	}
	checked := destination{folder: folder, name: name}
	if err = checkFolder(ctx, opts.Dir, parent, checked); err != nil {
		checked.close()
		return destination{}, err
	}
	return checked, nil
}

// checkFolder checks the opened folder of a destination: that it is a folder, that it is the one at its path (resolved
// now), that neither it nor any folder above it is the working tree or a git directory, and that the file is not there.
func checkFolder(ctx context.Context, dir, parent string, checked destination) error {
	held, err := checked.folder.Stat(".")
	if err != nil || !held.IsDir() {
		return refuse(ReasonPath, "the folder of --index-out is not there")
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return refuse(ReasonPath, "the folder of --index-out is not there")
	}
	byPath, err := os.Stat(resolved)
	if err != nil || !os.SameFile(held, byPath) {
		return refuse(ReasonPath, "the folder of --index-out changed while it was checked")
	}
	protected, err := protectedFolders(ctx, dir)
	if err != nil {
		return err
	}
	for above := resolved; ; above = filepath.Dir(above) {
		info, statErr := os.Stat(above)
		if statErr != nil {
			return refuse(ReasonPath, "the folder of --index-out cannot be checked")
		}
		if sameAsAny(info, protected) {
			return refuse(ReasonPath,
				"--index-out is inside the working tree or the git directory: name a file outside the repository")
		}
		if filepath.Dir(above) == above {
			break
		}
	}
	if _, err = checked.folder.Lstat(checked.name); err == nil {
		return refuse(ReasonPath, "--index-out is a file that is there already: it is never overwritten")
	} else if !errors.Is(err, os.ErrNotExist) {
		return refuse(ReasonPath, "--index-out cannot be checked")
	}
	return nil
}

// protectedFolders are the folders that a release never writes into outside of CHANGELOG.md: the working tree, and the
// git directory of the repository and of the one it shares, which is outside the tree for a linked work tree. They are
// returned as what they are on disk, to be compared by identity.
func protectedFolders(ctx context.Context, dir string) ([]os.FileInfo, error) {
	treeInfo, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("release: %w", err)
	}
	folders := []os.FileInfo{treeInfo}
	for _, query := range []string{"--absolute-git-dir", "--git-common-dir"} {
		answer, gitErr := git(ctx, dir, "rev-parse", query)
		if gitErr != nil {
			return nil, fmt.Errorf("release: %w", gitErr)
		}
		if !filepath.IsAbs(answer) {
			answer = filepath.Join(dir, answer)
		}
		info, statErr := os.Stat(answer)
		if statErr != nil {
			return nil, fmt.Errorf("release: %w", statErr)
		}
		folders = append(folders, info)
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
	file, err := out.folder.OpenFile(out.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, documentMode)
	if err != nil {
		return refuse(ReasonPath, "--index-out cannot be created: it is a new file, never an overwrite")
	}
	if _, err = file.Write(stamped); err != nil {
		_ = file.Close()
		_ = out.folder.Remove(out.name)
		return fmt.Errorf("release: the index cannot be written: %w", err)
	}
	if err = file.Close(); err != nil {
		return fmt.Errorf("release: the index cannot be written: %w", err)
	}
	return nil
}

// settleChangelog is whether CHANGELOG.md already holds the section of this tree for the tag, and writes it when it
// does not and --write asks. A section that is there and says something else is a refusal: it was written by hand, or
// by another tree. The file is read and replaced inside the working tree only if it is a regular file (never a link),
// and replaced whole: the new text is written to a new file that is renamed over the old one.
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
		return false, refuse(ReasonPath, "%s is not a regular file (a link, a folder): it is not written", changelogFile)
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

// writePins puts the package.json with the moved pins in the place of the old one.
func writePins(dir string, template pins) error {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("release: %w", err)
	}
	defer tree.Close()
	return replaceFile(tree, templatePins, template.updated, template.mode)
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
