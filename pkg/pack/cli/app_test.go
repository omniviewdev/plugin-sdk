//go:build unix

package cli_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// runtimeFiles are the files of the runtime package of that version that a check reads. withSDK is a package that names
// its SDK.
func runtimeFiles(t *testing.T, version, comparesAs string, withSDK bool) map[string]string {
	t.Helper()
	sdk, err := os.ReadFile(filepath.Join("..", "..", "contract", "index.json"))
	require.NoError(t, err)
	// A package from before it named its SDK calls its build dev.
	built := version
	if !withSDK {
		built = "dev"
	}
	members := map[string]string{
		"package/package.json": `{"name":"@omniviewdev/runtime","version":"` + version + `"}`,
		"package/dist/contract/index.json": `{"format":"omniview.contract-index/v1",` +
			`"build":{"owner":"host","version":"` + built + `"},"surfaces":[]}`,
	}
	if withSDK {
		members["package/dist/contract/app.json"] = `{"comparesAs":"` + comparesAs + `"}`
		members["package/dist/contract/sdk/pkg/contract/index.json"] = string(sdk)
	}
	return members
}

// runtimeFolder is that package unpacked, as npm leaves it in node_modules.
func runtimeFolder(t *testing.T, version, comparesAs string, withSDK bool) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range runtimeFiles(t, version, comparesAs, withSDK) {
		path := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(name, "package/")))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	return dir
}

// runtimeBuild puts a stand-in for npm in front, which gives the runtime package of that version for whatever is asked
// of it, and nothing for a name that starts with "no-". withSDK is a package that names its SDK.
func runtimeBuild(t *testing.T, version, comparesAs string, withSDK bool) {
	t.Helper()
	members := runtimeFiles(t, version, comparesAs, withSDK)
	var out bytes.Buffer
	var err error
	zipped := gzip.NewWriter(&out)
	entries := tar.NewWriter(zipped)
	for name, body := range members {
		require.NoError(t, entries.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(body)),
		}))
		_, err = entries.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, entries.Close())
	require.NoError(t, zipped.Close())

	bin := t.TempDir()
	held := filepath.Join(bin, "package.tgz")
	require.NoError(t, os.WriteFile(held, out.Bytes(), 0o600))
	script := "#!/bin/sh\ncase \"$2\" in *@no-*) echo 'npm error code E404' >&2; exit 1;; esac\n" +
		"cp '" + held + "' ./runtime.tgz\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The user's cache folder is one of the test's.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
}

// packedAsking is an archive of the data-only plugin that asks for the release minimum.
func packedAsking(t *testing.T, minimum string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "testdata", "data-only"))))
	manifest, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	require.NoError(t, err)
	manifest = append(manifest, "\nmin_ide_version: "+minimum+"\n"...)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.yaml"), manifest, 0o600))
	status, out, diagnostics := run(t, "pack", "--dir", dir, "--out", filepath.Join(dir, "dist"))
	require.Zero(t, status, diagnostics)
	require.NotEmpty(t, out)
	return filepath.Join(dir, "dist", "data-only.tar.gz")
}

// An archive that passes without an app is refused for the app that compares itself as older than it asks for.
func TestVerifyWithAnAppRefusesAPluginThatAsksForANewerOne(t *testing.T) {
	archive := packedAsking(t, "0.37.0")
	status, out, diagnostics := run(t, "verify", archive)
	require.Zero(t, status, diagnostics)
	require.NotContains(t, out, "app.too-old")

	runtimeBuild(t, "0.0.0-nightly.1", "0.35.2", true)
	status, out, diagnostics = run(t, "verify", archive, "--app", "nightly")
	require.Equal(t, 1, status, diagnostics)
	require.Contains(t, out, "needs a newer Omniview")
	require.Contains(t, out, "app.too-old error plugin.yaml")
	require.Contains(t, out, "against host 0.0.0-nightly.1\nverdict: fail\n")

	runtimeBuild(t, "0.37.0", "0.37.0", true)
	status, out, diagnostics = run(t, "verify", archive, "--app", "0.37.0")
	require.Zero(t, status, diagnostics)
	require.Contains(t, out, "verdict: pass\n")
}

func TestVerifyWithAnAppThatNamesNoSDKIsNotAPass(t *testing.T) {
	archive := packedAsking(t, "0.37.0")
	runtimeBuild(t, "0.0.0-nightly.1", "", false)
	status, out, diagnostics := run(t, "verify", archive, "--app", "nightly")
	require.Zero(t, status, diagnostics)
	require.Contains(t, out, "not compared: sdk/")
	require.Contains(t, out, "min_ide_version 0.37.0")
	require.Contains(t, out, "against host 0.0.0-nightly.1\nverdict: unverified\n")
	_, out, _ = run(t, "verify", archive, "--app", "nightly", "--format", "json")
	require.Contains(t, out, `"fit": "unknown"`)
}

func TestAnAppThatIsNotKnownIsNeverAPass(t *testing.T) {
	archive := packedAsking(t, "0.37.0")
	runtimeBuild(t, "1.0.0", "1.0.0", true)
	status, out, diagnostics := run(t, "verify", archive, "--app", "no-such-tag")
	require.Equal(t, 5, status)
	require.Empty(t, out)
	require.Contains(t, diagnostics, "@omniviewdev/runtime@no-such-tag: npm could not get it (E404)")
}

