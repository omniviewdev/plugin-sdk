package cli

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/internal/scaffold"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

const (
	publicFileMode = 0o644
	publicDirMode  = 0o755

	templateRoot = "templates"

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
	// afterOpenFolder is called once the plugin folder of --dir is open and before ov looks at what it opened.
	afterOpenFolder func()
	// now is the clock that names a run of ov agent eval. It is time.Now when nil.
	now func() time.Time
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
			return createPlugin(cmd, args[0], h)
		},
	}
	cmd.Flags().StringVar(&dir, "dir", "", "Add an agent pack to the plugin in this folder")
	return cmd
}

func createPlugin(cmd *cobra.Command, id string, h hooks) error {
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
	root, folder, err := scaffold.OpenCreated(parent, id)
	if err != nil {
		return failedToWrite(err)
	}
	defer root.Close()
	// Publish the manifest last. Even an interrupted scaffold cannot be installed.
	c := &scaffold.Creator{Root: root, Before: h.beforeCreate}
	writeErr := writeTemplates(c)
	if writeErr == nil {
		writeErr = c.CreateFile("README.md", []byte(fmt.Sprintf(readmeText, scaffold.DisplayName(id))))
	}
	if writeErr == nil {
		writeErr = c.CreateFile(manifestName, manifest)
	}
	if writeErr != nil {
		c.Rollback()
		// The folder is removed only if it is the folder this run made and it is empty.
		scaffold.RemoveIfSame(parent, id, folder)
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
	name := scaffold.DisplayName(id)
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

// openPluginFolder opens the plugin folder dir, and then checks what it opened: the path must be a folder and not a
// link, in the words of the loader (see agent.LoadDir), and must be the folder that was opened. So what new writes
// is always in the folder it checked, and is something lint can read.
func openPluginFolder(dir string, h hooks) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, cliexit.Fail(cliexit.StatusFailure, codeNewFailed, "the plugin folder cannot be opened")
	}
	if h.afterOpenFolder != nil {
		h.afterOpenFolder()
	}
	info, err := os.Lstat(dir)
	switch {
	case err != nil:
		err = cliexit.Fail(cliexit.StatusFailure, codeNewFailed, "the plugin folder cannot be opened")
	case info.Mode()&fs.ModeSymlink != 0:
		err = cliexit.Fail(cliexit.StatusInvalid, codePluginFolder,
			"the plugin folder is a symbolic link; pass the resolved folder")
	case !info.IsDir():
		err = cliexit.Fail(cliexit.StatusInvalid, codePluginFolder, "the plugin folder must be a folder")
	default:
		opened, statErr := root.Stat(".")
		if statErr != nil || !os.SameFile(info, opened) {
			err = cliexit.Fail(cliexit.StatusFailure, codeNewFailed, "the plugin folder changed while it was opened")
		}
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func addToPlugin(cmd *cobra.Command, dir string, h hooks) error {
	root, err := openPluginFolder(dir, h)
	if err != nil {
		return err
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
	c := &scaffold.Creator{Root: root, Before: h.beforeCreate}
	writeErr := writeTemplates(c)
	if writeErr != nil && c.Empty() && errors.Is(writeErr, fs.ErrExist) {
		// Another creator made the agent entry after the check. It is theirs: ov removes nothing.
		return cliexit.Fail(cliexit.StatusInvalid, "agent_exists", "the plugin folder already has an agent entry")
	}
	if writeErr == nil {
		writeErr = replaceManifest(c, data, edited, info.Mode().Perm())
	}
	if writeErr != nil {
		c.Rollback()
		var failure *cliexit.Error
		if errors.As(writeErr, &failure) {
			return failure
		}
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

// writeTemplates writes the agent/ files of the templates. A file that exists is an error.
func writeTemplates(c *scaffold.Creator) error {
	return fs.WalkDir(templates, templateRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == templateRoot {
			return err
		}
		name := strings.TrimPrefix(p, templateRoot+"/")
		if d.IsDir() {
			return c.Mkdir(name)
		}
		data, readErr := templates.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		return c.CreateFile(name, data)
	})
}

// replaceManifest replaces plugin.yaml with data, through a new file renamed over it, so a failed write leaves the
// old manifest in place and the manifest never holds half of the new text. The new file has the mode of the old
// one: the process umask does not apply.
func replaceManifest(c *scaffold.Creator, original, data []byte, perm os.FileMode) error {
	file, name, err := c.CreateTemp(".plugin.yaml.", perm)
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
	// The rename replaces whatever is at plugin.yaml. Refuse if it is not the text that was read and edited.
	current, _, err := readManifest(c.Root, codeNewFailed)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, original) {
		return cliexit.Fail(cliexit.StatusFailure, "manifest_changed",
			"plugin.yaml changed while ov worked; nothing was written")
	}
	if err = c.Root.Rename(name, manifestName); err != nil {
		return err
	}
	// The temporary file is the manifest now.
	c.Renamed()
	return nil
}
