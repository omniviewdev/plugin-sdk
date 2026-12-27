package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/childproc"
	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/internal/scaffold"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
	"github.com/omniviewdev/plugin-sdk/templates"
)

const (
	// The strings of the template that stand for the plugin's id and name. No other spelling of either is in it.
	templateID   = "template-ui"
	templateName = "Template UI"
	// templateDir is the folder of the template in templates.UI.
	templateDir = "ui"
	// The same of templates.Resource, and the module path that stands for the one of the new plugin.
	resourceID     = "template-resource"
	resourceName   = "Template Resource"
	resourceDir    = "resource"
	resourceModule = "omniview.local/" + resourceID
	// moduleRoot is the start of the module path of a plugin whose author names none.
	moduleRoot = "omniview.local/"
	goModName  = "go.mod"

	kindUI       = "ui"
	kindResource = "resource"
	// windows is runtime.GOOS there, where the shells differ.
	windows = "windows"

	manifestName = "plugin.yaml"
	readmeName   = "README.md"
	uiDir        = "ui"

	maxNameRunes = 64
	// namedOthers is how many of the files that refuse a folder are named.
	namedOthers = 5
	newDirMode  = 0o755
	// firstStableHost is the first release of Omniview that draws what the template holds.
	firstStableHost = "v0.37.0"

	// installDeadline is how long pnpm has to install.
	installDeadline = 10 * time.Minute
	// installWait is how long the output of pnpm may stay open after it has ended.
	installWait = 5 * time.Second
	// installTail is how much of a failed install's output is kept, and installLines how many lines of it are shown.
	installTail  = 8 << 10
	installLines = 20

	codeNew = "new_failed"
)

// newHooks are seams for tests.
type newHooks struct {
	// beforeCreate is called with the name, relative to the plugin folder, of each file or folder that ov is about to
	// create there.
	beforeCreate func(root *os.Root, name string)
	// deadline replaces installDeadline when it is not zero.
	deadline time.Duration
}

type newOptions struct {
	name      string
	dir       string
	kind      string
	module    string
	noInstall bool
}

func newCommand(h newHooks) *cobra.Command {
	var opts newOptions
	cmd := &cobra.Command{
		Use:   "new <plugin-id>",
		Short: "Create a plugin that runs",
		Long: "Create the folder <plugin-id> with a plugin of one kind, its tests included:\n\n" +
			"  ui        only UI: one page and one tab on each Kubernetes Deployment (the default)\n" +
			"  resource  a Go backend with one connection and one type, which the app lists, and a page\n\n" +
			"Then fetch what it needs: go mod tidy for a backend and pnpm install in its ui/ folder, which need Go, Node " +
			"and pnpm.\n\n" +
			"The id is two characters or more of lower case letters, digits and hyphens. It cannot change after the " +
			"plugin is first installed.\n\n" +
			"A folder that exists is refused. With --dir the folder may exist when it holds nothing but .git, " +
			".gitignore, README.md and LICENSE; those are kept.\n\n" +
			"For a theme use ov theme new, for an agent pack ov agent new.\n\n" +
			"Exit status: 0 success, 1 a refused folder, 2 command usage, 5 a write or an install failed.",
		Args: exactly(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("dir") && opts.dir == "" {
				return cliexit.Usage("--dir needs a folder")
			}
			if !cmd.Flags().Changed("name") {
				opts.name = scaffold.DisplayName(args[0])
			}
			if err := opts.checkKind(cmd.Flags().Changed("module"), args[0]); err != nil {
				return cliexit.Usage(err.Error())
			}
			return createPlugin(cmd, args[0], opts, h)
		},
	}
	cmd.Flags().StringVar(&opts.kind, "kind", kindUI, "What to start: "+kindUI+" or "+kindResource)
	cmd.Flags().StringVar(&opts.name, "name", "", "Name that people see; by default made from the id")
	cmd.Flags().StringVar(&opts.dir, "dir", "", "Folder to create the plugin in; by default ./<plugin-id>")
	cmd.Flags().StringVar(&opts.module, "module", "",
		"Go module path of a plugin with a backend; by default "+moduleRoot+"<plugin-id>")
	cmd.Flags().BoolVar(&opts.noInstall, "no-install", false, "Do not run go mod tidy and pnpm install")
	return cmd
}

