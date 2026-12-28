package pack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

const (
	uiFactsFile = "ui-facts.json"
	// A Windows binary has its own name in an archive.
	goosWindows = "windows"
	windowsExt  = ".exe"
	// dataModes are the mode bits that a file of data may have.
	dataModes = 0o666
	// hostOwner is the owner of a host's index and of its surfaces.
	hostOwner = "host"
	// maxPackedFactsBytes is the most bytes the contract.json that pack writes may be. A reader accepts more.
	maxPackedFactsBytes = 64 << 10
	describeSchema      = "schema/contract/describe/v1.json"
	digestPrefix        = "sha256:"
)

// Options says what Build packs.
type Options struct {
	// Dir is the root of the plugin's source.
	Dir string
	// Binaries holds <os>_<arch>/plugin[.exe], built by the caller; a plugin with no backend has none.
	Binaries string
	// UI is the folder of the built UI, with ui-facts.json beside assets/.
	UI string
	// Out is the folder that the archives are written into.
	Out string
	// Version and ID, when set, are stamped into the packed files.
	Version string
	ID      string
	// Host is a host's contract index folder and HostSDK the folder of the SDK module that host pins. Host alone is a
	// @omniviewdev/runtime package or its dist/contract, which hold both.
	Host    string
	HostSDK string
	// FactsOnly writes Out/contract.json and no archive.
	FactsOnly bool
	// SourceMaps packs source maps, which publishes the source they hold.
	SourceMaps bool
	// GoEnv is added to the environment of the go command that finds the SDK module, such as GOWORK=off.
	GoEnv []string

	tools tools
}

// ErrHostPair says that one of a host's two folders was given without the other.
var ErrHostPair = errors.New("pack: --host-sdk goes with --host")

// Result is what Build wrote.
type Result struct {
	Written []string
	// Unverified are the findings of a host check that could not judge all that the plugin uses.
	Unverified []contract.Finding
	// Warnings are what the archives hold that a host would not all use.
	Warnings []contract.Finding
}

// tools are what Build takes from outside itself.
type tools struct {
	BuildInfo buildInfoReader
	Module    moduleFinder
	Describe  describer
}

func (o *Options) defaultTools() {
	if o.tools.BuildInfo == nil {
		o.tools.BuildInfo = guardedBuildInfo
	}
	if o.tools.Module == nil {
		env := o.GoEnv
		o.tools.Module = func(ctx context.Context, dir string) (Module, error) { return findModule(ctx, dir, env...) }
	}
	if o.tools.Describe == nil {
		o.tools.Describe = func(ctx context.Context, binary string) ([]byte, error) {
			return runDescribe(ctx, binary, describeDeadline)
		}
	}
}

// binaryFile is one built binary, the digest it had before anything was read of it, and what its build info says.
type binaryFile struct {
	platform, path, digest string
	record                 buildRecord
}

// plugin is what Build learns of a plugin before it lists an archive.
type plugin struct {
	meta     config.PluginMeta
	manifest []byte
	binaries []binaryFile
	module   Module
	// index is the SDK index that the facts come from, and folder its snapshots.
	index   contract.Index
	indexID string
	// indexData is the bytes of the index of the source's SDK.
	indexData []byte
	// snapshots is the folder of the index's snapshot files, empty for this build's own.
	snapshots string
	ui        contract.UIFacts
}

// Build packs a plugin: it computes the facts of what was built, checks them against the SDK the binaries were built
// with, and against a host when one is given, and writes one archive per binary, or one for a plugin with none. It
// compiles nothing and downloads nothing. A failure writes no archive.
func Build(ctx context.Context, opts Options) (Result, error) {
	opts.defaultTools()
	switch {
	case opts.Host == "" && opts.HostSDK != "":
		return Result{}, ErrHostPair
	case opts.Host != "" && opts.HostSDK == "":
		_, dir, err := hostAlone(opts.Host)
		if err != nil {
			return Result{}, err
		}
		opts.Host, opts.HostSDK = dir, filepath.Join(dir, "sdk")
	case opts.Host != "":
		dir, err := contractFolder(opts.Host)
		if err != nil {
			return Result{}, err
		}
		opts.Host = dir
	}
	p, err := readPlugin(ctx, &opts)
	if err != nil {
		return Result{}, err
	}
	uses, err := p.uses(ctx, &opts)
	if err != nil {
		return Result{}, err
	}
	archives, facts, warnings, err := p.archives(&opts, uses)
	if err != nil {
		return Result{}, err
	}
	unverified, err := p.check(&opts, facts)
	if err != nil {
		return Result{}, err
	}
	var result Result
	if opts.FactsOnly {
		result, err = writeFacts(opts.Out, facts)
	} else {
		result, err = writeArchives(opts.Out, archives)
	}
	result.Unverified, result.Warnings = unverified, warnings
	return result, err
}

