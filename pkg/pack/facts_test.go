package pack_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

const hostPlatform = runtime.GOOS + "_" + runtime.GOARCH

// sdkFolder is a folder that holds what a pack reads of an SDK module.
func sdkFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	names := []string{"pkg/contract/index.json", "pkg/contract/snapshots", "schema/contract/describe/v1.json"}
	for _, name := range names {
		from := filepath.Join("..", "..", filepath.FromSlash(name))
		to := filepath.Join(dir, filepath.FromSlash(name))
		info, err := os.Stat(from)
		require.NoError(t, err)
		if info.IsDir() {
			require.NoError(t, os.CopyFS(to, os.DirFS(from)))
			continue
		}
		data, err := os.ReadFile(from)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(to), 0o750))
		require.NoError(t, os.WriteFile(to, data, 0o600))
	}
	return dir
}

// built is a fake toolchain: what each platform's binary links and what the binary of this platform says of itself.
type built struct {
	sdk      string
	versions map[string]string
	id       string
	serves   []string
	traits   []string
	ran      *int
	// module is the SDK version of the source's module, v0.65.0 where empty.
	module string
}

func (b built) tools() pack.Tools {
	return pack.Tools{
		BuildInfo: func(path string) (*debug.BuildInfo, error) {
			platform := filepath.Base(filepath.Dir(path))
			goos, goarch, _ := strings.Cut(platform, "_")
			version := "v0.65.0"
			if other, set := b.versions[platform]; set {
				version = other
			}
			return &debug.BuildInfo{
				GoVersion: "go1.26.0",
				Settings:  []debug.BuildSetting{{Key: "GOOS", Value: goos}, {Key: "GOARCH", Value: goarch}},
				Deps:      []*debug.Module{{Path: "github.com/omniviewdev/plugin-sdk", Version: version, Sum: "h1:a"}},
			}, nil
		},
		Module: func(context.Context, string) (pack.Module, error) {
			return pack.Module{Dir: b.sdk, Version: cmp.Or(b.module, "v0.65.0"), Sum: "h1:a"}, nil
		},
		Describe: func(context.Context, string) ([]byte, error) {
			*b.ran++
			return contract.MarshalDescribe(contract.Describe{
				Format: contract.DescribeFormat, ID: b.id, Capabilities: b.serves,
				Traits: contract.DescribeTraits{Resource: b.traits},
			})
		},
	}
}

func fake(t *testing.T) built {
	t.Helper()
	ran := 0
	return built{
		sdk: sdkFolder(t), id: "backend", serves: []string{"resource", "settings"}, traits: []string{"health"}, ran: &ran,
	}
}

// writeUI writes a built UI of a plugin with the files, and its ui-facts.json.
func writeUI(t *testing.T, dir, id string, uses []contract.Use, names ...string) {
	t.Helper()
	for _, name := range names {
		put(t, dir, name, "export {};\n")
	}
	data, err := json.Marshal(contract.UIFacts{
		Format: contract.UIFactsFormat, PluginID: id, Built: contract.UIBuilt{Kit: "1.0.0"},
		Files: uiFiles(t, dir, names...), Uses: uses,
	})
	require.NoError(t, err)
	put(t, dir, "ui-facts.json", string(data))
}

// backendPlugin is a plugin with a backend and a UI, with a binary for each platform.
func backendPlugin(t *testing.T, tools built, platforms ...string) pack.Options {
	t.Helper()
	dir := fixture(t, "backend")
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "ui")))
	writeUI(t, filepath.Join(dir, "ui"), "backend", []contract.Use{
		{Surface: "host/kit@0", Required: 0, Items: []string{"export:Stack"}},
	}, "assets/views.js")
	for _, platform := range append([]string{hostPlatform}, platforms...) {
		put(t, dir, "bin/"+platform+"/"+pack.BinaryName(platform), "binary of "+platform)
	}
	opts := pack.Options{
		Dir: dir, Binaries: filepath.Join(dir, "bin"), UI: filepath.Join(dir, "ui"), Out: filepath.Join(dir, "dist"),
	}
	return pack.WithTools(opts, tools.tools())
}

func factsOf(t *testing.T, archive string) contract.Facts {
	t.Helper()
	_, members := read(t, archive)
	facts, err := contract.ParseFacts([]byte(members[contract.FactsFile].content))
	require.NoError(t, err)
	return facts
}

