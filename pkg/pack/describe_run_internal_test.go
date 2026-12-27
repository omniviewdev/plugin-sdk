//go:build unix

package pack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// script is an executable that stands in for a plugin binary.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	return path
}

func TestADescribeRunIsBounded(t *testing.T) {
	// The short deadline is only for a script that never ends: whenever it fires, the run fails as it must.
	for name, c := range map[string]struct {
		body     string
		deadline time.Duration
		want     string
	}{
		"endless output":              {"while :; do echo xxxxxxxx; done", describeDeadline, "more than a description"},
		"no end":                      {"sleep 1000", 100 * time.Millisecond, "did not describe itself"},
		"a child that holds the pipe": {"sleep 1000 & echo {}", describeDeadline, "left its output open"},
		"a failure":                   {"exit 7", describeDeadline, "could not describe itself"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := runDescribe(context.Background(), script(t, c.body), c.deadline)
			require.ErrorContains(t, err, c.want)
			// A run that did not finish says nothing about the plugin; one that ended badly does.
			var unfinished *UnfinishedError
			require.Equal(t, name != "a failure", errors.As(err, &unfinished), err)
		})
	}
}

// The go command that finds the SDK ends with its context, also when what it started holds its output open.
func TestFindingTheModuleEndsWithItsContext(t *testing.T) {
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nsleep 30 & wait\n"), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := findModule(ctx, t.TempDir())
	require.Error(t, err)
	require.Less(t, time.Since(began), 10*time.Second)
}

// A failed run says what the binary wrote to standard error: the end of it, bounded, with no control character.
func TestAFailedDescribeRunShowsTheEndOfStandardError(t *testing.T) {
	_, err := runDescribe(context.Background(), script(t, `printf 'bo\033[31mom\n' >&2; exit 7`), describeDeadline)
	require.ErrorContains(t, err, "could not describe itself")
	require.ErrorContains(t, err, `bo\x1b[31mom`)
	require.NotContains(t, err.Error(), "\x1b")

	long := `head -c 100000 /dev/zero | tr '\0' x >&2; echo LAST >&2; exit 1`
	_, err = runDescribe(context.Background(), script(t, long), describeDeadline)
	require.ErrorContains(t, err, "LAST")
	require.Less(t, len(err.Error()), 8<<10)
}

// The author's environment does not reach the binary, and it runs in an empty home that is gone afterwards.
func TestADescribeRunHasACleanEnvironment(t *testing.T) {
	t.Setenv("OMNIVIEW_TEST_SECRET", "c4n4ry")
	t.Setenv("HOME", t.TempDir())
	seen := filepath.Join(t.TempDir(), "seen")
	// Quoted for the shell: a temporary folder may hold a space.
	into := "'" + seen + "'"
	binary := script(t, "env > "+into+"; pwd >> "+into+"; ls -A \"$HOME\" >> "+into+"; printf ok")
	out, err := runDescribe(context.Background(), binary, describeDeadline)
	require.NoError(t, err)
	require.Equal(t, "ok", string(out))
	data, err := os.ReadFile(seen)
	require.NoError(t, err)
	require.NotContains(t, string(data), "c4n4ry")
	require.Contains(t, string(data), "OMNIVIEW_DESCRIBE=1")
	var home string
	for line := range strings.SplitSeq(string(data), "\n") {
		if value, found := strings.CutPrefix(line, "HOME="); found {
			home = value
		}
	}
	require.NotEmpty(t, home)
	require.NotEqual(t, os.Getenv("HOME"), home)
	require.NoDirExists(t, home)
}