func readPlugin(ctx context.Context, opts *Options) (*plugin, error) {
	c := &collector{src: Source{Dir: opts.Dir, Version: opts.Version, ID: opts.ID}, held: map[string]int{}}
	meta, err := c.manifest()
	if err != nil {
		return nil, err
	}
	if meta.Version == "" {
		return nil, errors.New("pack: the manifest has no version; give one with --version")
	}
	p := &plugin{meta: meta, manifest: c.members[c.held[manifestName]].data}
	if meta.HasBackendCapabilities() {
		if opts.Binaries == "" {
			return nil, errors.New("pack: the manifest declares a backend capability: give the binaries with --binaries")
		}
		if err = p.readBinaries(ctx, opts); err != nil {
			return nil, err
		}
		return p, nil
	}
	if opts.Binaries != "" {
		return nil, errors.New("pack: --binaries was given and the manifest declares no backend capability")
	}
	if p.index, err = contract.SDKIndex(); err != nil {
		return nil, err
	}
	return p, nil
}

// binaryName is the name of the binary of a platform, <os>_<arch>.
func binaryName(platform string) string {
	if strings.HasPrefix(platform, goosWindows+"_") {
		return "plugin" + windowsExt
	}
	return "plugin"
}

// readBinaries reads the build info of every binary, finds the SDK module they were built with and reads its index.
func (p *plugin) readBinaries(ctx context.Context, opts *Options) error {
	entries, err := os.ReadDir(opts.Binaries)
	if err != nil {
		return fmt.Errorf("pack: the binaries folder cannot be read: %w", err)
	}
	var records []buildRecord
	for _, entry := range entries {
		platform := entry.Name()
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("pack: %q in the binaries folder is a link", platform)
		}
		if !entry.IsDir() {
			continue
		}
		name := binaryName(platform)
		binary := binaryFile{platform: platform, path: filepath.Join(opts.Binaries, platform, name)}
		// Hashed before anything is read of it: the archive must hold the bytes that the facts describe.
		if binary.digest, err = fileDigest(filepath.Join(opts.Binaries, platform), name); err != nil {
			return fmt.Errorf("pack: the binary of %s cannot be read: %w", platform, err)
		}
		info, unread := opts.tools.BuildInfo(binary.path)
		if unread != nil {
			return fmt.Errorf("pack: the build info of the binary of %s cannot be read: %w", platform, unread)
		}
		record, refused := recordOf(info, platform)
		if refused != nil {
			return refused
		}
		binary.record = record
		p.binaries, records = append(p.binaries, binary), append(records, binary.record)
	}
	if len(records) == 0 {
		return errors.New("pack: the manifest declares a backend capability and the binaries folder holds no binary")
	}
	if err = oneBuild(records); err != nil {
		return err
	}
	if err = p.readModule(ctx, opts, records[0]); err != nil {
		return err
	}
	// The SDK in the plugin's process may read the manifest strictly: a key that it does not know would end the plugin
	// at start.
	if key := unknownKey(p.manifest, p.index); key != "" {
		return fmt.Errorf("pack: the plugin SDK %s does not know the manifest key %q, so the plugin would not start: "+
			"build the plugin with a newer SDK", records[0].sdk, key)
	}
	for _, binary := range p.binaries {
		if err = p.sameCopy(binary.path); err != nil {
			return err
		}
	}
	return nil
}

