//go:build unix

package pack_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// The facts describe what is packed: a binary or a manifest that changes while the pack reads it fails the pack.
func TestAChangeWhileThePackReadsFailsIt(t *testing.T) {
	rewrite := func(t *testing.T, opts pack.Options, name, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(opts.Dir, filepath.FromSlash(name)), []byte(content), 0o600))
	}
	binary := "bin/" + hostPlatform + "/" + pack.BinaryName(hostPlatform)
	for name, during := range map[string]func(t *testing.T, tools *pack.Tools, opts pack.Options){
		"the binary while it describes": func(t *testing.T, tools *pack.Tools, opts pack.Options) {
			describe := tools.Describe
			tools.Describe = func(ctx context.Context, path string) ([]byte, error) {
				rewrite(t, opts, binary, "another binary")
				return describe(ctx, path)
			}
		},
		"the binary while its build info is read": func(t *testing.T, tools *pack.Tools, opts pack.Options) {
			info := tools.BuildInfo
			tools.BuildInfo = func(path string) (*debug.BuildInfo, error) {
				rewrite(t, opts, binary, "another binary")
				return info(path)
			}
		},
		"the manifest": func(t *testing.T, tools *pack.Tools, opts pack.Options) {
			describe := tools.Describe
			tools.Describe = func(ctx context.Context, path string) ([]byte, error) {
				rewrite(t, opts, "plugin.yaml", "id: backend\nversion: 9.9.9\ncapabilities: [resource, ui]\n")
				return describe(ctx, path)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := fake(t)
			opts := backendPlugin(t, b)
			tools := b.tools()
			during(t, &tools, opts)
			_, err := pack.Build(t.Context(), pack.WithTools(opts, tools))
			require.ErrorContains(t, err, "changed")
			noArchive(t, opts)
		})
	}
}

// A capability that a binary serves and this ov does not know is a mismatch, never dropped.
func TestAServedCapabilityThatIsNotDeclaredIsAMismatch(t *testing.T) {
	for _, name := range []string{"teleport", "ui"} {
		b := fake(t)
		b.serves = []string{"resource", "settings", name}
		opts := backendPlugin(t, b)
		_, err := pack.Build(t.Context(), opts)
		require.ErrorContains(t, err, name)
		noArchive(t, opts)
	}
}

// A binary built against a local SDK has no version to go by: it is run only when it holds the description's format.
func TestADevelopmentBinaryIsRunOnlyWhenItCanDescribe(t *testing.T) {
	for content, runs := range map[string]bool{
		"an old binary": false,
		"xx" + strings.Repeat("y", 1<<16) + contract.DescribeFormat: true,
	} {
		b := fake(t)
		opts := backendPlugin(t, b)
		index, err := os.ReadFile(filepath.Join(b.sdk, "pkg", "contract", "index.json"))
		require.NoError(t, err)
		content = string(index) + content
		put(t, opts.Dir, "bin/"+hostPlatform+"/"+pack.BinaryName(hostPlatform), content)
		tools := b.tools()
		tools.Module = func(context.Context, string) (pack.Module, error) {
			return pack.Module{Dir: b.sdk, Version: "(devel)"}, nil
		}
		tools.BuildInfo = func(string) (*debug.BuildInfo, error) {
			goos, goarch, _ := strings.Cut(hostPlatform, "_")
			return &debug.BuildInfo{
				GoVersion: "go1.26.0",
				Settings:  []debug.BuildSetting{{Key: "GOOS", Value: goos}, {Key: "GOARCH", Value: goarch}},
				Deps: []*debug.Module{{
					Path: "github.com/omniviewdev/plugin-sdk", Version: "v0.65.0",
					Replace: &debug.Module{Path: "../plugin-sdk"},
				}},
			}, nil
		}
		_, err = pack.Build(t.Context(), pack.WithTools(opts, tools))
		if runs {
			require.NoError(t, err)
			require.Equal(t, 1, *b.ran)
			continue
		}
		require.ErrorContains(t, err, "cannot describe")
		require.Zero(t, *b.ran)
	}
}

// hostWithMember is a host whose one surface holds a member of an exported type, which only a snapshot can confirm.
func hostWithMember(t *testing.T) (string, []contract.Use) {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, "index.json", `{"format":"omniview.contract-index/v1","build":{"owner":"host","version":"0.37.0"},`+
		`"surfaces":[{"id":"host/ui-contribution@1","native":"contributionV1","revision":0,"kind":["ts"],`+
		`"direction":"produced","items":[]}]}`)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "snapshots"), 0o750))
	return dir, []contract.Use{
		{Surface: "host/ui-contribution@1", Required: 0, Items: []string{"member:contributionV1.pages"}},
	}
}

// A host check that could not judge an item says so, and a pipe in a snapshot folder is refused, not waited on.
func TestAnUnverifiedHostCheckIsReported(t *testing.T) {
	host, uses := hostWithMember(t)
	require.NoError(t, syscall.Mkfifo(filepath.Join(host, "snapshots", "host__ui-contribution@1.json"), 0o600))
	b := fake(t)
	opts := backendPlugin(t, b)
	writeUI(t, opts.UI, "backend", uses, "assets/views.js")
	opts.Host, opts.HostSDK = host, b.sdk
	result, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	require.NotEmpty(t, result.Unverified)
	require.Equal(t, contract.RuleDetailUnverifiable, result.Unverified[0].Rule)
}

