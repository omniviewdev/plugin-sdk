package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const fixedEpoch = 1767225600 // 2026-01-01T00:00:00Z

func writeFile(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

func packInto(t *testing.T, out string, inputs string) error {
	t.Helper()
	return pack(options{
		version: "1.2.3",
		epoch:   fixedEpoch,
		license: writeFile(t, inputs, "LICENSE", "license text\n"),
		out:     out,
		targets: []target{
			{goos: "windows", goarch: "arm64", binary: writeFile(t, inputs, "windows_arm64/ov.exe", "windows binary")},
			{goos: "linux", goarch: "amd64", binary: writeFile(t, inputs, "linux_amd64/ov", "linux binary")},
		},
	})
}

func TestPackWritesFixedArchives(t *testing.T) {
	inputs, out := t.TempDir(), t.TempDir()
	require.NoError(t, packInto(t, out, inputs))

	entries, err := os.ReadDir(out)
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	require.Equal(t, []string{"SHA256SUMS", "ov_1.2.3_linux_amd64.tar.gz", "ov_1.2.3_windows_arm64.zip"}, names)

	reader := tar.NewReader(mustGunzip(t, filepath.Join(out, "ov_1.2.3_linux_amd64.tar.gz")))
	var members []string
	for {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		require.NoError(t, nextErr)
		members = append(members, header.Name)
		require.Equal(t, time.Unix(fixedEpoch, 0).UTC(), header.ModTime.UTC())
		require.Zero(t, header.Uid)
		require.Zero(t, header.Gid)
		require.Empty(t, header.Uname)
		require.Empty(t, header.Gname)
		require.Equal(t, byte(tar.TypeReg), header.Typeflag)
		if header.Name == "ov" {
			require.EqualValues(t, 0o755, header.Mode)
		} else {
			require.EqualValues(t, 0o644, header.Mode)
		}
	}
	require.Equal(t, []string{"ov", "LICENSE"}, members, "the binary comes first")

	archive, err := zip.OpenReader(filepath.Join(out, "ov_1.2.3_windows_arm64.zip"))
	require.NoError(t, err)
	defer archive.Close()
	var zipped []string
	for _, file := range archive.File {
		zipped = append(zipped, file.Name)
		require.Equal(t, time.Unix(fixedEpoch, 0).UTC(), file.Modified.UTC())
	}
	require.Equal(t, []string{"ov.exe", "LICENSE"}, zipped)
}

func TestPackIsReproducible(t *testing.T) {
	inputs := t.TempDir()
	first, second := t.TempDir(), t.TempDir()
	require.NoError(t, packInto(t, first, inputs))
	require.NoError(t, packInto(t, second, inputs))
	for _, name := range []string{"SHA256SUMS", "ov_1.2.3_linux_amd64.tar.gz", "ov_1.2.3_windows_arm64.zip"} {
		a, err := os.ReadFile(filepath.Join(first, name))
		require.NoError(t, err)
		b, err := os.ReadFile(filepath.Join(second, name))
		require.NoError(t, err)
		require.Equal(t, a, b, name)
	}
}

func TestSumsMatchTheArchivesAndAreSorted(t *testing.T) {
	out := t.TempDir()
	require.NoError(t, packInto(t, out, t.TempDir()))
	sums, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n")
	require.Len(t, lines, 2)
	require.True(t, strings.HasSuffix(lines[0], "  ov_1.2.3_linux_amd64.tar.gz"), "sorted by archive name")
	require.True(t, strings.HasSuffix(lines[1], "  ov_1.2.3_windows_arm64.zip"))
	for _, line := range lines {
		sum, name, ok := strings.Cut(line, "  ")
		require.True(t, ok, line)
		data, readErr := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, readErr)
		digest := sha256.Sum256(data)
		require.Equal(t, hex.EncodeToString(digest[:]), sum, name)
	}
}

func TestPackNeverOverwritesAnArchive(t *testing.T) {
	out := t.TempDir()
	existing := writeFile(t, out, "ov_1.2.3_linux_amd64.tar.gz", "published")
	require.Error(t, packInto(t, out, t.TempDir()))
	got, err := os.ReadFile(existing)
	require.NoError(t, err)
	require.Equal(t, "published", string(got))
}

func TestPackRefusesBadInput(t *testing.T) {
	inputs := t.TempDir()
	license := writeFile(t, inputs, "LICENSE", "x")
	binary := writeFile(t, inputs, "ov", "x")
	valid := options{
		version: "1.2.3", epoch: fixedEpoch, license: license, out: t.TempDir(),
		targets: []target{{goos: "linux", goarch: "amd64", binary: binary}},
	}
	for name, mutate := range map[string]func(*options){
		"empty version":     func(o *options) { o.version = "" },
		"leading v":         func(o *options) { o.version = "v1.2.3" },
		"underscore":        func(o *options) { o.version = "1_2" },
		"epoch before 1980": func(o *options) { o.epoch = 0 },
		"no targets":        func(o *options) { o.targets = nil },
		"unsupported os": func(o *options) {
			o.targets = []target{{goos: "plan9", goarch: "amd64", binary: binary}}
		},
		"unsupported arch": func(o *options) {
			o.targets = []target{{goos: "linux", goarch: "386", binary: binary}}
		},
		"duplicate target": func(o *options) {
			o.targets = []target{
				{goos: "linux", goarch: "amd64", binary: binary}, {goos: "linux", goarch: "amd64", binary: binary},
			}
		},
		"symlinked binary": func(o *options) {
			link := filepath.Join(inputs, "ov-link")
			require.NoError(t, os.Symlink(binary, link))
			o.targets = []target{{goos: "linux", goarch: "amd64", binary: link}}
		},
		"symlinked license": func(o *options) {
			link := filepath.Join(inputs, "LICENSE-link")
			require.NoError(t, os.Symlink(license, link))
			o.license = link
		},
		"missing binary": func(o *options) {
			o.targets = []target{{goos: "linux", goarch: "amd64", binary: filepath.Join(inputs, "none")}}
		},
		"directory binary": func(o *options) { o.targets = []target{{goos: "linux", goarch: "amd64", binary: inputs}} },
	} {
		t.Run(name, func(t *testing.T) {
			opts := valid
			opts.out = t.TempDir()
			mutate(&opts)
			require.Error(t, pack(opts))
			entries, err := os.ReadDir(opts.out)
			require.NoError(t, err)
			require.Empty(t, entries, "a refused or failed pack leaves no archive behind")
		})
	}
	require.NoError(t, pack(valid))
}