func TestAnAppIsRefusedWhereItCannotBeUsed(t *testing.T) {
	for _, args := range [][]string{
		{"verify", "x.tar.gz", "--app", "file:../x"},
		{"verify", "x.tar.gz", "--app", ""},
		{"verify", "x.tar.gz", "--app", "nightly", "--host", "a", "--host-sdk", "b"},
		{"check", "--app", "a b"},
		{"check", "--quick", "--app", "nightly"},
	} {
		status, out, diagnostics := run(t, args...)
		require.Equal(t, 2, status, "%v: %s", args, diagnostics)
		require.Empty(t, out, "%v", args)
		require.Contains(t, diagnostics, "--app", "%v", args)
	}
}

// The runtime package holds the app's index and its SDK's, so --host alone names both: the package folder, or its
// dist/contract.
func TestHostAloneIsARuntimePackage(t *testing.T) {
	archive := packedAsking(t, "0.37.0")
	older := runtimeFolder(t, "0.0.0-nightly.1", "0.35.2", true)
	for _, host := range []string{older, filepath.Join(older, "dist", "contract")} {
		status, out, diagnostics := run(t, "verify", archive, "--host", host)
		require.Equal(t, 1, status, diagnostics)
		require.True(t, strings.HasPrefix(out, "needs a newer Omniview\n"), out)
		require.Contains(t, out, "app.too-old error plugin.yaml")
		require.Contains(t, out, "against host 0.0.0-nightly.1\nverdict: fail\n")
	}

	app := runtimeFolder(t, "0.37.0", "0.37.0", true)
	status, out, diagnostics := run(t, "verify", archive, "--host", app)
	require.Zero(t, status, diagnostics)
	require.Contains(t, out, "against host 0.37.0\nverdict: pass\n")

	dir := filepath.Join("..", "testdata", "data-only")
	status, out, diagnostics = run(t, "pack", "--dir", dir, "--out", t.TempDir(), "--host", app)
	require.Zero(t, status, diagnostics)
	require.Contains(t, out, "data-only.tar.gz")
}

// Where --host alone does not say all of the app, nothing is said of the plugin.
func TestHostAloneThatDoesNotSayTheAppIsNeverAVerdict(t *testing.T) {
	archive := packedAsking(t, "0.37.0")
	noSDK := runtimeFolder(t, "0.36.1", "", false)
	other := runtimeFolder(t, "0.37.0", "0.37.0", true)
	require.NoError(t, os.WriteFile(filepath.Join(other, "package.json"),
		[]byte(`{"name":"@omniviewdev/runtime","version":"0.38.0"}`), 0o600))
	stranger := runtimeFolder(t, "0.37.0", "0.37.0", true)
	require.NoError(t, os.WriteFile(filepath.Join(stranger, "package.json"),
		[]byte(`{"name":"@example/not-the-runtime","version":"0.37.0"}`), 0o600))
	// An index beside the package's own contract would be read without the package being looked at.
	twice := runtimeFolder(t, "0.37.0", "0.37.0", true)
	require.NoError(t, os.CopyFS(twice, os.DirFS(filepath.Join(twice, "dist", "contract", "sdk"))))
	require.NoError(t, os.WriteFile(filepath.Join(twice, "index.json"),
		[]byte(`{"format":"omniview.contract-index/v1","build":{"owner":"host","version":"0.36.1"},"surfaces":[]}`), 0o600))
	// A build from a checkout calls itself dev, whatever its package says, so the package's word is not taken for it.
	checkout := runtimeFolder(t, "dev", "0.35.2", true)
	require.NoError(t, os.WriteFile(filepath.Join(checkout, "package.json"),
		[]byte(`{"name":"@omniviewdev/runtime","version":"0.7.4"}`), 0o600))
	// What a package says of its version is printed, so it is to be a version and nothing else.
	forged := runtimeFolder(t, "dev", "0.35.2", true)
	require.NoError(t, os.WriteFile(filepath.Join(forged, "package.json"),
		[]byte(`{"name":"@omniviewdev/runtime","version":"1.0.0\nverdict: pass"}`), 0o600))
	// A folder whose dist/contract cannot be looked into may be a package: it is not read as a contract folder, whose
	// package.json nothing would look at.
	hidden := filepath.Join(runtimeFolder(t, "0.37.0", "0.37.0", true), "dist", "contract")
	require.NoError(t, os.WriteFile(filepath.Join(hidden, "dist"), []byte("not a folder"), 0o600))
	for name, held := range map[string]struct{ host, says string }{
		"a dist that cannot be looked into":      {hidden, "not a directory"},
		"a numbered package of a checkout":       {checkout, "dist/contract"},
		"a version that is none":                 {forged, "@omniviewdev/runtime"},
		"a package of another name":              {stranger, "@omniviewdev/runtime"},
		"an index beside the package's contract": {twice, "give the one that is meant"},
		"a package from before it named its SDK": {noSDK, "give --host-sdk"},
		"an index alone, as in a checkout":       {filepath.Join(noSDK, "dist", "contract"), "give --host-sdk"},
		"a package of another build":             {other, "another build"},
		"no such folder":                         {filepath.Join(noSDK, "absent"), "absent"},
	} {
		for _, args := range [][]string{
			{"verify", archive, "--host", held.host},
			{"pack", "--dir", filepath.Join("..", "testdata", "data-only"), "--out", t.TempDir(), "--host", held.host},
		} {
			status, out, diagnostics := run(t, args...)
			require.Equal(t, 5, status, "%s %v: %s", name, args, diagnostics)
			require.Empty(t, out, "%s %v", name, args)
			require.Contains(t, diagnostics, held.says, "%s %v", name, args)
			require.NotContains(t, diagnostics, "\nverdict: pass", "%s %v", name, args)
		}
	}

	// The contract folder of a checkout's build stands for itself.
	status, out, diagnostics := run(t, "verify", archive, "--host", filepath.Join(checkout, "dist", "contract"))
	require.Equal(t, 1, status, diagnostics)
	require.Contains(t, out, "against host dev\n")
}
