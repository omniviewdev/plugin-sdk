package pack

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// VerifyOptions is what Verify is given: an archive and, to judge its surfaces, a host's two folders.
type VerifyOptions struct {
	Archive string
	// Host is a contractindex folder and HostSDK the SDK module folder that the host pins; both or neither.
	Host, HostSDK string

	buildInfo buildInfoReader
	limits    archiveLimits
}

// Verify checks a plugin archive: its manifest and data files, its contract.json against what the archive holds, and,
// with a host, what the facts say the plugin uses against what the host offers. It reads the archive in one pass,
// extracts nothing and executes nothing. An archive that it will not read is an *ArchiveError; what it finds in one
// is in the report.
func Verify(ctx context.Context, opts VerifyOptions) (contract.VerifyReport, error) {
	none := contract.VerifyReport{}
	if (opts.Host == "") != (opts.HostSDK == "") {
		return none, ErrHostPair
	}
	if opts.buildInfo == nil {
		opts.buildInfo = buildinfo.ReadFile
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
	findings = append(findings, mismatched(found, meta, loaded, opts.buildInfo)...)
	subject := contract.Plugin{ID: meta.ID, Version: meta.Version}
	report, err := judge(opts, subject, found.data[contract.FactsFile])
	if err != nil {
		return none, err
	}
	if loaded {
		report.Subject = subject
	}
	return report.Add(findings...), nil
}

// checkData holds the manifest and the data files to the validators that a pack holds them to: K009 and K010. loaded
// is false for an archive with no manifest that loads.
func checkData(found contents) (config.PluginMeta, bool, []contract.Finding, error) {
	// Sealed: the collector reads what the archive holds, and nothing of any folder.
	c := &collector{held: map[string]int{}, sealed: true}
	for _, name := range slices.Sorted(maps.Keys(found.data)) {
		c.add(name, found.data[name])
	}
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
	if errors.Is(err, fs.ErrNotExist) {
		findings = contract.ManifestFindings([]contract.ManifestProblem{{}})
		return config.PluginMeta{}, false, findings, nil
	}
	if err != nil {
		return config.PluginMeta{}, false, findings, refused(err)
	}
	for _, step := range []func(*config.PluginMeta) error{c.themes, c.checks, c.visuals, c.sealedAgent} {
		if err = refused(step(&meta)); err != nil {
			return config.PluginMeta{}, false, nil, err
		}
	}
	return meta, true, findings, nil
}

// sealedAgent loads the agent pack from the members.
func (c *collector) sealedAgent(meta *config.PluginMeta) error {
	if meta.Agent == nil {
		return nil
	}
	files := fstest.MapFS{}
	for _, member := range c.members {
		if strings.HasPrefix(member.Name, "agent/") {
			files[member.Name] = &fstest.MapFile{Data: member.data, Mode: fileMode}
		}
	}
	if _, findings := agent.Load(files, *meta.Agent, meta.ID); agent.HasErrors(findings) {
		return agentRefusal(findings)
	}
	return nil
}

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
	if manifest, held := found.data[manifestName]; held && facts.ManifestDigest != "" {
		sum := sha256.Sum256(manifest)
		differs("manifestDigest", facts.ManifestDigest != digestPrefix+hex.EncodeToString(sum[:]))
	}
	differs("binaries", len(facts.Binaries) != len(found.binaries))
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

// recordIn is the build record of the binary in the file, for whatever platform it was built.
func recordIn(read buildInfoReader, path string) (buildRecord, error) {
	info, err := read(path)
	if err != nil {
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
// build or any other: the report says so, and still says that there are no facts or that they are not facts.
func judge(opts *VerifyOptions, subject contract.Plugin, facts []byte) (contract.VerifyReport, error) {
	none := contract.VerifyReport{}
	if opts.Host == "" {
		index, err := contract.SDKIndex()
		if err != nil {
			return none, err
		}
		report := contract.CheckDocument(subject, facts, index)
		if _, err = contract.ParseFacts(facts); err == nil {
			report.Findings, report.Verdict = []contract.Finding{}, contract.VerifyPass
		}
		return report.Add(contract.NoHost()), nil
	}
	index, err := hostIndex(opts.Host, opts.HostSDK)
	if err != nil {
		return none, err
	}
	var roots snapshotRoots
	report, err := checkAgainst(&roots, opts, subject, facts, index)
	if err = errors.Join(err, roots.close()); err != nil {
		return none, err
	}
	return report, nil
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
