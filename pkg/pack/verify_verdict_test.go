package pack_test

import (
	"archive/tar"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

func severities(report contract.VerifyReport, rule string) []contract.Severity {
	found := []contract.Severity{}
	for _, finding := range report.Findings {
		if finding.Rule == rule {
			found = append(found, finding.Severity)
		}
	}
	return found
}

// A host installs a plugin whose icon it will not serve: a warning, never a refusal.
func TestABadIconIsAWarning(t *testing.T) {
	b := fake(t)
	names, members := packedData(t, "data-only")
	names, members = with(names, members, map[string]entry{"icon.svg": text("c4n4ry")})
	report := verified(t, b, against(t, b, remade(t, names, members)))
	require.Equal(t, []contract.Severity{contract.SeverityWarning}, severities(report, "K010"), "%+v", report.Findings)
	require.NotEqual(t, contract.VerifyFail, report.Verdict)
}

// A name that not every disk holds installs where it was made: a warning. A Windows host cannot write a name that
// Windows refuses, so an archive with a Windows binary fails on one.
func TestANameThatNotEveryDiskHoldsIsAWarning(t *testing.T) {
	b, names, members := packed(t)
	for name, c := range map[string]struct {
		add  []string
		want contract.Severity
	}{
		"not ASCII":                  {[]string{"notes/é.txt", "İİİ/x", "İİİ/y"}, contract.SeverityWarning},
		"refused by Windows":         {[]string{"notes/con", "notes/a?.txt"}, contract.SeverityWarning},
		"not ASCII, with plugin.exe": {[]string{"notes/é.txt", "bin/plugin.exe"}, contract.SeverityWarning},
		"refused by a Windows host":  {[]string{"notes/con", "bin/plugin.exe"}, contract.SeverityError},
	} {
		t.Run(name, func(t *testing.T) {
			add := map[string]entry{}
			for _, member := range c.add {
				add[member] = entry{mode: 0o755, content: "x"}
			}
			kept, held := with(names, members, add)
			report := verified(t, b, against(t, b, remade(t, kept, held)))
			found := severities(report, "K010")
			require.NotEmpty(t, found, "%+v", report.Findings)
			for _, severity := range found {
				require.Equal(t, c.want, severity)
			}
		})
	}
}

// The mode of a member is the one a host tests: every bit of it.
func TestEveryModeBitIsKept(t *testing.T) {
	b := fake(t)
	names, members := packedData(t, "data-only")
	clean, held := with(names, members, nil)
	t.Run("in an archive", func(t *testing.T) {
		changed := map[string]entry{}
		for name, member := range held {
			changed[name] = member
		}
		changed["LICENSE"] = entry{mode: 0o100644, content: held["LICENSE"].content}
		var headers []tar.Header
		var contents []string
		for _, name := range clean {
			if member, found := changed[name]; found {
				headers = append(headers,
					tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: member.mode, Format: tar.FormatGNU})
				contents = append(contents, member.content)
			}
		}
		report := verified(t, b, against(t, b, archiveFile(t, gzipped(t, tarred(t, headers, contents)))))
		require.Contains(t, rules(report), "K010")
	})
	t.Run("in a folder", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no mode bits")
		}
		dir := t.TempDir()
		for name, member := range held {
			put(t, dir, name, member.content)
		}
		license := filepath.Join(dir, "LICENSE")
		require.NoError(t, os.Chmod(license, 0o644|os.ModeSetuid))
		info, err := os.Stat(license)
		require.NoError(t, err)
		require.NotZero(t, info.Mode()&os.ModeSetuid)
		report := verified(t, b, against(t, b, dir))
		require.Contains(t, rules(report), "K010", "%+v", report.Findings)
	})
}

// A name of a PAX header may be longer than the 256 bytes of a USTAR one.
func TestANameOfAKilobyteIsRead(t *testing.T) {
	name := strings.Repeat(strings.Repeat("a", 99)+"/", 9) + "a"
	b := fake(t)
	names, members := packedData(t, "data-only")
	names, members = with(names, members, map[string]entry{name: text("x")})
	report := verified(t, b, against(t, b, remade(t, names, members)))
	require.Equal(t, []string{"K007"}, rules(report))
	_, err := pack.Verify(t.Context(), against(t, b, remade(t, names, members)))
	require.NoError(t, err)
}
