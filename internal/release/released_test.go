package release_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/release"
)

const (
	releasedDir = "internal/compat/released"
	tidy        = "go mod tidy -modfile=v0.2.0.mod"
)

// releasedFixture is a repository whose latest release, v0.2.0, has no file in internal/compat/released yet. The
// release holds two modules replaced by forks; main has moved one of them since.
func releasedFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	write(t, f.dir, releasedDir+"/go.mod",
		"module github.com/omniviewdev/plugin-sdk/internal/compat/released\n\ngo 1.27.0\n")
	goMod := func(fork string) string {
		return "module github.com/omniviewdev/plugin-sdk\n\ngo 1.27.0\n\n" +
			"// why\nreplace example.com/a => example.com/fork-a " + fork + "\n\n" +
			"replace example.com/b v1.0.0 => example.com/fork-b v1.0.1\n"
	}
	write(t, f.dir, "go.mod", goMod("v1.0.0"))
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "release")
	git(t, f.dir, "tag", "-a", "v0.2.0", "-m", "v0.2.0")
	write(t, f.dir, "go.mod", goMod("v1.1.0"))
	git(t, f.dir, "commit", "-q", "-am", "newer fork")
	git(t, f.dir, "push", "-q", "origin", "main", "--tags")
	return f
}

// tidies is the recorder's tools with a `go mod tidy` that writes the sum file, or fails with err after writing it.
func tidies(t *testing.T, c *commands, err error) release.ProtoTools {
	t.Helper()
	tools := c.tools()
	tools.ContractCheck = func(context.Context, string, string) error { return nil }
	run := tools.Run
	tools.Run = func(ctx context.Context, dir string, stdout io.Writer, name string, args ...string) error {
		if name == "go" && len(args) == 3 && args[0] == "mod" && args[1] == "tidy" {
			c.ran = append(c.ran, name+" "+strings.Join(args, " "))
			require.Equal(t, filepath.FromSlash(releasedDir), dir[len(dir)-len(releasedDir):])
			sum := strings.TrimSuffix(strings.TrimPrefix(args[2], "-modfile="), ".mod") + ".sum"
			write(t, dir, sum, "sum\n")
			return err
		}
		return run(ctx, dir, stdout, name, args...)
	}
	return tools
}

func TestAReleaseIsHeldAgainstTheOneBefore(t *testing.T) {
	f := releasedFixture(t)
	options := release.Options{Version: "0.3.0", NoFetch: true}

	_, err := f.run(options, tidies(t, &commands{}, nil))
	require.Equal(t, release.ReasonReleased, refusal(t, err))
	require.ErrorContains(t, err, "internal/compat/released/v0.2.0.mod and .sum are not there: "+
		"run hack/release.sh 0.3.0 --write, which adds them")
	require.Empty(t, git(t, f.dir, "status", "--porcelain"), "a dry run writes nothing")

	// The proxy does not serve the tag, say: nothing is left behind, the section neither.
	options.Write = true
	_, err = f.run(options, tidies(t, &commands{}, errors.New("unknown revision v0.2.0")))
	require.ErrorContains(t, err, "unknown revision v0.2.0")
	require.Empty(t, git(t, f.dir, "status", "--porcelain"))

	ran := &commands{}
	plan, err := f.run(options, tidies(t, ran, nil))
	require.NoError(t, err)
	require.Contains(t, ran.ran, tidy)
	require.Equal(t, []string{releasedDir + "/v0.2.0.mod", releasedDir + "/v0.2.0.sum"}, plan.Released)
	mod, err := os.ReadFile(filepath.Join(f.dir, releasedDir, "v0.2.0.mod"))
	require.NoError(t, err)
	// The replace lines are those of the release, not those of main.
	require.Equal(t, "module github.com/omniviewdev/plugin-sdk/internal/compat/released\n\ngo 1.27.0\n\n"+
		"require github.com/omniviewdev/plugin-sdk v0.2.0\n\n"+
		"replace example.com/a => example.com/fork-a v1.0.0\n\n"+
		"replace example.com/b v1.0.0 => example.com/fork-b v1.0.1\n", string(mod))
	require.FileExists(t, filepath.Join(f.dir, "CHANGELOG.md"))

	// Merged, the files are there: the same command adds nothing, and a dry run is clear.
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "changelog")
	f.push()
	again := &commands{}
	plan, err = f.run(release.Options{Version: "0.3.0", NoFetch: true}, tidies(t, again, nil))
	require.NoError(t, err)
	require.Empty(t, plan.Released)
	require.NotContains(t, again.ran, tidy)
}

// A section that was written by hand refuses the release, and the files go with it.
func TestARefusedChangelogLeavesNoReleasedFiles(t *testing.T) {
	f := releasedFixture(t)
	write(t, f.dir, "CHANGELOG.md", "# Changelog\n\n## v0.3.0 - 2026-01-02\n\nby hand\n")
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "by hand")
	f.push()
	_, err := f.run(release.Options{Version: "0.3.0", Write: true, NoFetch: true}, tidies(t, &commands{}, nil))
	require.Equal(t, release.ReasonExists, refusal(t, err))
	require.Empty(t, git(t, f.dir, "status", "--porcelain"))
}
