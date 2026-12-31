package pack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing/fstest"

	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// VerifyOptions is what Verify is given: an archive and, to judge its surfaces, what says what a host offers.
type VerifyOptions struct {
	// Archive is a plugin archive, or the folder of an unpacked one.
	Archive string
	// Host is a contractindex folder and HostSDK the SDK module folder that the host pins. Host alone is a
	// @omniviewdev/runtime package or its dist/contract, which hold both.
	Host, HostSDK string
	// App is a build of Omniview, in place of the two folders; see ReadApp.
	App *App

	buildInfo buildInfoReader
	limits    archiveLimits
}

// Verify checks a plugin archive: its manifest and data files by the rules that a host has for an install, its
// contract.json against what the archive holds, and, with a host, what the facts say the plugin uses against what the
// host offers. It reads the archive in one pass, extracts nothing and executes nothing. An archive that it will not
// read is an *ArchiveError; what it finds in one is in the report.
func Verify(ctx context.Context, opts VerifyOptions) (contract.VerifyReport, error) {
	none := contract.VerifyReport{}
	if opts.Host == "" && opts.HostSDK != "" || opts.App != nil && opts.Host != "" {
		return none, ErrHostPair
	}
	switch {
	case opts.Host != "" && opts.HostSDK == "":
		app, _, err := hostAlone(opts.Host)
		if err != nil {
			return none, err
		}
		opts.App, opts.Host = app, ""
	case opts.Host != "":
		dir, err := contractFolder(opts.Host)
		if err != nil {
			return none, err
		}
		opts.Host = dir
	}
	if opts.buildInfo == nil {
		opts.buildInfo = guardedBuildInfo
	}
	if opts.limits == (archiveLimits{}) {
		opts.limits = archiveLimits{bytes: maxArchiveBytes, entries: maxArchiveEntries}
	}
	spool, err := os.MkdirTemp("", "ov-verify-*")
	if err != nil {
		return none, err
	}
	report, err := verifyIn(ctx, spool, &opts)
	if err = errors.Join(err, os.RemoveAll(spool)); err != nil {
		return none, err
	}
	return report, nil
}

func verifyIn(ctx context.Context, spool string, opts *VerifyOptions) (contract.VerifyReport, error) {
	none := contract.VerifyReport{}
	found, err := readArchive(ctx, opts.Archive, spool, opts.limits)
	if err != nil {
		return none, err
	}
	meta, loaded, findings, err := checkData(found)
	if err != nil {
		return none, err
	}
	if loaded {
		findings = append(findings, unmet(found, meta)...)
		findings = append(findings, unreadableMinimum(found, meta, opts.buildInfo)...)
	}
	findings = append(findings, mismatched(found, meta, loaded, opts.buildInfo)...)
	subject := contract.Plugin{ID: meta.ID, Version: meta.Version}
	report, err := judge(opts, subject, meta.MinIDEVersion, found.data[contract.FactsFile])
	if err != nil {
		return none, err
	}
	if loaded {
		// The manifest's text is a subject only as the checker takes one.
		report.Subject = contract.Check(contract.NoFacts(subject), contract.Index{}).Subject
	}
	return report.Add(findings...), nil
}

func manifestFinding(key, sentence string) []contract.Finding {
	return contract.ManifestFindings([]contract.ManifestProblem{{Key: key, Sentence: sentence}})
}

