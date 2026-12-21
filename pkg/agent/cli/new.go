package cli

import (
	"bytes"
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
	// manifestTemp is the name of the file that holds the new plugin.yaml until it replaces the old one.
	manifestTemp = ".plugin.yaml.ov-new"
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

func newCommand() *cobra.Command {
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
				return addToPlugin(cmd, dir)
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
	writeErr := writeTemplates(root)
	if writeErr == nil {
		name := displayName(id)
		writeErr = writeNewFile(root, "README.md", []byte(fmt.Sprintf(readmeText, name)))
	}
	if writeErr == nil {
		writeErr = writeNewFile(root, manifestName, manifest)
	}
	if writeErr != nil {
		_ = parent.RemoveAll(id)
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

func addToPlugin(cmd *cobra.Command, dir string) error {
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
	// The manifest that is written is the manifest that the strict decoder accepts.
	if _, err = decodeManifest(edited); err != nil {
		return err
	}
	writeErr := writeTemplates(root)
	if writeErr == nil {
		writeErr = replaceManifest(root, edited, info.Mode().Perm())
	}
	if writeErr != nil {
		_ = root.RemoveAll(agentFolder)
		_ = root.Remove(manifestTemp)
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

// writeTemplates writes the agent/ files of the templates into root. A file that exists is an error.
func writeTemplates(root *os.Root) error {
	return fs.WalkDir(templates, templateRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == templateRoot {
			return err
		}
		name := strings.TrimPrefix(p, templateRoot+"/")
		if d.IsDir() {
			return root.Mkdir(filepath.FromSlash(name), publicDirMode)
		}
		data, readErr := templates.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		return writeNewFile(root, name, data)
	})
}

// writeNewFile creates the file name, a slash path, in root and writes data to it. The file must not exist.
func writeNewFile(root *os.Root, name string, data []byte) error {
	file, err := root.OpenFile(filepath.FromSlash(path.Clean(name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, publicFileMode)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

// replaceManifest replaces plugin.yaml with data, through a new file renamed over it, so a failed write leaves the
// old manifest in place and the manifest never holds half of the new text.
func replaceManifest(root *os.Root, data []byte, perm os.FileMode) error {
	file, err := root.OpenFile(manifestTemp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return root.Rename(manifestTemp, manifestName)
}