// checkKind refuses a kind that there is none of, and a module path where there is no Go or that Go would not take.
func (o *newOptions) checkKind(moduleGiven bool, id string) error {
	switch {
	case o.kind != kindUI && o.kind != kindResource:
		return errors.New("--kind is " + kindUI + " or " + kindResource)
	case o.kind == kindUI && moduleGiven:
		return errors.New("--module is for a plugin with a backend: --kind " + kindResource)
	case !moduleGiven:
		o.module = moduleRoot + id
	case module.CheckImportPath(o.module) != nil:
		return errors.New("--module is not a module path that Go takes, such as github.com/you/" + id)
	}
	return nil
}

// checkNewID is the id rule of the SDK and, on top, the marketplace's: no dot, and two characters or more.
func checkNewID(id string) error {
	if err := ident.CheckPluginID(id); err != nil {
		return err
	}
	if len(id) < 2 || strings.Contains(id, ".") {
		return errors.New("plugin id must be two characters or more and hold no dot: the marketplace takes no other")
	}
	return nil
}

// checkName refuses a name that a manifest, a program or a page would not show as it was typed.
func checkName(name string) error {
	refused := func(r rune) bool { return !unicode.IsPrint(r) || r == '<' || r == '>' || r == '\\' }
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameRunes ||
		strings.ContainsFunc(name, refused) {
		return fmt.Errorf("--name must be 1 to %d printable characters without <, > or a backslash", maxNameRunes)
	}
	return nil
}

func createPlugin(cmd *cobra.Command, id string, opts newOptions, h newHooks) error {
	if err := checkNewID(id); err != nil {
		return cliexit.Usage(err.Error())
	}
	name := strings.TrimSpace(opts.name)
	if err := checkName(name); err != nil {
		return cliexit.Usage(err.Error())
	}
	folder := opts.dir
	if folder == "" {
		folder = id
	}
	absolute, err := filepath.Abs(folder)
	if err != nil {
		return failedNew(err)
	}
	workspace := opts.kind == kindResource && workspaceAbove(absolute)
	files, err := pluginFiles(id, name, opts.kind, opts.module, workspace)
	if err != nil {
		return cliexit.Fail(cliexit.StatusFailure, codeNew, err.Error())
	}
	kept, err := writePlugin(folder, opts.dir != "", files, h)
	if err != nil {
		return err
	}

	var out strings.Builder
	fmt.Fprintf(&out, "Created %s\n", printable(filepath.ToSlash(folder)))
	for _, name := range kept {
		fmt.Fprintf(&out, "kept %s\n", name)
	}
	if _, err = io.WriteString(cmd.OutOrStdout(), out.String()); err != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	if !opts.noInstall {
		steps := installs(folder, opts.kind)
		for i := range steps {
			if err = install(cmd, steps[i:], h); err != nil {
				return err
			}
		}
	}

	if _, err = io.WriteString(cmd.OutOrStdout(), nextSteps(folder, absolute, opts, workspace)); err != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	return nil
}