// checkData holds the manifest and the data files to what a pack and a host hold them to: K009 and K010. loaded is
// false for an archive with no manifest that loads.
func checkData(found contents) (config.PluginMeta, bool, []contract.Finding, error) {
	manifest, held := found.data[manifestName]
	if !held {
		return config.PluginMeta{}, false, manifestFinding("", ""), nil
	}
	manifest = hostManifest(manifest)
	// The collector reads what the archive holds, and nothing of any folder.
	c := &collector{held: map[string]int{}, source: func(name string, limit int) ([]byte, error) {
		if name == manifestName {
			return manifest, nil
		}
		return found.read(name, limit)
	}}
	var findings []contract.Finding
	refused := func(err error) error {
		var invalid *InvalidError
		if errors.As(err, &invalid) {
			findings = append(findings, invalid.Findings...)
			return nil
		}
		return err
	}
	meta, err := c.manifest()
	if err != nil {
		err = refused(err)
		return config.PluginMeta{}, false, findings, err
	}
	for _, step := range []func(*config.PluginMeta) error{c.themes, c.checks, c.views, c.visuals, c.sealedAgent(found)} {
		if err = refused(step(&meta)); err != nil {
			return config.PluginMeta{}, false, nil, err
		}
	}
	// A host installs a plugin whose icon it will not serve.
	before := len(findings)
	if err = refused(c.icon(&meta)); err != nil {
		return config.PluginMeta{}, false, nil, err
	}
	for i := before; i < len(findings); i++ {
		findings[i].Severity = contract.SeverityWarning
	}
	if err = refused(c.documents(&meta)); err != nil {
		return config.PluginMeta{}, false, nil, err
	}
	if invalid := meta.Validate(); invalid != nil {
		findings = append(findings,
			contract.ManifestFindings([]contract.ManifestProblem{contract.ManifestProblemOf(invalid)})...)
	}
	findings = append(findings, c.warnings...)
	findings = append(findings, unportable(found)...)
	return meta, true, append(findings, forbidden(found, c, meta)...), nil
}

// unportable is what K010 says of a name that not every disk holds. A host installs it where it was made, so it is a
// warning; Windows cannot write a name that it refuses, so with a binary for Windows that one is an error.
func unportable(found contents) []contract.Finding {
	windows := slices.ContainsFunc(found.binaries, func(b spooled) bool { return filepath.Ext(b.name) == windowsExt })
	var findings []contract.Finding
	for _, member := range found.members {
		if portable(member.Name) {
			continue
		}
		severity := contract.SeverityWarning
		if windows && !windowsHolds(member.Name) {
			severity = contract.SeverityError
		}
		findings = append(findings, contract.NameNotPortable(member.Name, severity))
	}
	return findings
}