func (p *plugin) readModule(ctx context.Context, opts *Options, built buildRecord) error {
	var err error
	if p.module, err = opts.tools.Module(ctx, opts.Dir); err != nil {
		return err
	}
	if p.module.Version != built.sdk || p.module.Sum != "" && built.sum != "" && p.module.Sum != built.sum {
		return fmt.Errorf("pack: the binary links SDK %s and the module of the source is %s", built.sdk, p.module.Version)
	}
	data, err := readFile(p.module.Dir, "pkg/contract/index.json", contract.MaxIndexBytes)
	if err != nil {
		return fmt.Errorf("pack: the SDK %s has no contract index: %w", built.sdk, err)
	}
	if p.index, err = contract.ParseIndex(data); err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	p.indexData, p.indexID = data, digestPrefix+hex.EncodeToString(sum[:])
	p.snapshots = filepath.Join(p.module.Dir, "pkg", "contract", "snapshots")
	return nil
}

// unknownKey is the first top-level key of the manifest that the SDK of index does not have, or "". A retired key is
// none: the loader that reads one takes only the empty form that earlier tools wrote.
func unknownKey(manifest []byte, index contract.Index) string {
	var document yaml.Node
	if yaml.Unmarshal(manifest, &document) != nil || len(document.Content) != 1 {
		return "" // The strict load of the manifest has refused it.
	}
	var known []contract.Item
	for _, surface := range index.Surfaces {
		if strings.HasPrefix(surface.ID, "sdk/manifest@") {
			known = surface.Items
		}
	}
	const pair = 2
	content := document.Content[0].Content
	for i := 0; i+1 < len(content); i += pair {
		key := content[i].Value
		if _, retired := config.RetiredKey(key); !retired &&
			!slices.ContainsFunc(known, func(item contract.Item) bool { return item.Key == "key:"+key }) {
			return key
		}
	}
	return ""
}

// sameCopy refuses a development binary that was not built with the SDK of the source. A build against a local copy
// has no version or sum to compare, and its go.mod may spell two folders alike; every plugin binary holds the index of
// the SDK that it was built with.
func (p *plugin) sameCopy(binary string) error {
	if p.module.Version != develSDK {
		return nil
	}
	holds, err := holdsText(binary, string(p.indexData))
	if err != nil {
		return err
	}
	if !holds {
		return errors.New("pack: a binary was built with another copy of the SDK than the source's: build it again")
	}
	return nil
}

// Describe runs the binary in describe mode and gives the document it printed. The binary must link the SDK module of
// the source in opts.Dir, and one that can describe; any other is not run.
func Describe(ctx context.Context, opts Options, binary string) ([]byte, error) {
	out, err := printed(ctx, opts, binary)
	if err != nil {
		return nil, err
	}
	if _, err = contract.ParseDescribe(out); err != nil {
		return nil, fmt.Errorf("pack: the binary did not print a description: %w", err)
	}
	return out, nil
}

// DescribeWithActions is Describe asking for the declared actions of the plugin's connections too. It runs the same
// binaries and no other, and gives what one printed, which is for contract.ParseDescribe to read.
func DescribeWithActions(ctx context.Context, opts Options, binary string) ([]byte, error) {
	if opts.tools.Describe == nil {
		opts.tools.Describe = func(ctx context.Context, binary string) ([]byte, error) {
			return runDescribe(ctx, binary, describeDeadline, describeActionsEnvironment+"=1")
		}
	}
	return printed(ctx, opts, binary)
}