// workspaceAbove says that the go command, run in folder, would use a workspace. It cannot list a plugin that was just
// made, so go test and go build would refuse the plugin there.
func workspaceAbove(folder string) bool {
	switch set := os.Getenv("GOWORK"); set {
	case "off":
		return false
	case "", "auto":
	default:
		return true
	}
	for dir := folder; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

// nextSteps is what to type next, from the folder that ov ran in.
func nextSteps(folder, absolute string, opts newOptions, workspace bool) string {
	var out strings.Builder
	if opts.kind == kindResource {
		fmt.Fprintf(&out, "  cd %s\n", word(filepath.ToSlash(folder)))
		if opts.noInstall {
			out.WriteString("  go mod tidy\n  cd ui\n  pnpm install\n  cd ..\n")
		}
		switch {
		case !workspace:
			out.WriteString("  go test ./...\n")
		case runtime.GOOS == windows:
			out.WriteString("  $env:GOWORK = 'off'\n  go test ./...\n")
		default:
			out.WriteString("  GOWORK=off go test ./...\n")
		}
		out.WriteString("  ov plugin check\n")
	} else {
		fmt.Fprintf(&out, "  cd %s\n", word(filepath.ToSlash(filepath.Join(folder, uiDir))))
		if opts.noInstall {
			out.WriteString("  pnpm install\n")
		}
		out.WriteString("  pnpm test\n  pnpm run build\n  ov plugin check ..\n")
	}
	fmt.Fprintf(&out, "  Omniview: Plugins > + > Link a development folder… > %s\n", printable(filepath.ToSlash(absolute)))
	return out.String()
}

type pluginFile struct {
	name string // A slash path in the plugin folder.
	data []byte
}

// pluginFiles are the files of a new plugin of one kind: those of its template under its id, name and module path, a
// README of its own and, last, the manifest, so that a folder that holds half a plugin cannot be linked.
func pluginFiles(id, name, kind, modulePath string, workspace bool) ([]pluginFile, error) {
	yamlID, err := yamlScalar(id)
	if err != nil {
		return nil, err
	}
	yamlName, err := yamlScalar(name)
	if err != nil {
		return nil, err
	}
	// checkName lets no backslash and no line break through, so the quote is all that needs one.
	quoted := "'" + strings.ReplaceAll(name, "'", `\'`) + "'"
	files, err := templateFiles(kind, strings.NewReplacer(
		"id: "+templateID, "id: "+yamlID,
		"name: "+templateName, "name: "+yamlName,
		// The name of package.json is not the bare id: a plugin called react would have the name of a package that the
		// app shares, and its build refuses its own files as a copy of that package.
		`"`+templateID+`"`, `"omniview-plugin-`+id+`"`,
		"'"+templateID+"'", "'"+id+"'",
		"'"+templateName+"'", quoted,
	), strings.NewReplacer(
		resourceModule, modulePath,
		"id: "+resourceID, "id: "+yamlID,
		"name: "+resourceName, "name: "+yamlName,
		`"`+resourceID+`"`, `"`+id+`"`,
		"'"+resourceName+"'", quoted,
	))
	if err != nil {
		return nil, err
	}
	var manifest, packageJSON []byte
	files = slices.DeleteFunc(files, func(f pluginFile) bool {
		switch f.name {
		case manifestName:
			manifest = f.data
			return true
		case path.Join(uiDir, "package.json"):
			packageJSON = f.data
		}
		return false
	})
	pin, err := runtimePin(packageJSON)
	if err != nil {
		return nil, err
	}
	manifest = withMinVersion(manifest, pin)

	// The manifest that is written is the one the SDK's loader reads back with this id and name.
	var meta config.PluginMeta
	if err = meta.Load(bytes.NewReader(manifest)); err != nil {
		return nil, err
	}
	if meta.ID != id || meta.Name != name {
		return nil, errors.New("plugin.yaml would not hold the id and the name as given")
	}
	readme := fmt.Appendf(nil, newReadme, markdown(name), meta.Description, id)
	if kind == kindResource {
		goEnv := ""
		if workspace {
			goEnv = "GOWORK=off "
		}
		readme = fmt.Appendf(nil, resourceReadme, markdown(name), meta.Description, id, goEnv)
	}
	return append(files,
		pluginFile{name: readmeName, data: readme},
		pluginFile{name: manifestName, data: manifest}), nil
}

const newReadme = "# %s\n\n%s\n\n" +
	"## Test and build\n\n```sh\ncd ui\npnpm install\npnpm test\npnpm run build\ncd ..\nov plugin check\n```\n\n" +
	"Commit `ui/pnpm-lock.yaml`.\n\n" +
	"## Run it in Omniview\n\nIn the desktop app of an Omniview with the new interface: **Plugins**, **+**, " +
	"**Link a development folder…**, and pick the folder that holds `plugin.yaml`.\n\n" +
	"## Pack it\n\n```sh\n(cd ui && pnpm run build)\nov plugin pack --version 0.1.0\n" +
	"ov plugin verify dist/%s.tar.gz\n```\n"

const resourceReadme = "# %s\n\n%s\n\n" +
	"`pkg/` is the backend: `provider.go` says which types there are and reads them. `ui/` is what the plugin adds to " +
	"the window; its entry `Notes` opens the app's own list of the type.\n\n" +
	"## Test\n\n```sh\ngo mod tidy\n%[4]sgo test ./...\n(cd ui && pnpm install && pnpm test && pnpm run build)\n" +
	"ov plugin check\n```\n\nCommit `go.sum` and `ui/pnpm-lock.yaml`.\n\n" +
	"## Run it in Omniview\n\nIn the desktop app of an Omniview with the new interface: **Plugins**, **+**, " +
	"**Link a development folder…**, and pick the folder that holds `plugin.yaml`.\n\n" +
	"## Pack it\n\n```sh\nmkdir -p build/$(go env GOOS)_$(go env GOARCH)\n" +
	"%[4]sgo build -o build/$(go env GOOS)_$(go env GOARCH)/plugin ./pkg\n(cd ui && pnpm run build)\n" +
	"ov plugin pack --binaries build --version 0.1.0\n" +
	"ov plugin verify dist/%[3]s-$(go env GOOS)_$(go env GOARCH).tar.gz\n```\n"

// templateFiles are the files of the template of the kind, each with its own strings replaced. Each replacer goes over
// a file once: what replaces one string is never read for another.
func templateFiles(kind string, ui, resource *strings.Replacer) ([]pluginFile, error) {
	var files []pluginFile
	add := func(source fs.ReadFileFS, from, to string, replace *strings.Replacer) error {
		data, err := source.ReadFile(from)
		if err == nil {
			files = append(files, pluginFile{name: to, data: []byte(replace.Replace(string(data)))})
		}
		return err
	}
	// Of a plugin with a backend the UI template gives what builds a UI, and nothing of what it draws.
	err := fs.WalkDir(templates.UI, templateDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		to := strings.TrimPrefix(p, templateDir+"/")
		if kind == kindResource && (to == manifestName || strings.HasPrefix(to, uiDir+"/src/")) {
			return nil
		}
		return add(templates.UI, p, to, ui)
	})
	if err != nil || kind != kindResource {
		return files, err
	}
	err = fs.WalkDir(templates.Resource, resourceDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		to := strings.TrimPrefix(p, resourceDir+"/")
		if to == goModName+".txt" {
			to = goModName
		}
		return add(templates.Resource, p, to, resource)
	})
	return files, err
}