// hostManifest is the manifest as a host loads it: a telemetry block that is invalid is dropped, and the plugin loads.
func hostManifest(data []byte) []byte {
	var meta config.PluginMeta
	if !errors.Is(meta.Load(bytes.NewReader(data)), config.ErrInvalidTelemetry) {
		return data
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document, extra yaml.Node
	if decoder.Decode(&document) != nil || len(document.Content) != 1 ||
		document.Content[0].Kind != yaml.MappingNode || !errors.Is(decoder.Decode(&extra), io.EOF) {
		return data
	}
	mapping := document.Content[0]
	const pair = 2
	for i := 0; i+1 < len(mapping.Content); i += pair {
		if mapping.Content[i].Value != "telemetry" {
			continue
		}
		mapping.Content = slices.Delete(mapping.Content, i, i+pair)
		if stripped, err := yaml.Marshal(&document); err == nil {
			return stripped
		}
		break
	}
	return data
}

// sealedAgent loads the agent pack from the members.
func (c *collector) sealedAgent(found contents) func(*config.PluginMeta) error {
	return func(meta *config.PluginMeta) error {
		if meta.Agent == nil {
			return nil
		}
		files := fstest.MapFS{}
		for name, data := range found.data {
			if strings.HasPrefix(name, "agent/") {
				files[name] = &fstest.MapFile{Data: data, Mode: fileMode}
				c.add(name, data)
			}
		}
		if _, findings := agent.Load(files, *meta.Agent, meta.ID); agent.HasErrors(findings) {
			return agentRefusal(findings)
		}
		return nil
	}
}

// forbidden is what a host refuses a plugin for holding: in a theme bundle anything that the collector did not take,
// and in a plugin of data only anything that it takes for an executable.
func forbidden(found contents, c *collector, meta config.PluginMeta) []contract.Finding {
	bundle := meta.IsThemeBundle()
	if !bundle && !meta.IsDataOnly() {
		return nil
	}
	folders := map[string]bool{"themes": true}
	for name := range c.held {
		for dir := path.Dir(name); dir != "." && !folders[dir]; dir = path.Dir(dir) {
			folders[dir] = true
		}
	}
	var names []string
	for _, member := range found.members {
		_, taken := c.held[member.Name]
		undeclared := !taken && member.Name != contract.FactsFile
		if member.folder {
			undeclared = !folders[member.Name]
		}
		executable := !member.folder && member.mode&^dataModes != 0
		if bundle && (undeclared || executable) || checkDataOnly([]Member{member}) != nil {
			names = append(names, member.Name)
		}
	}
	slices.Sort(names)
	findings := make([]contract.Finding, len(names))
	for i, name := range names {
		findings[i] = contract.DataFileInvalid(name, brokenUndeclared)
	}
	return findings
}

// unmet is K009 for a capability that the archive does not hold what a host asks for.
func unmet(found contents, meta config.PluginMeta) []contract.Finding {
	var findings []contract.Finding
	runs := slices.ContainsFunc(found.binaries, func(b spooled) bool {
		return filepath.Ext(b.name) == windowsExt || b.mode&executeBits != 0
	})
	if meta.HasBackendCapabilities() && !runs {
		findings = manifestFinding("capabilities", "the archive holds no executable binary for them")
	}
	assets := slices.ContainsFunc(found.members, func(m Member) bool {
		return m.Name == "assets" || strings.HasPrefix(m.Name, "assets/")
	})
	if meta.HasUICapabilities() && !assets {
		findings = append(findings, manifestFinding("capabilities", "the archive holds no assets folder for ui")...)
	}
	return findings
}

const executeBits = 0o111

// mismatched is K005: each member of the facts that says other than the archive does. Facts that are not there or do
// not parse are the check's to report.
func mismatched(found contents, meta config.PluginMeta, loaded bool, read buildInfoReader) []contract.Finding {
	facts, err := contract.ParseFacts(found.data[contract.FactsFile])
	if err != nil {
		return nil
	}
	var fields []string
	differs := func(field string, unequal bool) {
		if unequal && !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	if loaded {
		differs("plugin.id", facts.Plugin.ID != meta.ID)
		differs("plugin.version", facts.Plugin.Version != meta.Version)
	}
	if manifest, held := found.data[manifestName]; held {
		sum := sha256.Sum256(manifest)
		differs("manifestDigest", facts.ManifestDigest != digestPrefix+hex.EncodeToString(sum[:]))
	}
	differs("binaries", len(facts.Binaries) != len(found.binaries))
	if built := facts.Built; built != nil && len(found.binaries) == 0 {
		differs("built.sdk", built.SDK != "" || built.SDKIndex != "" || built.Go != "")
	}
	for _, binary := range found.binaries {
		i := slices.IndexFunc(facts.Binaries, func(b contract.Binary) bool { return b.SHA256 == binary.digest })
		differs("binaries.sha256", i < 0)
		record, unread := recordIn(read, binary.path)
		differs("built.sdk", unread != nil || facts.Built == nil || facts.Built.SDK != record.sdk)
		if unread == nil && i >= 0 {
			differs("binaries.os", facts.Binaries[i].OS != record.goos ||
				(record.goos == goosWindows) != (filepath.Ext(binary.name) == windowsExt))
			differs("binaries.arch", facts.Binaries[i].Arch != record.goarch)
		}
	}
	findings := make([]contract.Finding, len(fields))
	for i, field := range fields {
		findings[i] = contract.FactsMismatch(field)
	}
	return findings
}

// lastStrictSDK is the newest SDK release whose plugin process ends at a manifest key that it does not know, and that
// does not know min_ide_version.
const lastStrictSDK = "v0.69.0"

// unreadableMinimum is K009 for a min_ide_version in front of a binary whose SDK would end the process at it. A build
// against a local copy of the SDK has no version to go by.
func unreadableMinimum(found contents, meta config.PluginMeta, read buildInfoReader) []contract.Finding {
	if meta.MinIDEVersion == "" {
		return nil
	}
	for _, binary := range found.binaries {
		record, unread := recordIn(read, binary.path)
		if unread == nil && semver.IsValid(record.sdk) && semver.Compare(record.sdk, lastStrictSDK) <= 0 {
			return manifestFinding("min_ide_version", "the SDK of the binary cannot read it, so the plugin would not start")
		}
	}
	return nil
}

// recordIn is the build record of the binary in the file, for whatever platform it was built. The readers of the
// program formats may panic on a hostile file: that file was not read.
func recordIn(read buildInfoReader, file string) (record buildRecord, err error) { //nolint:nonamedreturns // Recovery.
	var info *debug.BuildInfo
	defer func() {
		if recover() != nil {
			record, err = buildRecord{}, errNotProgram
		}
	}()
	if info, err = read(file); err != nil {
		return buildRecord{}, err
	}
	var goos, goarch string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS":
			goos = setting.Value
		case "GOARCH":
			goarch = setting.Value
		}
	}
	return recordOf(info, goos+"_"+goarch)
}

