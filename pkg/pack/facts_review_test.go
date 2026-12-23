//go:build unix

package pack_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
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
	binary := "bin/" + hostPlatform + "/plugin"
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
		put(t, opts.Dir, "bin/"+hostPlatform+"/plugin", content)
		tools := b.tools()
		tools.Module = func(context.Context, string) (pack.Module, error) {
			return pack.Module{Dir: b.sdk, Version: "(devel)", Sum: ""}, nil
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
		_, err := pack.Build(t.Context(), pack.WithTools(opts, tools))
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
	require.NoError(t, os.Symlink(filepath.Join(opts.Binaries, hostPlatform), filepath.Join(opts.Binaries, "linux_386")))
	_, err := pack.Build(t.Context(), opts)
	require.ErrorContains(t, err, "linux_386")
	noArchive(t, opts)

	dir := fixture(t, "data-only")
	put(t, dir, "bin/"+hostPlatform+"/plugin", "x")
	data := pack.Options{Dir: dir, Binaries: filepath.Join(dir, "bin"), Out: filepath.Join(dir, "dist")}
	_, err = pack.Build(t.Context(), pack.WithTools(data, fake(t).tools()))
	require.ErrorContains(t, err, "binaries")
	noArchive(t, data)
}

// The describe run has a session of its own, so it has no controlling terminal and ends as one group.
func TestADescribeRunHasItsOwnSession(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "1000")
	kill := pack.Isolate(cmd)
	require.NoError(t, cmd.Start())
	defer func() {
		kill()
		_ = cmd.Wait() // Killed.
	}()
	session, err := unix.Getsid(cmd.Process.Pid)
	require.NoError(t, err)
	require.Equal(t, cmd.Process.Pid, session)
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
	put(t, dir, "go.mod", "module example.com/a\n\ngo 1.26\n\nrequire github.com/omniviewdev/plugin-sdk v9.9.9\n")
	_, err := pack.FindModule(t.Context(), dir)
	require.Error(t, err)
	require.Zero(t, asked.Load())

	t.Setenv("GOFLAGS", "")
	put(t, dir, "vendor/modules.txt", "# github.com/omniviewdev/plugin-sdk v9.9.9\n## explicit\n")
	_, err = pack.FindModule(t.Context(), dir)
	require.ErrorContains(t, err, "vendor folder")
}
