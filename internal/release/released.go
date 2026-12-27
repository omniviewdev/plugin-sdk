package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// releasedFolder holds a module file and a sum file for each release that internal/compat holds the tree against. Its
// suite asks for those of a release once the CHANGELOG has a section after it: the release after it adds them.
const releasedFolder = "internal/compat/released"

// releasedFiles are the module file and the sum file of tag, from the root of the repository.
func releasedFiles(tag string) []string {
	base := path.Join(releasedFolder, tag)
	return []string{base + ".mod", base + ".sum"}
}

// releasedMissing is whether the tree holds releases to be held against and lacks a file of tag.
func releasedMissing(dir, tag string) (bool, error) {
	there := func(name string) (bool, error) {
		_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name)))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("release: %s cannot be read: %w", name, err)
		}
		return true, nil
	}
	held, err := there(path.Join(releasedFolder, "go.mod"))
	if err != nil || !held {
		return false, err
	}
	for _, name := range releasedFiles(tag) {
		found, findErr := there(name)
		if findErr != nil || !found {
			return !found, findErr
		}
	}
	return false, nil
}

// releasedModule is the module file that builds the released side on tag: it requires that release, with the replace
// lines of its go.mod, since Go takes none from a dependency. `go mod tidy` adds the rest.
func releasedModule(ctx context.Context, dir, tag string) ([]byte, error) {
	text, err := git(ctx, dir, "show", tag+":go.mod")
	if err != nil {
		return nil, fmt.Errorf("release: the go.mod of %s cannot be read: %w", tag, err)
	}
	of, err := modfile.Parse("go.mod", []byte(text), nil)
	if err != nil {
		return nil, fmt.Errorf("release: the go.mod of %s cannot be read: %w", tag, err)
	}
	if of.Go == nil {
		return nil, fmt.Errorf("release: the go.mod of %s names no Go version", tag)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "module %s/%s\n\ngo %s\n\nrequire %s %s\n",
		modulePath, releasedFolder, of.Go.Version, modulePath, tag)
	named := func(m module.Version) string { return strings.TrimSpace(m.Path + " " + m.Version) }
	for _, replace := range of.Replace {
		fmt.Fprintf(&out, "\nreplace %s => %s\n", named(replace.Old), named(replace.New))
	}
	return []byte(out.String()), nil
}

// addReleased writes the files of tag and returns their names with the function that takes them away again. A failure
// leaves none behind.
func addReleased(ctx context.Context, dir, tag string, tools ProtoTools) ([]string, func(), error) {
	data, err := releasedModule(ctx, dir, tag)
	if err != nil {
		return nil, nil, err
	}
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("release: %w", err)
	}
	defer tree.Close()
	names := releasedFiles(tag)
	var made []string
	for _, name := range names {
		if _, err = tree.Lstat(name); errors.Is(err, os.ErrNotExist) {
			made = append(made, filepath.Join(dir, filepath.FromSlash(name)))
		}
	}
	remove := func() {
		for _, name := range made {
			_ = os.Remove(name)
		}
	}
	if err = replaceFile(tree, names[0], data, documentMode); err != nil {
		return nil, nil, err
	}
	var output bytes.Buffer
	folder := filepath.Join(dir, filepath.FromSlash(releasedFolder))
	if err = tools.Run(ctx, folder, &output, "go", "mod", "tidy", "-modfile="+path.Base(names[0])); err != nil {
		remove()
		return nil, nil, fmt.Errorf("release: %s cannot be made: %w\n%s", names[1], err, tail(output.String()))
	}
	return names, remove, nil
}

// tail is the end of what a program said.
func tail(output string) string {
	if len(output) > maxOutputTail {
		output = output[len(output)-maxOutputTail:]
	}
	return strings.TrimSpace(output)
}