// yamlScalar is s as a YAML string: quoted where a reader would take it for something else.
func yamlScalar(s string) (string, error) {
	data, err := yaml.Marshal(s)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(data), "\n"), nil
}

// runtimePin is the version of @omniviewdev/runtime that package.json names.
func runtimePin(packageJSON []byte) (string, error) {
	var manifest map[string]any
	if err := json.Unmarshal(packageJSON, &manifest); err != nil {
		return "", err
	}
	dependencies, _ := manifest["dependencies"].(map[string]any)
	pin, ok := dependencies["@omniviewdev/runtime"].(string)
	if !ok {
		return "", errors.New("the template names no @omniviewdev/runtime")
	}
	return pin, nil
}

// withMinVersion names the Omniview that the plugin needs, when the packages it is built from are those of a stable
// release. A nightly build of Omniview calls itself an earlier release and would refuse the key, so with such a pin the
// manifest stays as the template has it.
func withMinVersion(manifest []byte, pin string) []byte {
	v := "v" + pin
	if !semver.IsValid(v) || semver.Prerelease(v) != "" || semver.Compare(v, firstStableHost) < 0 {
		return manifest
	}
	kept := slices.DeleteFunc(bytes.SplitAfter(manifest, []byte("\n")), func(line []byte) bool {
		return bytes.HasPrefix(line, []byte("#"))
	})
	return append(bytes.Join(kept, nil), "min_ide_version: "+pin+"\n"...)
}

// keptFiles may be in the folder of --dir: what a fresh repository holds. systemFiles are those that a desktop leaves
// in any folder it has shown: they are nobody's, and do not count.
//
//nolint:gochecknoglobals // Fixed lists.
var (
	keptFiles   = []string{".git", ".gitignore", "LICENSE", readmeName}
	systemFiles = []string{".DS_Store", "Thumbs.db", "desktop.ini"}
)

