package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sync/atomic"
	"time"
)

// pipeGrace is how long ExecRunner waits, once its command has gone, for a descendant that still holds the
// standard output. It is not a bound on the command: see ExecRunner.Timeout.
const pipeGrace = 2 * time.Second

// ExecRunner runs a local command once per request: the request as one JSON
// object on its standard input, the answer as text on its standard output.
// The command is run directly, never through a shell, with the environment of
// this process and no variable added. Its standard error is discarded.
//
// The command runs in a process group of its own, so that an interrupt of this
// process, which a terminal sends to its own group, does not reach it first,
// and so that stopping it stops every descendant: on cancel and on a time
// bound the whole group is killed (a job object on Windows). A descendant that
// outlives the command and holds the standard output does not hold the call:
// it is stopped once the command has gone.
type ExecRunner struct {
	// Program is the command to run.
	Program string
	// Args are its arguments.
	Args []string
	// Timeout bounds one call, from start to end. Zero means no bound.
	Timeout time.Duration

	// Seams for tests: afterStart is called once the command runs, afterFunc arms the time bound in place of
	// time.AfterFunc, and waitDelay replaces pipeGrace.
	afterStart func()
	afterFunc  func(d time.Duration, f func()) (stop func())
	waitDelay  time.Duration
}

// EncodeRequest returns the bytes a runner reads on its standard input: the
// request as one JSON object and a newline.
func EncodeRequest(req Request) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(req); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// runnerError is a failure of the runner command. Its text is a fixed sentence.
type runnerError struct{ text string }

func (e *runnerError) Error() string { return e.text }

func (e *runnerError) Is(target error) bool { return target == ErrRunnerFailed }

// boundedWriter keeps at most limit bytes. A write past the bound stops the
// command through cancel and is refused.
type boundedWriter struct {
	buf      bytes.Buffer
	limit    int
	cancel   context.CancelFunc
	exceeded bool
}

var errBound = errors.New("the output is above its bound")

func (w *boundedWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.limit {
		w.exceeded = true
		w.cancel()
		return 0, errBound
	}
	return w.buf.Write(p)
}

// Run runs the command for req and returns its standard output. A failure
// names the exit status at most: no byte the command wrote is in it.
func (r ExecRunner) Run(ctx context.Context, req Request) (string, error) {
	payload, err := EncodeRequest(req)
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var timedOut atomic.Bool
	if r.Timeout > 0 {
		stop := r.arm(func() {
			timedOut.Store(true)
			cancel()
		})
		defer stop()
	}
	out := &boundedWriter{limit: MaxAnswerBytes, cancel: cancel}
	// Env is left nil: the command gets the environment of this process, as it is. Stderr is left nil: it is
	// discarded.
	cmd := exec.CommandContext(runCtx, r.Program, r.Args...) //nolint:gosec // The author names this command.
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stdout = out
	cmd.WaitDelay = pipeGrace
	if r.waitDelay > 0 {
		cmd.WaitDelay = r.waitDelay
	}
	group := newProcessGroup(cmd)
	if startErr := cmd.Start(); startErr != nil {
		return "", &runnerError{text: "the runner could not be started"}
	}
	defer group.close()
	if groupErr := group.started(); groupErr != nil {
		_ = group.kill()
		_ = cmd.Wait()
		return "", &runnerError{text: "the runner could not be started"}
	}
	if r.afterStart != nil {
		r.afterStart()
	}
	runErr := cmd.Wait()
	if errors.Is(runErr, exec.ErrWaitDelay) {
		// The command ended well and a descendant kept the standard output: what the command wrote is all there
		// is, and the descendant is stopped.
		_ = group.kill()
		runErr = nil
	}
	switch {
	case out.exceeded:
		return "", ErrAnswerTooLarge
	case timedOut.Load():
		return "", &runnerError{text: "the runner did not finish within its time bound"}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if runErr == nil {
		return out.buf.String(), nil
	}
	var exit *exec.ExitError
	if errors.As(runErr, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return "", &runnerError{text: fmt.Sprintf("the runner exited with status %d", code)}
		}
		return "", &runnerError{text: "the runner was stopped by a signal"}
	}
	return "", &runnerError{text: "the runner failed"}
}

// arm starts the time bound: fire runs once Timeout has passed. It returns the function that disarms it.
func (r ExecRunner) arm(fire func()) func() {
	if r.afterFunc != nil {
		return r.afterFunc(r.Timeout, fire)
	}
	timer := time.AfterFunc(r.Timeout, fire)
	return func() { timer.Stop() }
}