func TestPackWritesNothingOutsideOut(t *testing.T) {
	parent := t.TempDir()
	out := filepath.Join(parent, "out")
	// A name that climbs out of out would be created if goarch were not checked: ov_1.2.3_linux_x/ exists.
	require.NoError(t, os.MkdirAll(filepath.Join(out, "ov_1.2.3_linux_x"), 0o750))
	inputs := t.TempDir()
	for _, arch := range []string{"x/../../escaped", "../escaped", "amd64/../../../escaped"} {
		err := pack(options{
			version: "1.2.3", epoch: fixedEpoch, license: writeFile(t, inputs, "LICENSE", "x"), out: out,
			targets: []target{{goos: "linux", goarch: arch, binary: writeFile(t, inputs, "ov", "x")}},
		})
		require.Error(t, err, arch)
	}
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Len(t, entries, 1, "only out exists")
	inside, err := os.ReadDir(out)
	require.NoError(t, err)
	require.Len(t, inside, 1, "only the directory the test made")
}

func TestRunParsesTargets(t *testing.T) {
	base := []string{"-version", "1.2.3", "-epoch", "1767225600", "-license", "L", "-out", "o"}
	require.Error(t, run(append(slices.Clone(base), "linux-amd64=ov")))
	require.Error(t, run(append(slices.Clone(base), "linux/amd64")))
}

// TestReleaseScript runs the hand-run script for the host platform, as a person would for a tag. It builds only the
// host: the modules of the host build are the ones the test run itself has already needed, so the test depends on
// neither the network nor on modules that only another platform uses (cobra needs one on windows). The zip archive
// is covered by TestPackWritesFixedArchives.
func TestReleaseScript(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: builds ov")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the release script is a POSIX shell script")
	}
	probe := exec.CommandContext(t.Context(), "go", "build",
		"../../pkg/agent/cli", "../../pkg/pack/cli", "../../pkg/theme/cli")
	probe.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=readonly", "GOTOOLCHAIN=local")
	if probeOutput, probeErr := probe.CombinedOutput(); probeErr != nil {
		t.Skipf("the modules of ov are not in the module cache and the test never uses the network: %s", probeOutput)
	}
	host := runtime.GOOS + "/" + runtime.GOARCH
	out := filepath.Join(t.TempDir(), "dist")
	cmd := exec.CommandContext(t.Context(), "sh", filepath.Join("..", "release-ov.sh"), "v9.9.9", out)
	// The checkout under test may hold uncommitted work, which the script refuses by default.
	cmd.Env = append(os.Environ(), "OV_RELEASE_ALLOW_DIRTY=1", "GOPROXY=off",
		"OV_RELEASE_TARGETS="+host, "SOURCE_DATE_EPOCH=1767225600")
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)

	hostArchive := "ov_9.9.9_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	entries, err := os.ReadDir(out)
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	want := []string{"SHA256SUMS", hostArchive}
	slices.Sort(want)
	require.Equal(t, want, names, "no stage directory or other file is left in the output")

	sums, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	require.NoError(t, err)
	for _, line := range strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n") {
		sum, name, _ := strings.Cut(line, "  ")
		data, readErr := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, readErr)
		digest := sha256.Sum256(data)
		require.Equal(t, hex.EncodeToString(digest[:]), sum, name)
	}

	reader := tar.NewReader(mustGunzip(t, filepath.Join(out, hostArchive)))
	var members []string
	binary := filepath.Join(t.TempDir(), "ov")
	for {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		require.NoError(t, nextErr)
		members = append(members, header.Name)
		require.Equal(t, int64(fixedEpoch), header.ModTime.Unix())
		if header.Name == "ov" {
			var data bytes.Buffer
			_, copyErr := io.Copy(&data, reader)
			require.NoError(t, copyErr)
			require.NoError(t, os.WriteFile(binary, data.Bytes(), 0o700))
		}
	}
	require.Equal(t, []string{"ov", "LICENSE"}, members)

	version, err := exec.CommandContext(t.Context(), binary, "--version").Output()
	require.NoError(t, err)
	require.Equal(t, "ov version 9.9.9\n", string(version), "the leading v is dropped and the version is stamped")
	info, err := exec.CommandContext(t.Context(), "go", "version", "-m", binary).Output()
	require.NoError(t, err)
	require.NotContains(t, string(info), "vcs.", "the binary does not depend on checkout metadata")
}

func mustGunzip(t *testing.T, path string) io.Reader {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	reader, err := gzip.NewReader(bytes.NewReader(data))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reader.Close()) })
	return reader
}