// writePlugin writes files into folder, and gives the files of the folder that it left as they were. A folder that is
// there is refused unless mayExist and it holds nothing but keptFiles. A failed run removes what it made and nothing
// else.
func writePlugin(folder string, mayExist bool, files []pluginFile, h newHooks) ([]string, error) {
	// A link named with a separator after it would be followed by Lstat and not refused.
	if trimmed := strings.TrimRight(filepath.ToSlash(folder), "/"); trimmed != "" {
		folder = filepath.FromSlash(trimmed)
	}
	parent, err := os.OpenRoot(filepath.Dir(folder))
	if err != nil {
		return nil, failedNew(err)
	}
	defer parent.Close()
	base := filepath.Base(folder)
	root, kept, made, err := openPluginFolder(parent, folder, mayExist)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	c := &scaffold.Creator{Root: root, Before: h.beforeCreate}
	// ui/ is made first and must be new: of two runs on one folder only one gets past this.
	err = c.Mkdir(uiDir)
	for i := 0; err == nil && i < len(files); i++ {
		file := files[i]
		// What the repository already has is the author's: its README and its .gitignore stay.
		if slices.Contains(kept, file.name) {
			continue
		}
		if dir := path.Dir(file.name); dir != "." {
			err = c.EnsureDir(dir)
		}
		if err == nil {
			err = c.CreateFile(file.name, file.data)
		}
	}
	if err != nil {
		c.Rollback()
		// Only the folder this run made, and only when it is empty.
		scaffold.RemoveIfSame(parent, base, made)
		return nil, failedNew(err)
	}
	return kept, nil
}

// openPluginFolder opens folder, which is in parent. It makes it, and gives its identity, or, with mayExist, takes a
// folder that is there and lists what that keeps.
func openPluginFolder(parent *os.Root, folder string, mayExist bool) (*os.Root, []string, os.FileInfo, error) {
	if mayExist {
		switch info, err := os.Lstat(folder); {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, nil, nil, failedNew(err)
		case !info.IsDir():
			return nil, nil, nil, refusedFolder(folder, "is not a folder")
		default:
			root, kept, failed := openExisting(folder)
			return root, kept, nil, failed
		}
	}
	base := filepath.Base(folder)
	if err := parent.Mkdir(base, newDirMode); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, nil, nil, refusedFolder(folder, "already exists")
		}
		return nil, nil, nil, failedNew(err)
	}
	root, made, err := scaffold.OpenCreated(parent, base)
	if err != nil {
		return nil, nil, nil, failedNew(err)
	}
	return root, nil, made, nil
}

// openExisting opens the folder of --dir, checks that it is the folder at that path, and lists what it keeps. Anything
// else in it refuses the folder.
func openExisting(folder string) (*os.Root, []string, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, nil, failedNew(err)
	}
	refuse := func(err error) (*os.Root, []string, error) {
		root.Close()
		return nil, nil, err
	}
	info, err := os.Lstat(folder)
	if err != nil {
		return refuse(failedNew(err))
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return refuse(refusedFolder(folder, "changed while it was opened"))
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return refuse(failedNew(err))
	}
	var kept, others []string
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case slices.Contains(keptFiles, name):
			kept = append(kept, name)
		case entry.IsDir() || !slices.ContainsFunc(systemFiles, func(f string) bool { return strings.EqualFold(f, name) }):
			others = append(others, printable(name))
		}
	}
	if len(others) > 0 {
		return refuse(refusedFolder(folder, "holds "+strings.Join(others[:min(len(others), namedOthers)], ", ")+
			"; it may hold .git, README.md, LICENSE and .gitignore only"))
	}
	return root, kept, nil
}

func refusedFolder(folder, why string) error {
	return cliexit.Fail(cliexit.StatusInvalid, "plugin_folder", printable(filepath.ToSlash(folder))+" "+why)
}

func failedNew(err error) error {
	return cliexit.Fail(cliexit.StatusFailure, codeNew, printable(err.Error()))
}

// step is a program that fetches what a new plugin needs, run in dir. Its arguments are fixed, so that nothing the
// author typed is on its command line, which a Windows .cmd file would read again.
type step struct {
	dir, program string
	args, env    []string
	// shown is the command as a person types it, and missing says how to get the program.
	shown, missing string
}

// command is the line that a person runs when the step failed.
func (s step) command() string { return s.shown + " in " + printable(filepath.ToSlash(s.dir)) }