func TestAPackOfEachPlatformHasTheSameUsesAndItsOwnBinary(t *testing.T) {
	other := "linux_arm64"
	if hostPlatform == other {
		other = "linux_amd64"
	}
	opts := backendPlugin(t, fake(t), other)
	result, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	require.Len(t, result.Written, 2)
	first := factsOf(t, filepath.Join(opts.Out, "backend-"+hostPlatform+".tar.gz"))
	second := factsOf(t, filepath.Join(opts.Out, "backend-"+other+".tar.gz"))
	require.Equal(t, first.Uses, second.Uses)
	require.Len(t, first.Binaries, 1)
	sum := sha256.Sum256([]byte("binary of " + hostPlatform))
	require.Equal(t, hex.EncodeToString(sum[:]), first.Binaries[0].SHA256)
	require.Equal(t, "v0.65.0", first.Built.SDK)
	require.Equal(t, "1.0.0", first.Built.Kit)
	require.Regexp(t, "^sha256:", first.Built.SDKIndex)
	_, members := read(t, filepath.Join(opts.Out, "backend-"+hostPlatform+".tar.gz"))
	manifest := sha256.Sum256([]byte(members["plugin.yaml"].content))
	require.Equal(t, "sha256:"+hex.EncodeToString(manifest[:]), first.ManifestDigest)
	surfaces := map[string]contract.Use{}
	for _, use := range first.Uses {
		surfaces[use.Surface] = use
	}
	require.Equal(t, []string{"trait:health"}, surfaces["sdk/resource@5"].Items)
	require.Equal(t, []string{"export:Stack"}, surfaces["host/kit@0"].Items)

	index, err := contract.SDKIndex()
	require.NoError(t, err)
	sdkOnly := first
	sdkOnly.Uses = nil
	for _, use := range first.Uses {
		if strings.HasPrefix(use.Surface, "sdk/") {
			sdkOnly.Uses = append(sdkOnly.Uses, use)
		}
	}
	require.Equal(t, contract.VerifyPass, contract.Check(sdkOnly, index).Verdict)

	again := backendPlugin(t, fake(t), other)
	_, err = pack.Build(t.Context(), again)
	require.NoError(t, err)
	for _, platform := range []string{hostPlatform, other} {
		name := "backend-" + platform + ".tar.gz"
		a, unread := os.ReadFile(filepath.Join(opts.Out, name))
		require.NoError(t, unread)
		b, unread := os.ReadFile(filepath.Join(again.Out, name))
		require.NoError(t, unread)
		require.Equal(t, a, b, name)
	}
}

// noArchive asserts that a failed pack left nothing.
func noArchive(t *testing.T, opts pack.Options) {
	t.Helper()
	entries, err := os.ReadDir(opts.Out)
	if !errors.Is(err, fs.ErrNotExist) {
		require.NoError(t, err)
		require.Empty(t, entries)
	}
}

