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

	"github.com/omniviewdev/plugin-sdk/internal/childproc"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

const (
	// describeDeadline is how long a binary has to describe itself before its process group is killed.
	describeDeadline = 10 * time.Second
	// pipeDeadline is how long the output may stay open after the binary has ended.
	pipeDeadline = time.Second

	// describeEnvironment asks a binary to describe itself; it is sdk.DescribeEnvironment.
	describeEnvironment = "OMNIVIEW_DESCRIBE"
	// describeActionsEnvironment asks an SDK that knows it for the declared actions too.
	describeActionsEnvironment = "OMNIVIEW_DESCRIBE_ACTIONS"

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

// said is the end of what the binary wrote to standard error, quoted so that it cannot drive a terminal.
func said(stderr *childproc.Tail) string {
	if len(stderr.Bytes()) == 0 {
		return ""
	}
	return "; standard error ends " + strconv.QuoteToASCII(string(stderr.Bytes()))
}

// UnfinishedError is a run of a program that did not end as a run does: out of time, or with no end of output. It says
// nothing of what the program would have answered.
type UnfinishedError struct{ Why string }

func (e *UnfinishedError) Error() string { return "pack: " + e.Why }

// DescribedActions runs a binary that the author built in describe mode and gives the declared actions of its
// connections. It says false for a binary of an SDK that does not list them.
func DescribedActions(ctx context.Context, binary string) ([]contract.DescribedAction, bool, error) {
	out, err := runDescribe(ctx, binary, describeDeadline, describeActionsEnvironment+"=1")
	if err != nil {
		return nil, false, err
	}
	described, err := contract.ParseDescribe(out)
	if err != nil || described.Actions == nil {
		return nil, false, err
	}
	return *described.Actions, true, nil
}

// runDescribe runs a binary in describe mode and gives its standard output. The binary gets none of the author's
// environment but PATH and the temporary folders, and an empty home, which is also its working folder. Its process
// group is killed at the deadline, and it is killed when it writes more than a description may hold. This bounds a run;
// it is not a sandbox, and pack runs only binaries the author built.
func runDescribe(ctx context.Context, binary string, deadline time.Duration, asks ...string) ([]byte, error) {
	home, err := os.MkdirTemp("", "ov-describe-*")
	if err != nil {
		return nil, err
	}
	out, err := describeIn(ctx, home, binary, deadline, asks...)
	if err = errors.Join(err, os.RemoveAll(home)); err != nil {
		return nil, err
	}
	return out, nil
}

func describeIn(ctx context.Context, home, binary string, deadline time.Duration, asks ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = home
	cmd.Env = append([]string{describeEnvironment + "=1", "HOME=" + home, "USERPROFILE=" + home}, asks...)
	for _, name := range []string{"PATH", "TMPDIR", "TMP", "TEMP", "SystemRoot"} {
		if value, set := os.LookupEnv(name); set {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	stdout := &capped{limit: contract.MaxDescribeBytes, stop: cancel}
	cmd.Stdout = stdout
	stderr := &childproc.Tail{Limit: stderrTail}
	cmd.Stderr = stderr
	cmd.WaitDelay = pipeDeadline
	err := childproc.Run(cmd)
	switch {
	case stdout.exceeded:
		return nil, &UnfinishedError{Why: "the binary wrote more than a description holds"}
	case ctx.Err() != nil:
		return nil, &UnfinishedError{Why: "the binary did not describe itself in " + deadline.String()}
	case errors.Is(err, exec.ErrWaitDelay):
		return nil, &UnfinishedError{Why: "the binary left its output open"}
	case err != nil:
		return nil, fmt.Errorf("pack: the binary could not describe itself: %w%s", err, said(stderr))
	}
	return stdout.held.Bytes(), nil
}