// printed is what a binary that may be run printed in describe mode.
func printed(ctx context.Context, opts Options, binary string) ([]byte, error) {
	opts.defaultTools()
	info, err := opts.tools.BuildInfo(binary)
	if err != nil {
		return nil, fmt.Errorf("pack: the build info of the binary cannot be read: %w", err)
	}
	record, err := recordOf(info, runtime.GOOS+"_"+runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	p := &plugin{}
	if err = p.readModule(ctx, &opts, record); err != nil {
		return nil, err
	}
	if err = p.sameCopy(binary); err != nil {
		return nil, err
	}
	return p.run(ctx, &opts, binary)
}

// NotRunError is a binary that was not run, because it cannot describe itself: run, it would start as a plugin.
type NotRunError struct{ Why string }

func (e *NotRunError) Error() string { return "pack: " + e.Why }

// run runs a binary in describe mode, if the SDK module it links can describe: one from before is never run.
func (p *plugin) run(ctx context.Context, opts *Options, binary string) ([]byte, error) {
	if _, err := os.Stat(filepath.Join(p.module.Dir, filepath.FromSlash(describeSchema))); err != nil {
		return nil, &NotRunError{Why: "the SDK " + p.module.Version + " cannot describe a binary, so it is not run: " +
			"build the plugin with a newer SDK"}
	}
	// A build against a local copy of the SDK has no version to go by: the binary itself is asked.
	if p.module.Version == develSDK {
		holds, err := holdsText(binary, contract.DescribeFormat)
		if err != nil {
			return nil, err
		}
		if !holds {
			return nil, &NotRunError{Why: "the binary cannot describe itself, so it is not run: build it again with " +
				"the SDK of the source"}
		}
	}
	absolute, err := filepath.Abs(binary)
	if err != nil {
		return nil, err
	}
	return opts.tools.Describe(ctx, absolute)
}

// describe runs the binary of this platform and compares what it serves with what the manifest declares.
func (p *plugin) describe(ctx context.Context, opts *Options) (contract.Describe, error) {
	none := contract.Describe{}
	host := runtime.GOOS + "_" + runtime.GOARCH
	i := slices.IndexFunc(p.binaries, func(b binaryFile) bool { return b.platform == host })
	if i < 0 {
		return none, fmt.Errorf("pack: there is no binary for %s, which describes the plugin", host)
	}
	out, err := p.run(ctx, opts, p.binaries[i].path)
	if err != nil {
		return none, err
	}
	described, err := contract.ParseDescribe(out)
	if err != nil {
		return none, fmt.Errorf("pack: the binary did not print a description: %w", err)
	}
	if described.ID != p.meta.ID {
		return none, fmt.Errorf("pack: the binary describes itself as %q and the packed plugin is %q; build it with its id",
			described.ID, p.meta.ID)
	}
	return described, mismatches(p.meta.Capabilities, described.Capabilities)
}

// mismatches is K006: each backend capability that the manifest declares and the binary does not serve, or the reverse.
// Settings is left out of both, since the SDK serves it for every plugin.
func mismatches(declared, served []string) error {
	// Of the manifest only the backend capabilities are a binary's to serve. All that a binary serves counts, a name
	// that this build does not know included.
	settings := func(name string) bool { return name == string(capability.Settings) }
	want := slices.DeleteFunc(slices.Clone(declared), func(name string) bool {
		return !capability.Capability(name).IsBackend() || settings(name)
	})
	got := slices.DeleteFunc(slices.Clone(served), settings)
	var findings []contract.Finding
	for _, name := range want {
		if !slices.Contains(got, name) {
			findings = append(findings, contract.CapabilityMismatch(name))
		}
	}
	for _, name := range got {
		if !slices.Contains(want, name) {
			findings = append(findings, contract.CapabilityMismatch(name))
		}
	}
	if len(findings) == 0 {
		return nil
	}
	return &InvalidError{Findings: findings}
}

// uses makes the uses of the plugin: the SDK rows from what the binary says and the manifest holds, and the host rows
// that the UI build wrote.
func (p *plugin) uses(ctx context.Context, opts *Options) ([]contract.Use, error) {
	in := UsesInput{Index: p.index, Binary: len(p.binaries) > 0, Described: nil, Traits: nil, Manifest: p.manifest}
	if in.Binary {
		described, err := p.describe(ctx, opts)
		if err != nil {
			return nil, err
		}
		in.Described, in.Traits = described.Capabilities, described.Traits.Resource
	}
	uses, err := SDKUses(in)
	if err != nil {
		return nil, err
	}
	if !p.meta.HasUICapabilities() {
		return uses, nil
	}
	if p.ui, err = readUI(opts.UI, p.meta.ID); err != nil {
		return nil, err
	}
	// The UI build speaks for the host's surfaces. Those of the SDK are what the binary serves and the manifest holds.
	for _, use := range p.ui.Uses {
		if strings.HasPrefix(use.Surface, hostOwner+"/") {
			uses = append(uses, use)
		}
	}
	return uses, nil
}

// readUI reads the facts that the UI build wrote and holds its assets folder to them.
func readUI(dir, id string) (contract.UIFacts, error) {
	none := contract.UIFacts{}
	data, err := readFile(dir, uiFactsFile, contract.MaxUIFactsBytes)
	if err != nil {
		return none, fmt.Errorf("pack: %s cannot be read; build the UI with omniviewBundleV1(): %w", uiFactsFile, err)
	}
	facts, err := contract.ParseUIFacts(data)
	if err != nil {
		return none, err
	}
	if facts.PluginID != id {
		return none, fmt.Errorf("pack: the UI was built for %q and the packed plugin is %q", facts.PluginID, id)
	}
	listed := map[string]string{}
	for _, file := range facts.Files {
		listed[file.Path] = file.SHA256
	}
	err = fs.WalkDir(os.DirFS(dir), "assets", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		want, found := listed[name]
		if !found {
			return fmt.Errorf("pack: %q is not a file that %s lists", name, uiFactsFile)
		}
		delete(listed, name)
		got, err := fileDigest(dir, name)
		if err == nil && got != want {
			err = fmt.Errorf("pack: %q is not the file that %s lists", name, uiFactsFile)
		}
		return err
	})
	if err != nil {
		return none, err
	}
	for name := range listed {
		return none, fmt.Errorf("pack: %q is listed by %s and not there", path.Clean(name), uiFactsFile)
	}
	return facts, nil
}

