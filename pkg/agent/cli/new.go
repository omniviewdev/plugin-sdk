package cli

import (
	"bytes"
	"crypto/rand"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

const (
	publicFileMode = 0o644
	publicDirMode  = 0o755

	templateRoot = "templates"
	// tempAttempts bounds the random names tried for the file that holds the new plugin.yaml.
	tempAttempts = 16

	codePluginFolder = "plugin_folder"
)

// templates holds the files of the agent/ folder that ov agent new writes.
//
//go:embed templates
var templates embed.FS

// scaffoldSpec lists what the templates hold, as the agent key of plugin.yaml.
func scaffoldSpec() config.AgentSpec {
	return config.AgentSpec{
		Instructions: "agent/instructions.md",
		Prompts:      []string{"agent/prompts/explain_resource.prompt.md"},
		Skills:       []string{"agent/skills/inspect_resource"},
	}
}

// hooks are seams for tests. beforeCreate is called with the name, relative to the plugin folder, of each file or
// folder that ov is about to create there, after ov checked that it was absent and before it creates it.
type hooks struct {
	beforeCreate func(root *os.Root, name string)
}

func (h hooks) before(root *os.Root, name string) {
	if h.beforeCreate != nil {
		h.beforeCreate(root, name)
	}
}

func newCommand(h hooks) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "new [plugin-id]",
		Short: "Create a plugin folder with an agent pack, or add a pack to a plugin",
		Long: "With a plugin id, create the folder <plugin-id> with a plugin.yaml that declares the agent " +
			"capability, and an agent folder with instructions, one prompt, one skill with one reference, and " +
			"one eval case. With --dir, write the same agent folder inside an existing plugin and add the agent " +
			"capability and key to its plugin.yaml, keeping its comments and the order of its keys. --dir refuses " +
			"a plugin.yaml that fails the strict manifest decode, one that already declares an agent pack, and " +
			"a folder that already has an agent entry. Files are written inside the plugin folder only. The result " +
			"passes ov agent lint; edit the placeholder text before you ship it.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("dir") {
				if len(args) != 0 || dir == "" {
					return cliexit.Usage("pass a plugin id or --dir <plugin-folder>, not both")
				}
				return addToPlugin(cmd, dir, h)
			}
			if len(args) != 1 {
				return cliexit.Usage("pass a plugin id, or --dir <plugin-folder>")
			}
			return createPlugin(cmd, args[0])
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "Add an agent pack to the plugin in this folder")
	return cmd
}

func createPlugin(cmd *cobra.Command, id string) error {
	if err := ident.CheckPluginID(id); err != nil {
		return cliexit.Usage(err.Error())
	}
	manifest, err := newManifest(id)
	if err != nil {
		return err
	}
	parent, err := os.OpenRoot(".")
	if err != nil {
		return failedToWrite(err)
	}
	defer parent.Close()
	if mkdirErr := parent.Mkdir(id, publicDirMode); mkdirErr != nil {
		if errors.Is(mkdirErr, fs.ErrExist) {
			return cliexit.Fail(cliexit.StatusFailure, codeNewFailed, fmt.Sprintf("%q already exists", id))
		}
		return failedToWrite(mkdirErr)
	}
	root, err := openCreated(parent, id)
	if err != nil {
		_ = parent.Remove(id)
		return failedToWrite(err)
	}
	defer root.Close()
	// Publish the manifest last. Even an interrupted scaffold cannot be installed.
	c := &creator{root: root}
	writeErr := writeTemplates(c)
	if writeErr == nil {
		writeErr = c.createFile("README.md", []byte(fmt.Sprintf(readmeText, displayName(id))))
	}
	if writeErr == nil {
		writeErr = c.createFile(manifestName, manifest)
	}
	if writeErr != nil {
		c.rollback()
		// The folder is removed only if it is empty: nothing of another creator is deleted.
		_ = parent.Remove(id)
		return failedToWrite(writeErr)
	}
	if _, printErr := fmt.Fprintf(cmd.OutOrStdout(), "Created %q.\n", id); printErr != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	return nil
}