func TestAPackThatFailsWritesNothing(t *testing.T) {
	other := "linux_arm64"
	if hostPlatform == other {
		other = "linux_amd64"
	}
	cases := map[string]struct {
		change func(t *testing.T, b *built, opts *pack.Options)
		want   string
	}{
		"two SDK versions": {func(_ *testing.T, b *built, _ *pack.Options) {
			b.versions = map[string]string{other: "v0.64.0"}
		}, "two versions of the SDK"},
		"the module is another version": {func(_ *testing.T, b *built, _ *pack.Options) {
			b.versions = map[string]string{other: "v0.64.0", hostPlatform: "v0.64.0"}
		}, "links"},
		"a capability that is not served": {func(_ *testing.T, b *built, _ *pack.Options) {
			b.serves = []string{"settings"}
		}, "does not serve it"},
		"a capability that is not declared": {func(_ *testing.T, b *built, _ *pack.Options) {
			b.serves = []string{"resource", "exec", "settings"}
		}, "does not serve it"},
		"another id": {func(_ *testing.T, b *built, _ *pack.Options) { b.id = "other" }, "describes itself as"},
		"no UI facts": {func(t *testing.T, _ *built, opts *pack.Options) {
			require.NoError(t, os.Remove(filepath.Join(opts.UI, "ui-facts.json")))
		}, "omniviewBundleV1"},
		"a file the UI facts do not list": {func(t *testing.T, _ *built, opts *pack.Options) {
			put(t, opts.UI, "assets/extra.js", "x")
		}, "assets/extra.js"},
		"a changed asset": {func(t *testing.T, _ *built, opts *pack.Options) {
			put(t, opts.UI, "assets/views.js", "changed")
		}, "assets/views.js"},
		"a retired manifest key": {func(t *testing.T, _ *built, opts *pack.Options) {
			put(t, opts.Dir, "plugin.yaml", "id: backend\nversion: \"1\"\ntheme: {}\ncapabilities: [resource, ui]\n")
		}, "theme"},
		"no version": {func(t *testing.T, _ *built, opts *pack.Options) {
			put(t, opts.Dir, "plugin.yaml", "id: backend\ncapabilities: [resource, ui]\n")
		}, "version"},
		"no binary for this platform": {func(t *testing.T, _ *built, opts *pack.Options) {
			require.NoError(t, os.RemoveAll(filepath.Join(opts.Binaries, hostPlatform)))
		}, hostPlatform},
		// The SDK in the plugin's process reads the manifest strictly: one that lacks the key would end the plugin at start.
		"a minimum Omniview that the plugin's SDK cannot read": {func(t *testing.T, b *built, opts *pack.Options) {
			path := filepath.Join(b.sdk, "pkg", "contract", "index.json")
			index, err := os.ReadFile(path)
			require.NoError(t, err)
			index = bytes.ReplaceAll(index, []byte(`"key:min_ide_version"`), []byte(`"key:min_ide_versioz"`))
			require.NoError(t, os.WriteFile(path, index, 0o600))
			put(t, opts.Dir, "plugin.yaml",
				"id: backend\nversion: \"1\"\nmin_ide_version: 0.37.0\ncapabilities: [resource, ui]\n")
		}, "plugin SDK"},
		// Any key that the plugin's SDK lacks, not only the minimum.
		"a manifest key that the plugin's SDK does not know": {func(t *testing.T, b *built, opts *pack.Options) {
			path := filepath.Join(b.sdk, "pkg", "contract", "index.json")
			index, err := os.ReadFile(path)
			require.NoError(t, err)
			index = bytes.ReplaceAll(index, []byte(`"key:category"`), []byte(`"key:categorz"`))
			require.NoError(t, os.WriteFile(path, index, 0o600))
			put(t, opts.Dir, "plugin.yaml", "id: backend\nversion: \"1\"\ncategory: cloud\ncapabilities: [resource, ui]\n")
		}, `does not know the manifest key "category"`},
		"a trait the index lacks": {func(_ *testing.T, b *built, _ *pack.Options) {
			b.traits = []string{"notATrait"}
		}, "notATrait"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			tools := fake(t)
			opts := backendPlugin(t, tools, other)
			c.change(t, &tools, &opts)
			_, err := pack.Build(t.Context(), pack.WithTools(opts, tools.tools()))
			require.ErrorContains(t, err, c.want)
			noArchive(t, opts)
		})
	}
}

// A binary whose SDK cannot describe is never run.
func TestAnOldBinaryIsNotRun(t *testing.T) {
	tools := fake(t)
	require.NoError(t, os.RemoveAll(filepath.Join(tools.sdk, "schema")))
	opts := backendPlugin(t, tools)
	_, err := pack.Build(t.Context(), opts)
	require.ErrorContains(t, err, "describe")
	require.Zero(t, *tools.ran)
	noArchive(t, opts)
}

func TestPluginsWithoutABackendRunNothing(t *testing.T) {
	tools := fake(t)
	for _, name := range []string{"data-only", "ui-only"} {
		dir := fixture(t, name)
		opts := pack.Options{Dir: dir, Out: filepath.Join(dir, "dist")}
		if name == "ui-only" {
			require.NoError(t, os.RemoveAll(filepath.Join(dir, "ui")))
			// A namespace import names the surface and adds no item.
			writeUI(t, filepath.Join(dir, "ui"), "ui-only",
				[]contract.Use{{Surface: "host/kit@0", Required: 0, Items: []string{}}}, "assets/views.js")
			opts.UI = filepath.Join(dir, "ui")
		}
		result, err := pack.Build(t.Context(), pack.WithTools(opts, tools.tools()))
		require.NoError(t, err, name)
		require.Equal(t, []string{filepath.Join(opts.Out, name+".tar.gz")}, result.Written)
		facts := factsOf(t, result.Written[0])
		require.Empty(t, facts.Binaries)
		for _, use := range facts.Uses {
			require.NotEqual(t, "sdk/handshake@1", use.Surface)
		}
	}
	require.Zero(t, *tools.ran)
}