// installs are the steps of a new plugin of the kind, in order.
func installs(folder, kind string) []step {
	pnpm := step{
		dir: filepath.Join(folder, uiDir), program: "pnpm",
		// A new plugin has no lockfile, which pnpm in CI would otherwise refuse.
		args: []string{"install", "--no-frozen-lockfile"}, shown: "pnpm install",
		missing: "install it with: npm install -g pnpm",
	}
	if kind != kindResource {
		return []step{pnpm}
	}
	// A workspace file of a folder above is not the plugin's, and the app builds it without.
	tidy := step{
		dir: folder, program: "go", args: []string{"mod", "tidy"}, env: []string{"GOWORK=off"},
		shown:   "go mod tidy",
		missing: "install it from https://go.dev/dl/",
	}
	return []step{tidy, pnpm}
}

// install runs the first of the steps that are left, and says all of them when it fails.
func install(cmd *cobra.Command, left []step, h newHooks) error {
	s := left[0]
	commands := make([]string, len(left))
	for i, next := range left {
		commands[i] = next.command()
	}
	later := "; the files are kept. Run " + strings.Join(commands, ", then ")
	program, err := exec.LookPath(s.program)
	if err != nil {
		return cliexit.Fail(cliexit.StatusFailure, "install", s.program+" was not found ("+s.missing+")"+later)
	}
	if _, err = fmt.Fprintln(cmd.ErrOrStderr(), "Running "+s.shown+"…"); err != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	deadline := installDeadline
	if h.deadline != 0 {
		deadline = h.deadline
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), deadline)
	defer cancel()
	output := &childproc.Tail{Limit: installTail}
	run := exec.CommandContext(ctx, program, s.args...)
	run.Dir, run.Stdout, run.Stderr, run.WaitDelay = s.dir, output, output, installWait
	run.Env = append(os.Environ(), s.env...)
	err = childproc.Run(run)
	if err == nil || errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		return nil
	}
	why := s.shown + " failed (" + err.Error() + ")"
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		why = fmt.Sprintf("%s did not end within %s", s.shown, deadline)
	case ctx.Err() != nil:
		why = s.shown + " was interrupted"
	}
	if _, werr := io.WriteString(cmd.ErrOrStderr(), lastLines(output.Bytes(), installLines)); werr != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	return cliexit.Fail(cliexit.StatusFailure, "install", why+later)
}

// escapes are the terminal control sequences that a program writes to colour its output.
var escapes = regexp.MustCompile("\x1b(\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(\x07|\x1b\\\\)?)")

// lastLines are the last n lines of output, indented and unable to drive a terminal.
func lastLines(output []byte, n int) string {
	lines := strings.Split(strings.TrimRight(escapes.ReplaceAllString(string(output), ""), "\r\n"), "\n")
	var out strings.Builder
	for _, line := range lines[max(0, len(lines)-n):] {
		// A tab is how go sets a reason apart, not something to replace with a mark.
		if line = strings.TrimRight(printable(strings.ReplaceAll(line, "\t", " ")), " ?"); line != "" {
			out.WriteString("  " + line + "\n")
		}
	}
	return out.String()
}

// printable is s with every character that is not printable replaced, so that a file name cannot drive a terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}

// word is path as one word of the command that ov prints: nothing in it is run or expanded when the line is pasted.
func word(path string) string {
	path = printable(path)
	// A name that begins with a dash would be read as a flag.
	if strings.HasPrefix(path, "-") {
		path = "./" + path
	}
	plain := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-/", r) }
	switch {
	case !strings.ContainsFunc(path, func(r rune) bool { return !plain(r) }) && runtime.GOOS != windows:
		return path
	case runtime.GOOS != windows:
		return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	// cmd.exe knows only double quotes, in which PowerShell still expands $ and a backtick.
	case strings.ContainsAny(path, "$`"):
		return "'" + strings.ReplaceAll(path, "'", "''") + "'"
	case strings.ContainsFunc(path, func(r rune) bool { return !plain(r) && r != ':' }):
		return `"` + path + `"`
	}
	return path
}

// markdown is s as plain text of a Markdown line.
func markdown(s string) string {
	var out strings.Builder
	for _, r := range s {
		if strings.ContainsRune("`*_{}[]()#+-!|~&", r) {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}
