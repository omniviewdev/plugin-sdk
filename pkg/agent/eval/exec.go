package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
)

// ExecRunner runs a local command once per request: the request as one JSON
// object on its standard input, the answer as text on its standard output.
// The command is run directly, never through a shell, with the environment of
// this process and no variable added. Its standard error is discarded.
type ExecRunner struct {
	// Program is the command to run.
	Program string
	// Args are its arguments.
	Args []string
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
	out := &boundedWriter{limit: MaxAnswerBytes, cancel: cancel}
	// Env is left nil: the command gets the environment of this process, as it is. Stderr is left nil: it is
	// discarded.
	cmd := exec.CommandContext(runCtx, r.Program, r.Args...) //nolint:gosec // The author names this command.
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stdout = out
	runErr := cmd.Run()
	if out.exceeded {
		return "", ErrAnswerTooLarge
	}
	if runErr == nil {
		return out.buf.String(), nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	var exit *exec.ExitError
	if errors.As(runErr, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return "", &runnerError{text: fmt.Sprintf("the runner exited with status %d", code)}
		}
		return "", &runnerError{text: "the runner was stopped by a signal"}
	}
	return "", &runnerError{text: "the runner could not be started"}
}
