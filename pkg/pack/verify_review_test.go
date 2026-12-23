package pack_test

import (
	"archive/tar"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// packedData is the archive of a data fixture: its member names and members.
func packedData(t *testing.T, fixtureName string) ([]string, map[string]entry) {
	t.Helper()
	dir := fixture(t, fixtureName)
	opts := pack.Options{Dir: dir, Out: filepath.Join(dir, "dist")}
	result, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	return read(t, result.Written[0])
}

// with is the members with one more or one replaced, and no facts: what a plugin packed by other means holds.
func with(names []string, members map[string]entry, add map[string]entry) ([]string, map[string]entry) {
	out := maps.Clone(members)
	delete(out, contract.FactsFile)
	names = slices.Clone(names)
	for name, member := range add {
		if _, held := out[name]; !held {
			names = append(names, name)
		}
		out[name] = member
	}
	return names, out
}

func text(content string) entry { return entry{mode: 0o644, content: content} }

// The rules that a host has for an install are the verifier's: what a host refuses never passes.
func TestVerifyHoldsAnArchiveToTheRulesOfAnInstall(t *testing.T) {
	for name, c := range map[string]struct {
		fixture string
		add     func(members map[string]entry) map[string]entry
		rule    string
	}{
		"a data plugin with a binary folder": {"data-only", func(map[string]entry) map[string]entry {
			return map[string]entry{"bin/tool": text("x")}
		}, "K010"},
		"a data plugin with an executable file": {"data-only", func(m map[string]entry) map[string]entry {
			return map[string]entry{"LICENSE": {mode: 0o755, content: m["LICENSE"].content}}
		}, "K010"},
		"a theme bundle with an undeclared file": {"theme", func(map[string]entry) map[string]entry {
			return map[string]entry{"themes/other.theme.json": text("{}")}
		}, "K010"},
		"a theme bundle with an executable file": {"theme", func(m map[string]entry) map[string]entry {
			return map[string]entry{"LICENSE": {mode: 0o755, content: m["LICENSE"].content}}
		}, "K010"},
		"a theme document that is not text": {"theme", func(map[string]entry) map[string]entry {
			return map[string]entry{"README.md": text("a\x00b")}
		}, "K010"},
		"connections that do not validate": {"data-only", func(m map[string]entry) map[string]entry {
			return map[string]entry{"plugin.yaml": text(m["plugin.yaml"].content +
				"exports:\n  connections:\n    operations: [c4n4ry, c4n4ry]\n")}
		}, "K009"},
		"an id that a host refuses": {"data-only", func(m map[string]entry) map[string]entry {
			return map[string]entry{"plugin.yaml": text(
				strings.Replace(m["plugin.yaml"].content, "id: data-only", "id: data_only", 1))}
		}, "K009"},
	} {
		t.Run(name, func(t *testing.T) {
			names, members := packedData(t, c.fixture)
			b := fake(t)
			clean, held := with(names, members, nil)
			require.Equal(t, []string{"K007"}, rules(verified(t, b, against(t, b, remade(t, clean, held)))))
			names, members = with(names, members, c.add(members))
			report := verified(t, b, against(t, b, remade(t, names, members)))
			require.Contains(t, rules(report), c.rule, "%+v", report.Findings)
			require.Equal(t, contract.VerifyFail, report.Verdict)
			for _, finding := range report.Findings {
				require.NotContains(t, finding.Message, "c4n4ry")
			}
		})
	}
}

// A binary is present and executable for a backend capability, and assets for the ui capability.
func TestVerifyHoldsAnArchiveToItsCapabilities(t *testing.T) {
	for name, change := range map[string]func(members map[string]entry){
		"no binary": func(m map[string]entry) { delete(m, "bin/plugin") },
		"a binary that cannot be executed": func(m map[string]entry) {
			m["bin/plugin"] = text(m["bin/plugin"].content)
		},
		"no assets": func(m map[string]entry) { delete(m, "assets/views.js") },
	} {
		t.Run(name, func(t *testing.T) {
			if strings.HasPrefix(hostPlatform, "windows_") {
				t.Skip("the members are named as a Unix archive names them")
			}
			b, names, members := packed(t)
			names, members = with(names, members, nil)
			change(members)
			report := verified(t, b, against(t, b, remade(t, names, members)))
			require.Equal(t, []string{"K007", "K009"}, rules(report), "%+v", report.Findings)
		})
	}
}

func TestVerifyBelievesNoClaimWithoutWhatItIsAbout(t *testing.T) {
	b := fake(t)
	names, members := packedData(t, "data-only")
	for name, change := range map[string]func(*contract.Facts){
		"an SDK with no binary": func(f *contract.Facts) { f.Built = &contract.Built{SDK: "v0.65.0"} },
		"no manifest digest":    func(f *contract.Facts) { f.ManifestDigest = "" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := maps.Clone(members)
			changeFacts(t, changed, change)
			report := verified(t, b, against(t, b, remade(t, names, changed)))
			require.Equal(t, []string{"K005"}, rules(report))
		})
	}
}