func TestLinksAndBinariesWithNoBackendAreRefused(t *testing.T) {
	b := fake(t)
	opts := backendPlugin(t, b)
	// Another platform than this machine's, whose folder is there already.
	other := "linux_386"
	if hostPlatform == other {
		other = "linux_arm64"
	}
	require.NoError(t, os.Symlink(filepath.Join(opts.Binaries, hostPlatform), filepath.Join(opts.Binaries, other)))
	_, err := pack.Build(t.Context(), opts)
	require.ErrorContains(t, err, other)
	noArchive(t, opts)

	dir := fixture(t, "data-only")
	put(t, dir, "bin/"+hostPlatform+"/"+pack.BinaryName(hostPlatform), "x")
	data := pack.Options{Dir: dir, Binaries: filepath.Join(dir, "bin"), Out: filepath.Join(dir, "dist")}
	_, err = pack.Build(t.Context(), pack.WithTools(data, fake(t).tools()))
	require.ErrorContains(t, err, "binaries")
	noArchive(t, data)
}

// The describe run has a session of its own, so it has no controlling terminal and ends as one group.
func TestADescribeRunHasItsOwnSession(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "1000")
	_, kill := pack.Isolate(cmd)
	require.NoError(t, cmd.Start())
	defer func() {
		kill()
		_ = cmd.Wait() // Killed.
	}()
	session, err := unix.Getsid(cmd.Process.Pid)
	require.NoError(t, err)
	require.Equal(t, cmd.Process.Pid, session)
}

// development is a tool set whose binaries, and whose source, link a local copy of the SDK.
func development(b built) pack.Tools {
	tools := b.tools()
	info := tools.BuildInfo
	tools.BuildInfo = func(path string) (*debug.BuildInfo, error) {
		read, err := info(path)
		if err == nil {
			// Two checkouts write their replacement alike: the string says nothing of what was built.
			read.Deps[0].Replace = &debug.Module{Path: "../sdk"}
		}
		return read, err
	}
	tools.Module = func(context.Context, string) (pack.Module, error) {
		return pack.Module{Dir: b.sdk, Version: "(devel)"}, nil
	}
	return tools
}

// builtWith is the bytes of a development binary that can describe and holds the index of the SDK folder.
func builtWith(t *testing.T, sdk, platform string) string {
	t.Helper()
	index, err := os.ReadFile(filepath.Join(sdk, "pkg", "contract", "index.json"))
	require.NoError(t, err)
	return contract.DescribeFormat + platform + string(index)
}

// Every development binary is built with the SDK of the source: it holds that SDK's index.
func TestEachDevelopmentBinaryHoldsTheIndexOfTheSource(t *testing.T) {
	other := "linux_arm64"
	if hostPlatform == other {
		other = "linux_amd64"
	}
	stales := map[string]string{"both": "", "the other platform's is older": other, "this one's": hostPlatform}
	for name, stale := range stales {
		t.Run(name, func(t *testing.T) {
			b := fake(t)
			opts := backendPlugin(t, b, other)
			for _, platform := range []string{hostPlatform, other} {
				content := builtWith(t, b.sdk, platform)
				if platform == stale {
					content = strings.Replace(content, `"owner": "sdk"`, `"owner":  "sdk"`, 1)
				}
				put(t, opts.Dir, "bin/"+platform+"/"+pack.BinaryName(platform), content)
			}
			_, err := pack.Build(t.Context(), pack.WithTools(opts, development(b)))
			if stale == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "another copy")
			require.Zero(t, *b.ran)
		})
	}
}

// A Windows binary is plugin.exe.
func TestAWindowsBinaryIsFoundByItsName(t *testing.T) {
	b := fake(t)
	opts := backendPlugin(t, b, "windows_amd64")
	_, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	_, members := read(t, filepath.Join(opts.Out, "backend-windows_amd64.tar.gz"))
	require.Contains(t, members, "bin/plugin.exe")
}

// The UI build speaks for host surfaces only: what it says of an SDK surface is left out.
func TestTheUIBuildGivesHostRowsOnly(t *testing.T) {
	b := fake(t)
	opts := backendPlugin(t, b)
	writeUI(t, opts.UI, "backend", []contract.Use{
		{Surface: "host/kit@0", Required: 0, Items: []string{"export:Stack"}},
		{Surface: "sdk/logs@2", Required: 0, Items: []string{}},
		{Surface: "sdk/handshake@1", Required: 0, Items: []string{}},
	}, "assets/views.js")
	_, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	var surfaces []string
	for _, use := range factsOf(t, filepath.Join(opts.Out, "backend-"+hostPlatform+".tar.gz")).Uses {
		surfaces = append(surfaces, use.Surface)
	}
	require.Contains(t, surfaces, "host/kit@0")
	require.NotContains(t, surfaces, "sdk/logs@2")
}