func TestFactsOnlyWritesTheFactsOfEveryBinary(t *testing.T) {
	opts := backendPlugin(t, fake(t))
	opts.FactsOnly = true
	result, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	require.Equal(t, []string{filepath.Join(opts.Out, contract.FactsFile)}, result.Written)
	data, err := os.ReadFile(result.Written[0])
	require.NoError(t, err)
	facts, err := contract.ParseFacts(data)
	require.NoError(t, err)
	require.Len(t, facts.Binaries, 1)
}

func TestAHostThatLacksWhatThePluginUsesStopsThePack(t *testing.T) {
	hostWith := func(t *testing.T, item string) string {
		t.Helper()
		dir := t.TempDir()
		put(t, dir, "index.json", `{"format":"omniview.contract-index/v1","build":{"owner":"host","version":"0.37.0"},`+
			`"surfaces":[{"id":"host/kit@0","native":"@omniviewdev/kit","revision":0,"kind":["ts"],`+
			`"direction":"provided","items":[{"key":"`+item+`","since":0}]}]}`)
		return dir
	}
	tools := fake(t)
	opts := backendPlugin(t, tools)
	opts.Host, opts.HostSDK = hostWith(t, "export:DataTable"), tools.sdk
	_, err := pack.Build(t.Context(), opts)
	require.ErrorContains(t, err, "export:Stack")
	noArchive(t, opts)

	opts.Host = t.TempDir()
	surface := `{"id":"host/kit@0","native":"@omniviewdev/kit","revision":0,"kind":["ts"],"direction":"provided",` +
		`"items":[]}`
	put(t, opts.Host, "index.json", `{"format":"omniview.contract-index/v1","build":{"owner":"host","version":"0.37.0"},`+
		`"surfaces":[`+surface+`,`+surface+`]}`)
	_, err = pack.Build(t.Context(), opts)
	require.ErrorContains(t, err, "cannot be believed")
	noArchive(t, opts)

	opts.Host = hostWith(t, "export:Stack")
	_, err = pack.Build(t.Context(), opts)
	require.NoError(t, err)

	opts.HostSDK = ""
	_, err = pack.Build(t.Context(), opts)
	require.ErrorContains(t, err, "host-sdk")
}

func TestTheMinimumOmniviewGoesIntoTheArchiveAndItsFacts(t *testing.T) {
	tools := fake(t)
	opts := backendPlugin(t, tools)
	manifest := "id: backend\nversion: 0.1.0\nmin_ide_version: 0.37.0\ncapabilities: [resource, ui]\n"
	put(t, opts.Dir, "plugin.yaml", manifest)
	result, err := pack.Build(t.Context(), pack.WithTools(opts, tools.tools()))
	require.NoError(t, err)
	_, members := read(t, result.Written[0])
	require.Equal(t, manifest, members["plugin.yaml"].content)
	uses := factsOf(t, result.Written[0]).Uses
	i := slices.IndexFunc(uses, func(use contract.Use) bool { return use.Surface == "sdk/manifest@1" })
	require.Contains(t, uses[i].Items, "key:min_ide_version")
}

// The pack's own check is by the source's index; verify has only the build record of the binary.
func TestVerifyFindsAMinimumOmniviewInFrontOfAnSDKThatCannotReadIt(t *testing.T) {
	for sdk, verdict := range map[string]contract.VerifyVerdict{
		"v0.69.0":                               contract.VerifyFail,
		"v0.65.0":                               contract.VerifyFail,
		"v0.69.1-0.20261224000000-0123456789ab": contract.VerifyUnverified,
		"v0.70.0":                               contract.VerifyUnverified,
	} {
		t.Run(sdk, func(t *testing.T) {
			tools := fake(t)
			tools.versions, tools.module = map[string]string{hostPlatform: sdk}, sdk
			opts := backendPlugin(t, tools)
			put(t, opts.Dir, "plugin.yaml",
				"id: backend\nversion: 0.1.0\nmin_ide_version: 0.37.0\ncapabilities: [resource, ui]\n")
			result, err := pack.Build(t.Context(), pack.WithTools(opts, tools.tools()))
			require.NoError(t, err)
			report := verified(t, tools, pack.VerifyOptions{Archive: result.Written[0]})
			require.Equal(t, verdict, report.Verdict, report.Findings)
			if verdict == contract.VerifyFail {
				require.Contains(t, rules(report), "K009")
			}
		})
	}
}