// The subject of a report is what the checker takes for a plugin's name and version, never a text of the manifest.
func TestTheSubjectIsNeverTheTextOfAManifest(t *testing.T) {
	b := fake(t)
	names, members := packedData(t, "data-only")
	for name, version := range map[string]string{
		"two lines": `version: "1\nverdict: pass"`,
		"none":      "",
	} {
		t.Run(name, func(t *testing.T) {
			manifest := strings.Replace(members["plugin.yaml"].content, "version: 0.1.0", version, 1)
			changed, held := with(names, members, map[string]entry{"plugin.yaml": text(manifest)})
			report := verified(t, b, against(t, b, remade(t, changed, held)))
			require.NotContains(t, report.Subject.Version, "\n")
			require.NotEmpty(t, report.Subject.Version)
		})
	}
}

// What a host takes passes: the names that a plain tar writes, a check pack under assets/, and a telemetry block that
// a host drops.
func TestVerifyTakesWhatAHostTakes(t *testing.T) {
	b := fake(t)
	names, members := packedData(t, "data-only")
	clean := func(t *testing.T, archive string) {
		t.Helper()
		report := verified(t, b, against(t, b, archive))
		require.Equal(t, []string{"K007"}, rules(report), "%+v", report.Findings)
	}
	t.Run("names under ./ and the root", func(t *testing.T) {
		kept, held := with(names, members, nil)
		headers := []tar.Header{{Typeflag: tar.TypeDir, Name: "./", Mode: 0o755}}
		contents := []string{""}
		for _, name := range kept {
			if member, found := held[name]; found {
				headers = append(headers, tar.Header{Typeflag: tar.TypeReg, Name: "./" + name, Mode: member.mode})
				contents = append(contents, member.content)
			}
		}
		clean(t, archiveFile(t, gzipped(t, tarred(t, headers, contents))))
	})
	t.Run("a check pack under assets", func(t *testing.T) {
		manifest := strings.Replace(members["plugin.yaml"].content, "checks/nodes.yaml", "assets/nodes.yaml", 1)
		kept, held := with(names, members, map[string]entry{
			"plugin.yaml": text(manifest), "assets/nodes.yaml": members["checks/nodes.yaml"],
		})
		delete(held, "checks/nodes.yaml")
		clean(t, remade(t, kept, held))
	})
	t.Run("a telemetry block that a host drops", func(t *testing.T) {
		kept, held := with(names, members, map[string]entry{
			"plugin.yaml": text(members["plugin.yaml"].content + "telemetry:\n  c4n4ry: 1\n"),
		})
		clean(t, remade(t, kept, held))
	})
}

// A plugin folder is verified as its archive is.
func TestVerifyReadsAFolderUnderTheSameBounds(t *testing.T) {
	b := fake(t)
	_, members := packedData(t, "data-only")
	dir := t.TempDir()
	for name, member := range members {
		put(t, dir, name, member.content)
	}
	report := verified(t, b, against(t, b, dir))
	require.Equal(t, contract.VerifyPass, report.Verdict, "%+v", report.Findings)

	var refused *pack.ArchiveError
	_, err := pack.Verify(t.Context(), pack.WithLimits(against(t, b, dir), 16, 16384))
	require.ErrorAs(t, err, &refused)
	require.NoError(t, os.Symlink("plugin.yaml", filepath.Join(dir, "link")))
	_, err = pack.Verify(t.Context(), against(t, b, dir))
	require.ErrorAs(t, err, &refused)
}