const readmeText = "# %s\n\nEdit the files under `agent/`, then run `ov agent lint` from this directory.\n\n" +
	"Before distributing this plugin, set `license` in `plugin.yaml`.\n"

// newManifest returns the plugin.yaml of an agent-only plugin.
func newManifest(id string) ([]byte, error) {
	name := displayName(id)
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(yamlIndent)
	err := encoder.Encode(struct {
		ID           string           `yaml:"id"`
		Name         string           `yaml:"name"`
		Version      string           `yaml:"version"`
		Description  string           `yaml:"description"`
		Capabilities []string         `yaml:"capabilities"`
		Agent        config.AgentSpec `yaml:"agent"`
	}{
		ID: id, Name: name, Version: "0.1.0", Description: "Guidance for agents about " + name + ".",
		Capabilities: []string{string(capability.Agent)}, Agent: scaffoldSpec(),
	})
	if err = errors.Join(err, encoder.Close()); err != nil {
		return nil, cliexit.Fail(cliexit.StatusFailure, codeNewFailed, "plugin.yaml cannot be written")
	}
	// The manifest that is written is the manifest that the strict decoder accepts.
	if _, err = decodeManifest(out.Bytes()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// displayName turns a plugin id such as my-plugin into My Plugin.
func displayName(id string) string {
	words := strings.FieldsFunc(id, func(r rune) bool { return r == '-' || r == '.' })
	for i, word := range words {
		words[i] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(words, " ")
}

// checkPluginFolder refuses a plugin folder that is a link or not a folder, in the words of the loader (see
// agent.LoadDir), so that what new writes is always something lint can read.
func checkPluginFolder(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case err != nil:
		return cliexit.Fail(cliexit.StatusFailure, codeNewFailed, "the plugin folder cannot be opened")
	case info.Mode()&fs.ModeSymlink != 0:
		return cliexit.Fail(cliexit.StatusInvalid, codePluginFolder,
			"the plugin folder is a symbolic link; pass the resolved folder")
	case !info.IsDir():
		return cliexit.Fail(cliexit.StatusInvalid, codePluginFolder, "the plugin folder must be a folder")
	}
	return nil
}

func addToPlugin(cmd *cobra.Command, dir string, h hooks) error {
	if err := checkPluginFolder(dir); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return cliexit.Fail(cliexit.StatusFailure, codeNewFailed, "the plugin folder cannot be opened")
	}
	defer root.Close()
	data, info, err := readManifest(root, codeNewFailed)
	if err != nil {
		return err
	}
	meta, err := decodeManifest(data)
	if err != nil {
		return err
	}
	if meta.Agent != nil {
		return cliexit.Fail(cliexit.StatusInvalid, "agent_declared", "plugin.yaml already declares an agent pack")
	}
	switch _, statErr := root.Lstat(agentFolder); {
	case statErr == nil:
		return cliexit.Fail(cliexit.StatusInvalid, "agent_exists", "the plugin folder already has an agent entry")
	case !errors.Is(statErr, fs.ErrNotExist):
		return failedToWrite(statErr)
	}
	edited, err := addAgentKey(data, scaffoldSpec())
	if err != nil {
		return err
	}
	// The manifest that is written is the manifest that the strict decoder accepts, and that lint can read.
	if _, err = decodeManifest(edited); err != nil {
		return err
	}
	if len(edited) > maxManifestBytes {
		return cliexit.Fail(cliexit.StatusFailure, codeNewFailed,
			fmt.Sprintf("plugin.yaml would be larger than %d bytes with the agent key", maxManifestBytes))
	}
	c := &creator{root: root, h: h}
	writeErr := writeTemplates(c)
	if writeErr != nil && len(c.created) == 0 && errors.Is(writeErr, fs.ErrExist) {
		// Another creator made the agent entry after the check. It is theirs: ov removes nothing.
		return cliexit.Fail(cliexit.StatusInvalid, "agent_exists", "the plugin folder already has an agent entry")
	}
	if writeErr == nil {
		writeErr = replaceManifest(c, edited, info.Mode().Perm())
	}
	if writeErr != nil {
		c.rollback()
		return failedToWrite(writeErr)
	}
	_, printErr := fmt.Fprintf(cmd.OutOrStdout(), "Added the agent pack to %q. Run ov agent lint %q.\n", dir, dir)
	if printErr != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	return nil
}

const agentFolder = config.AgentDir

// failedToWrite reports an I/O failure of a write. The system error names a path of the person's own folder.
func failedToWrite(err error) error {
	return cliexit.Fail(cliexit.StatusFailure, codeNewFailed, shown(err.Error()))
}

// openCreated opens the folder name that Mkdir just made in parent, as a root of its own, and checks that it is
// that folder and not something swapped in for it.
func openCreated(parent *os.Root, name string) (*os.Root, error) {
	stated, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !stated.IsDir() {
		return nil, fmt.Errorf("%s must be a folder, not a link", name)
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(stated, opened) {
		root.Close()
		return nil, fmt.Errorf("%s changed while opening", name)
	}
	return root, nil
}

// creator creates the files and folders of one run in root, and remembers each one it made. A failed run removes
// those and nothing else: it never removes an entry that was there before it, or that another creator made.
type creator struct {
	root *os.Root
	h    hooks
	// created holds the names, in the order they were made.
	created []string
}

// mkdir creates the folder name, which must not exist.
func (c *creator) mkdir(name string) error {
	c.h.before(c.root, name)
	if err := c.root.Mkdir(filepath.FromSlash(name), publicDirMode); err != nil {
		return err
	}
	c.created = append(c.created, name)
	return nil
}

// createFile creates the file name, a slash path, and writes data to it. The file must not exist.
func (c *creator) createFile(name string, data []byte) error {
	c.h.before(c.root, name)
	file, err := c.root.OpenFile(filepath.FromSlash(path.Clean(name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, publicFileMode)
	if err != nil {
		return err
	}
	c.created = append(c.created, name)
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

// createTemp creates a new file in the plugin folder, so that a rename from it stays inside one folder, under a
// random name that no existing file has: a name that exists is skipped, never reused.
func (c *creator) createTemp(perm os.FileMode) (*os.File, string, error) {
	for range tempAttempts {
		name := ".plugin.yaml." + rand.Text() + ".tmp"
		c.h.before(c.root, name)
		file, err := c.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		c.created = append(c.created, name)
		return file, name, nil
	}
	return nil, "", errors.New("no free name for a temporary file")
}

// rollback removes what this run made, the latest first. A folder goes only when it is empty.
func (c *creator) rollback() {
	for i := len(c.created) - 1; i >= 0; i-- {
		_ = c.root.Remove(filepath.FromSlash(c.created[i]))
	}
	c.created = nil
}

// writeTemplates writes the agent/ files of the templates. A file that exists is an error.
func writeTemplates(c *creator) error {
	return fs.WalkDir(templates, templateRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == templateRoot {
			return err
		}
		name := strings.TrimPrefix(p, templateRoot+"/")
		if d.IsDir() {
			return c.mkdir(name)
		}
		data, readErr := templates.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		return c.createFile(name, data)
	})
}

// replaceManifest replaces plugin.yaml with data, through a new file renamed over it, so a failed write leaves the
// old manifest in place and the manifest never holds half of the new text. The new file has the mode of the old
// one: the process umask does not apply.
func replaceManifest(c *creator, data []byte, perm os.FileMode) error {
	file, name, err := c.createTemp(perm)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Chmod(perm)
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err = c.root.Rename(name, manifestName); err != nil {
		return err
	}
	// The temporary file is the manifest now.
	c.created = c.created[:len(c.created)-1]
	return nil
}