// holdsText reports whether the file at path holds text, reading it in pieces.
func holdsText(path, text string) (bool, error) {
	file, _, closeFile, err := openRegular(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return false, err
	}
	// The buffer keeps the end of each piece, so that text across two pieces is found.
	buffer := make([]byte, scanBytes+len(text))
	kept, found := 0, false
	for !found && err == nil {
		var n int
		n, err = file.Read(buffer[kept:])
		filled := kept + n
		found = bytes.Contains(buffer[:filled], []byte(text))
		kept = min(filled, len(text)-1)
		copy(buffer, buffer[filled-kept:filled])
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return found, errors.Join(err, closeFile())
}

const scanBytes = 64 << 10

func fileDigest(dir, name string) (string, error) {
	file, _, closeFile, err := openRegular(dir, name)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	_, err = io.Copy(sum, file)
	if err = errors.Join(err, closeFile()); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// archive is one archive to write.
type archive struct {
	name    string
	members []Member
}

// archives lists each archive with its contract.json, and gives the facts of them all together.
func (p *plugin) archives(opts *Options, uses []contract.Use) (
	[]archive, contract.Facts, []contract.Finding, error,
) {
	manifest := sha256.Sum256(p.manifest)
	all := contract.Facts{
		Format: contract.FactsFormat, Plugin: contract.Plugin{ID: p.meta.ID, Version: p.meta.Version},
		Built: p.built(), ManifestDigest: digestPrefix + hex.EncodeToString(manifest[:]),
		Binaries: nil, Uses: uses, Offers: nil,
	}
	targets := p.binaries
	if len(targets) == 0 {
		targets = []binaryFile{{platform: "", path: "", record: buildRecord{}}}
	}
	out := make([]archive, 0, len(targets))
	var warnings []contract.Finding
	for _, target := range targets {
		src := Source{
			Dir: opts.Dir, Version: opts.Version, ID: opts.ID, Binary: target.path,
			Windows: target.record.goos == "windows", UIDir: "", UIFiles: nil,
			// With FactsOnly no archive is written, so no map leaves the machine.
			SourceMaps: opts.SourceMaps || opts.FactsOnly,
		}
		if p.meta.HasUICapabilities() {
			src.UIDir, src.UIFiles = opts.UI, p.ui.Files
		}
		collected, err := Collect(src)
		if err != nil {
			return nil, contract.Facts{}, nil, err
		}
		if err = p.unchanged(collected, target); err != nil {
			return nil, contract.Facts{}, nil, err
		}
		// The data files are the same of every target, and so is what is said of them.
		warnings = collected.Warnings
		facts := all
		name := p.meta.ID + ".tar.gz"
		if target.platform != "" {
			binary := contract.Binary{OS: target.record.goos, Arch: target.record.goarch, SHA256: target.digest}
			facts.Binaries = []contract.Binary{binary}
			all.Binaries = append(all.Binaries, binary)
			name = p.meta.ID + "-" + target.platform + ".tar.gz"
		}
		data, err := contract.MarshalFacts(facts)
		if err != nil {
			return nil, contract.Facts{}, nil, err
		}
		if err = withinBudget(data); err != nil {
			return nil, contract.Facts{}, nil, err
		}
		out = append(out, archive{name: name, members: append(collected.Members, NewMember(contract.FactsFile, data))})
	}
	return out, all, warnings, nil
}

// unchanged refuses an archive whose manifest or binary is not the one that the facts were made from.
func (p *plugin) unchanged(collected Package, target binaryFile) error {
	for _, member := range collected.Members {
		switch {
		case member.Name == manifestName && !bytes.Equal(member.data, p.manifest):
			return errors.New("pack: plugin.yaml changed while it was packed")
		case member.mode == binaryMode && member.digest != target.digest:
			return fmt.Errorf("pack: the binary of %s changed while it was packed", target.platform)
		}
	}
	return nil
}

// built is the build record: the SDK and Go of the binaries, and the versions that built the UI.
func (p *plugin) built() *contract.Built {
	built := contract.Built{Runtime: p.ui.Built.Runtime, Kit: p.ui.Built.Kit, VitePreset: p.ui.Built.VitePreset}
	if len(p.binaries) > 0 {
		record := p.binaries[0].record
		built.SDK, built.Go, built.SDKIndex = record.sdk, record.goVersion, p.indexID
	}
	if built == (contract.Built{}) {
		return nil
	}
	return &built
}

// snapshotRoots holds the snapshot folders that a check reads open until it is done.
type snapshotRoots []*os.Root

// folder is the snapshot files of dir, read as contract reads them: regular files only, so a pipe among them is not
// waited on. A folder that is not there holds none, and what needed one is unverified.
func (s *snapshotRoots) folder(dir string) (fs.FS, error) {
	root, err := os.OpenRoot(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return folders(nil), nil
	case err != nil:
		return nil, fmt.Errorf("pack: the snapshot folder cannot be opened: %w", err)
	}
	*s = append(*s, root)
	return contract.RootedFolder(root), nil
}

func (s snapshotRoots) close() error {
	var err error
	for _, root := range s {
		err = errors.Join(err, root.Close())
	}
	return err
}

// check runs tier 1: the SDK rows against the index they came from, and every row against a host that is given. It
// gives the findings of a host check that could not judge all of it.
func (p *plugin) check(opts *Options, facts contract.Facts) ([]contract.Finding, error) {
	var roots snapshotRoots
	unverified, err := p.checkWith(opts, facts, &roots)
	return unverified, errors.Join(err, roots.close())
}

func (p *plugin) checkWith(opts *Options, facts contract.Facts, roots *snapshotRoots) ([]contract.Finding, error) {
	sdkRows := facts
	sdkRows.Uses = slices.DeleteFunc(slices.Clone(facts.Uses), func(use contract.Use) bool {
		return !strings.HasPrefix(use.Surface, contract.IndexOwnerSDK+"/")
	})
	var report contract.VerifyReport
	if p.snapshots == "" {
		report = contract.Check(sdkRows, p.index)
	} else {
		folder, err := roots.folder(p.snapshots)
		if err != nil {
			return nil, err
		}
		report = contract.CheckWithFolder(sdkRows, p.index, folder)
	}
	if err := refusals(report); err != nil || opts.Host == "" {
		return nil, err
	}
	index, err := hostIndex(opts.Host, opts.HostSDK)
	if err != nil {
		return nil, err
	}
	own, err := roots.folder(filepath.Join(opts.Host, "snapshots"))
	if err != nil {
		return nil, err
	}
	pinned, err := roots.folder(filepath.Join(opts.HostSDK, "pkg", "contract", "snapshots"))
	if err != nil {
		return nil, err
	}
	report = contract.CheckWithFolder(facts, index, folders{own, pinned})
	if report.Verdict != contract.VerifyUnverified {
		return nil, refusals(report)
	}
	return report.Findings, refusals(report)
}

func refusals(report contract.VerifyReport) error {
	// An index that cannot be believed checked nothing.
	if slices.ContainsFunc(report.Findings, func(f contract.Finding) bool { return f.Rule == contract.RuleIndexInvalid }) {
		return errors.New("pack: a contract index cannot be believed, so the plugin was not checked against it")
	}
	if !report.Refused() {
		return nil
	}
	findings := slices.DeleteFunc(slices.Clone(report.Findings), func(f contract.Finding) bool {
		return f.Severity != contract.SeverityError
	})
	return &InvalidError{Findings: findings}
}

// hostIndex is what a host offers: its own surfaces and those of the SDK it pins.
func hostIndex(host, hostSDK string) (contract.Index, error) {
	index, err := readIndex(host, indexName, hostOwner)
	if err != nil {
		return contract.Index{}, err
	}
	sdkIndex, err := readIndex(hostSDK, "pkg/contract/index.json", contract.IndexOwnerSDK)
	if err != nil {
		return contract.Index{}, err
	}
	index.Surfaces = append(index.Surfaces, sdkIndex.Surfaces...)
	return index, nil
}

// readIndex reads the contract index in the file name of dir, which is to be of owner.
func readIndex(dir, name, owner string) (contract.Index, error) {
	data, err := readFile(dir, name, contract.MaxIndexBytes)
	if err != nil {
		return contract.Index{}, fmt.Errorf("pack: the contract index of %q cannot be read: %w", dir, err)
	}
	index, err := contract.ParseIndex(data)
	if err != nil {
		return index, err
	}
	if err = contract.ValidateIndexHeader(index); err == nil && index.Build.Owner != owner {
		err = fmt.Errorf("the owner is not %s", owner)
	}
	if err != nil {
		err = fmt.Errorf("pack: the header of the contract index of %q cannot be believed: %w", dir, err)
	}
	return index, err
}

// folders is the files of several folders: the first that has a name gives it.
type folders []fs.FS

// Open implements fs.FS.
func (f folders) Open(name string) (fs.File, error) {
	for _, folder := range f {
		file, err := folder.Open(name)
		if !errors.Is(err, fs.ErrNotExist) {
			return file, err
		}
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

func withinBudget(facts []byte) error {
	if len(facts) > maxPackedFactsBytes {
		return fmt.Errorf("pack: %s would be larger than %d bytes", contract.FactsFile, maxPackedFactsBytes)
	}
	return nil
}

func writeFacts(out string, facts contract.Facts) (Result, error) {
	data, err := contract.MarshalFacts(facts)
	if err != nil {
		return Result{}, err
	}
	// Alone they name every binary, so they are held to the budget here too.
	if err = withinBudget(data); err != nil {
		return Result{}, err
	}
	if err = os.MkdirAll(out, dirMode); err != nil {
		return Result{}, err
	}
	name := filepath.Join(out, contract.FactsFile)
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return Result{}, err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		return Result{}, errors.Join(err, os.Remove(name))
	}
	return Result{Written: []string{name}}, nil
}

const dirMode = 0o755

// writeArchives writes each archive, and takes away what it wrote when one fails.
func writeArchives(out string, archives []archive) (Result, error) {
	if err := os.MkdirAll(out, dirMode); err != nil {
		return Result{}, err
	}
	var written []string
	for _, a := range archives {
		name := filepath.Join(out, a.name)
		if err := Write(name, a.members); err != nil {
			for _, earlier := range written {
				err = errors.Join(err, os.Remove(earlier))
			}
			return Result{}, err
		}
		written = append(written, name)
	}
	return Result{Written: written}, nil
}