// An index that cannot be believed is a finding; one that cannot be read is an error.
func TestAHostIndexThatCannotBeBelievedIsAFinding(t *testing.T) {
	b := fake(t)
	names, members := packedData(t, "data-only")
	opts := against(t, b, remade(t, names, members))
	put(t, opts.Host, "index.json", "{c4n4ry")
	report := verified(t, b, opts)
	require.Equal(t, []string{contract.RuleIndexInvalid}, rules(report))
	require.Equal(t, contract.VerifyUnverified, report.Verdict)

	require.NoError(t, os.Remove(filepath.Join(opts.Host, "index.json")))
	_, err := pack.Verify(t.Context(), opts)
	require.ErrorIs(t, err, os.ErrNotExist)
}

// A host older than what the plugin uses has no such surface.
func TestAHostWithoutTheSurfaceFails(t *testing.T) {
	b, names, members := packed(t)
	opts := against(t, b, remade(t, names, members))
	put(t, opts.Host, "index.json", `{"format":"omniview.contract-index/v1",`+
		`"build":{"owner":"host","version":"0.1.0"},"surfaces":[]}`)
	report := verified(t, b, opts)
	require.Equal(t, []string{"K001"}, rules(report))
}

// A header can name anything: a name is bounded before it is kept.
func TestANameIsBounded(t *testing.T) {
	name := strings.Repeat("a/", 10_000) + "a"
	data := gzipped(t, tarred(t, []tar.Header{{Typeflag: tar.TypeReg, Name: name, Format: tar.FormatPAX}}, []string{""}))
	_, err := pack.Verify(t.Context(), pack.VerifyOptions{Archive: archiveFile(t, data)})
	var refused *pack.ArchiveError
	require.ErrorAs(t, err, &refused)
}

// No disk holds a part of a path over 255 bytes, so a name with one is refused however short the whole name is.
func TestAPartOfANameIsBounded(t *testing.T) {
	for part, refuses := range map[int]bool{255: false, 256: true} {
		name := "a/" + strings.Repeat("p", part) + "/b"
		data := gzipped(t, tarred(t, []tar.Header{{Typeflag: tar.TypeReg, Name: name, Format: tar.FormatPAX}}, []string{""}))
		_, err := pack.Verify(t.Context(), pack.VerifyOptions{Archive: archiveFile(t, data)})
		var refused *pack.ArchiveError
		require.Equal(t, refuses, errors.As(err, &refused), "%d: %v", part, err)
	}
}

func TestFolderEntriesAreHeldToTheNames(t *testing.T) {
	folder := func(name string) tar.Header { return tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755} }
	file := func(name string) tar.Header { return tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644} }
	for name, headers := range map[string][]tar.Header{
		"a folder the host keeps":  {folder("data/")},
		"a folder named as a file": {file("plugin.yaml"), folder("plugin.yaml/")},
		"a folder twice":           {folder("themes/"), folder("themes/")},
		"two spellings":            {folder("themes/"), folder("Themes/")},
		"a path that leaves":       {file("././x")},
	} {
		t.Run(name, func(t *testing.T) {
			data := gzipped(t, tarred(t, headers, make([]string, len(headers))))
			_, err := pack.Verify(t.Context(), pack.VerifyOptions{Archive: archiveFile(t, data)})
			var refused *pack.ArchiveError
			require.ErrorAs(t, err, &refused)
		})
	}
}

// A reader of build info that panics on a hostile binary has read nothing.
func TestAPanicWhileABinaryIsReadIsAnUnreadBinary(t *testing.T) {
	_, names, members := packed(t)
	opts := pack.VerifyOptions{Archive: remade(t, names, members)}
	tools := pack.Tools{BuildInfo: func(string) (*debug.BuildInfo, error) { panic("c4n4ry") }}
	report, err := pack.Verify(t.Context(), pack.WithBuildInfo(opts, tools))
	require.NoError(t, err)
	require.Contains(t, rules(report), "K005")
}
