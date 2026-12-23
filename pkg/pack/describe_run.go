package pack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

const (
	// describeDeadline is how long a binary has to describe itself before its process group is killed.
	describeDeadline = 10 * time.Second
	// pipeDeadline is how long the output may stay open after the binary has ended.
	pipeDeadline = time.Second

	// describeEnvironment asks a binary to describe itself; it is sdk.DescribeEnvironment.
	describeEnvironment = "OMNIVIEW_DESCRIBE"

	// stderrTail is how much of a failed run's standard error is shown.
	stderrTail = 1 << 10
)

// capped keeps at most limit bytes; the write that would pass it stops the run.
type capped struct {
	// held is not embedded: its ReadFrom would pass Write by.
	held     bytes.Buffer
	limit    int
	exceeded bool
	stop     context.CancelFunc
}

func (c *capped) Write(p []byte) (int, error) {
	if c.held.Len()+len(p) > c.limit {
		c.exceeded = true
		c.stop()
		return 0, errors.New("pack: more output than a description holds")
	}
	return c.held.Write(p)
}

// lastBytes keeps the last limit bytes written to it.
type lastBytes struct {
	held  []byte
	limit int
}

func (l *lastBytes) Write(p []byte) (int, error) {
	l.held = append(l.held, p[max(0, len(p)-l.limit):]...)
	l.held = l.held[max(0, len(l.held)-l.limit):]
	return len(p), nil
}

// said is the end of what the binary wrote to standard error, quoted so that it cannot drive a terminal.
func (l *lastBytes) said() string {
	if len(l.held) == 0 {
		return ""
	}
	return "; standard error ends " + strconv.QuoteToASCII(string(l.held))
}

// runDescribe runs a binary in describe mode and gives its standard output. The binary gets none of the author's
// environment but PATH and the temporary folders, and an empty home, which is also its working folder. Its process
// group is killed at the deadline, and it is killed when it writes more than a description may hold. This bounds a run;
// it is not a sandbox, and pack runs only binaries the author built.
func runDescribe(ctx context.Context, binary string, deadline time.Duration) ([]byte, error) {
	home, err := os.MkdirTemp("", "ov-describe-*")
	if err != nil {
		return nil, err
	}
	out, err := describeIn(ctx, home, binary, deadline)
	if err = errors.Join(err, os.RemoveAll(home)); err != nil {
		return nil, err
	}
	return out, nil
}

func describeIn(ctx context.Context, home, binary string, deadline time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = home
	cmd.Env = []string{describeEnvironment + "=1", "HOME=" + home, "USERPROFILE=" + home}
	for _, name := range []string{"PATH", "TMPDIR", "TMP", "TEMP", "SystemRoot"} {
		if value, set := os.LookupEnv(name); set {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	stdout := &capped{limit: contract.MaxDescribeBytes, stop: cancel}
	cmd.Stdout = stdout
	stderr := &lastBytes{held: nil, limit: stderrTail}
	cmd.Stderr = stderr
	cmd.WaitDelay = pipeDeadline
	err := runIsolated(cmd)
	switch {
	case stdout.exceeded:
		return nil, errors.New("pack: the binary wrote more than a description holds")
	case ctx.Err() != nil:
		return nil, fmt.Errorf("pack: the binary did not describe itself in %s", deadline)
	case errors.Is(err, exec.ErrWaitDelay):
		return nil, errors.New("pack: the binary left its output open")
	case err != nil:
		return nil, fmt.Errorf("pack: the binary could not describe itself: %w%s", err, stderr.said())
	}
	return stdout.held.Bytes(), nil
}

// runIsolated is cmd.Run with the process isolated, and whatever it started killed once it has ended.
func runIsolated(cmd *exec.Cmd) error {
	started, kill := isolate(cmd)
	defer kill()
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := started(); err != nil {
		kill()
		return errors.Join(err, cmd.Process.Kill(), cmd.Wait())
	}
	return cmd.Wait()
}
