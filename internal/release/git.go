package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
)

// maxGitOutput bounds what is read from one git command: a list of tags is far smaller.
const maxGitOutput = 1 << 20

// maxGitStderr bounds what is kept of git's complaint.
const maxGitStderr = 4096

// environment is the environment of the programs that a release runs. A release reads the repository it is given and no
// other, so no variable that relocates one reaches a program that it runs.
func environment(extra ...string) []string { return contractgen.GitEnvironment(extra...) }

// git runs git on the repository at dir (named with -C, so that no current directory or inherited variable chooses
// another one) with a fixed argument list (never a shell, never text that is not already checked) and returns its
// standard output, read through a bound. Git never asks for a password here.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // See above.
	cmd.Env = environment("LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &cappedWriter{buffer: &stderr, left: maxGitStderr}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxGitOutput+1))
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	switch {
	case readErr != nil:
		return "", readErr
	case len(data) > maxGitOutput:
		return "", errors.New("git: the answer is larger than the limit")
	case waitErr != nil:
		return "", fmt.Errorf("git %s: %w: %s", args[0], waitErr, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(data), "\n"), nil
}

// cappedWriter keeps the first bytes written to it and drops the rest.
type cappedWriter struct {
	buffer *bytes.Buffer
	left   int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if take := min(len(p), w.left); take > 0 {
		w.buffer.Write(p[:take])
		w.left -= take
	}
	return len(p), nil
}

// lines are the non-empty lines of git output.
func lines(output string) []string {
	return slices.DeleteFunc(strings.Split(output, "\n"), func(line string) bool { return line == "" })
}