// An index is merged only when its header says whose it is and of which build.
func TestAnIndexWithAnotherHeaderIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ file, from, to string }{
		"the host's of another owner": {"index.json", `"owner":"host"`, `"owner":"sdk"`},
		"the host's with no version":  {"index.json", `"version":"0.37.0"`, `"version":""`},
		"the SDK's of another owner":  {"pkg/contract/index.json", `"owner": "sdk"`, `"owner": "host"`},
		"the SDK's with no version":   {"pkg/contract/index.json", `"version": "dev"`, `"version": ""`},
		"a version of two lines":      {"index.json", `"version":"0.37.0"`, `"version":"0.37.0\nx"`},
		"a commit that is not one":    {"index.json", `"version":"0.37.0"`, `"version":"0.37.0","commit":"not-hex"`},
	} {
		t.Run(name, func(t *testing.T) {
			host, _ := hostWithMember(t)
			sdk := sdkFolder(t)
			path := filepath.Join(host, c.file)
			if strings.HasPrefix(c.file, "pkg/") {
				path = filepath.Join(sdk, filepath.FromSlash(c.file))
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Contains(t, string(data), c.from)
			require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), c.from, c.to, 1)), 0o600))
			opts := backendPlugin(t, fake(t))
			opts.Host, opts.HostSDK = host, sdk
			_, err = pack.Build(t.Context(), opts)
			require.ErrorContains(t, err, "header")
			noArchive(t, opts)
		})
	}
}

// The budget holds for the facts that are written alone too, which name every binary.
func TestFactsAloneAreHeldToTheBudget(t *testing.T) {
	platforms := make([]string, 0, 40)
	for i := range 40 {
		platforms = append(platforms, "linux_arch"+strconv.Itoa(100+i))
	}
	const budget = 64 << 10
	size := func(items []string, more ...string) (int, error) {
		b := fake(t)
		opts := backendPlugin(t, b, more...)
		writeUI(t, opts.UI, "backend", []contract.Use{{Surface: "host/kit@0", Required: 0, Items: items}},
			"assets/views.js")
		opts.FactsOnly = true
		result, err := pack.Build(t.Context(), opts)
		if err != nil {
			return 0, err
		}
		data, err := os.ReadFile(result.Written[0])
		require.NoError(t, err)
		return len(data), nil
	}
	// Items that bring the facts of one platform close under the budget.
	var items []string
	for i := range 100 {
		items = append(items, fmt.Sprintf("export:N%099d", i))
	}
	first, err := size(items)
	require.NoError(t, err)
	perItem := (first - 1000) / len(items)
	for i := len(items); first+(i-100+1)*perItem < budget-2000; i++ {
		items = append(items, fmt.Sprintf("export:N%099d", i))
	}
	alone, err := size(items)
	require.NoError(t, err)
	require.Less(t, alone, budget)
	_, err = size(items, platforms...)
	require.ErrorContains(t, err, "larger than")
}

// A plugin with a backend and no --binaries is told which flag it lacks.
func TestAMissingBinariesFlagIsNamed(t *testing.T) {
	opts := backendPlugin(t, fake(t))
	opts.Binaries = ""
	_, err := pack.Build(t.Context(), opts)
	require.ErrorContains(t, err, "--binaries")
}

// A module that the Go command is told not to take from a proxy is not fetched from its repository either.
func TestTheGoCommandAsksNoRepository(t *testing.T) {
	bin := t.TempDir()
	ran := filepath.Join(t.TempDir(), "ran")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho x >> '"+ran+"'\nexit 1\n"), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GONOPROXY", "github.com/omniviewdev")
	t.Setenv("GONOSUMDB", "github.com/omniviewdev")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	dir := t.TempDir()
	put(t, dir, "go.mod", "module example.com/a\n\ngo 1.26\n\nrequire github.com/omniviewdev/plugin-sdk v0.999.0\n")
	_, err := pack.FindModule(t.Context(), dir)
	require.Error(t, err)
	require.NoFileExists(t, ran)
}

// The Go command that pack runs reads nothing from the network, and says why it cannot answer beside a vendor folder.
func TestTheGoCommandIsOfflineAndExplainsAVendorFolder(t *testing.T) {
	var asked atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer proxy.Close()
	t.Setenv("GOPROXY", proxy.URL)
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "off")
	t.Setenv("GONOSUMDB", "github.com/omniviewdev")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	dir := t.TempDir()
	put(t, dir, "go.mod", "module example.com/a\n\ngo 1.26\n\nrequire github.com/omniviewdev/plugin-sdk v0.999.0\n")
	_, err := pack.FindModule(t.Context(), dir)
	require.Error(t, err)
	require.Zero(t, asked.Load())

	t.Setenv("GOFLAGS", "")
	put(t, dir, "vendor/modules.txt", "# github.com/omniviewdev/plugin-sdk v0.999.0\n## explicit\n")
	_, err = pack.FindModule(t.Context(), dir)
	require.ErrorContains(t, err, "vendor folder")
}