// judge is the report of the surfaces that the facts name. With no host they are not judged, against the SDK of this
// build or any other: the report says so, and still says that there are no facts or that they are not facts. A host
// whose index cannot be believed judged nothing either.
func judge(opts *VerifyOptions, subject contract.Plugin, minimum string, facts []byte) (contract.VerifyReport, error) {
	none := contract.VerifyReport{}
	if opts.App != nil {
		return judgeApp(opts.App, subject, minimum, facts)
	}
	if opts.Host == "" {
		index, err := contract.SDKIndex()
		if err != nil {
			return none, err
		}
		report := contract.CheckDocument(subject, facts, index)
		if _, err = contract.ParseFacts(facts); err == nil {
			report.Findings, report.Verdict = []contract.Finding{}, contract.VerifyPass
			report.Fit, report.Reason = contract.FitUnknown, ""
		}
		return report.Add(contract.NoHost()), nil
	}
	index, err := hostIndex(opts.Host, opts.HostSDK)
	var unread *fs.PathError
	switch {
	case errors.As(err, &unread):
		return none, err
	case err != nil:
		report := contract.CheckDocument(subject, facts, contract.Index{})
		if !slices.ContainsFunc(report.Findings, func(f contract.Finding) bool {
			return f.Rule == contract.RuleIndexInvalid
		}) {
			report = report.Add(contract.IndexInvalid())
		}
		return report, nil
	}
	var roots snapshotRoots
	report, err := checkAgainst(&roots, opts, subject, facts, index)
	if err = errors.Join(err, roots.close()); err != nil {
		return none, err
	}
	return report, nil
}

// judgeApp is the report of a comparison with an app. What the app's package says nothing about is named, and leaves
// the plugin unverified.
func judgeApp(app *App, subject contract.Plugin, minimum string, facts []byte) (contract.VerifyReport, error) {
	report, notCompared, err := app.Compare(subject, facts, minimum)
	if err != nil || len(notCompared) == 0 || app.WithSDK {
		return report, err
	}
	finding := contract.NoHost()
	finding.Message = "The app's package does not say all of the app; not compared: " +
		strings.Join(notCompared, ", ") + "."
	return report.Add(finding), nil
}

func checkAgainst(roots *snapshotRoots, opts *VerifyOptions, subject contract.Plugin, facts []byte,
	index contract.Index,
) (contract.VerifyReport, error) {
	own, err := roots.folder(filepath.Join(opts.Host, "snapshots"))
	if err != nil {
		return contract.VerifyReport{}, err
	}
	pinned, err := roots.folder(filepath.Join(opts.HostSDK, "pkg", "contract", "snapshots"))
	if err != nil {
		return contract.VerifyReport{}, err
	}
	return contract.CheckDocumentWithFolder(subject, facts, index, folders{own, pinned}), nil
}
