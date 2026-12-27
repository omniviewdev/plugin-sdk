package plugincheck

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/childproc"
)

const (
	// defaultTimeout is how long one program has, such as a build or the tests of the plugin.
	defaultTimeout = 10 * time.Minute
	// pipeWait is how long the output of a program may stay open after it has ended.
	pipeWait = time.Second
	// maxOutput bounds what one program may write to each stream; one that writes more is ended.
	maxOutput = 16 << 20
	// shownLines is how much of a failed program's output is shown when no line of it is understood.
	shownLines = 20
)

// escapes are the control sequences that a program writes to colour its output.
var escapes = regexp.MustCompile("\x1b(\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(\x07|\x1b\\\\)?)")

// result is how a program ended and what it wrote.
type result struct {
	stdout, stderr string
	// missing is a program that was not found, unstarted one that could not be started, timedOut and flooded one that
	// was ended.
	missing, unstarted, timedOut, flooded bool
	err                                   error
}

func (r result) ok() bool { return r.err == nil && !r.missing && !r.timedOut && !r.flooded }

// could is why the program could not do its work, or empty when its answer can be read.
func (r result) could(name string, timeout time.Duration) string {
	switch {
	case r.missing:
		return name + " was not found"
	case r.timedOut:
		return name + " did not end within " + timeout.String()
	case r.flooded:
		return name + " wrote more than a check reads"
	case r.unstarted:
		return name + " could not be started: " + reason(r.err)
	}
	return ""
}

// both is the whole output, standard output first.
func (r result) both() string { return r.stdout + "\n" + r.stderr }

// tail is the last lines that the program wrote, for a failure that no line of explains.
func (r result) tail() string {
	lines := strings.Split(strings.TrimSpace(escapes.ReplaceAllString(r.both(), "")), "\n")
	lines = lines[max(0, len(lines)-shownLines):]
	return strings.Join(lines, "\n")
}

// limited keeps what is written to it up to maxOutput and ends the program that writes more.
type limited struct {
	held    bytes.Buffer
	stop    context.CancelFunc
	flooded bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.held.Len()+len(p) > maxOutput {
		l.flooded = true
		l.stop()
		return 0, errors.New("plugincheck: too much output")
	}
	return l.held.Write(p)
}

// shown writes one stream of a program for a person, a line at a time and unable to drive a terminal or a runner. The
// streams of the programs that run at once share a lock, so that their lines are not mixed.
type shown struct {
	mu   *sync.Mutex
	to   io.Writer
	rest []byte
}

func (s *shown) Write(p []byte) (int, error) {
	s.rest = append(s.rest, p...)
	for {
		i := bytes.IndexByte(s.rest, '\n')
		if i < 0 {
			return len(p), nil
		}
		s.line(s.rest[:i])
		s.rest = s.rest[i+1:]
	}
}

// flush writes what did not end with a line break.
func (s *shown) flush() {
	if len(s.rest) > 0 {
		s.line(s.rest)
		s.rest = nil
	}
}

func (s *shown) line(text []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = io.WriteString(s.to, clean(string(text))+"\n")
}

// run runs a program in dir and whatever it starts ends with it: at its end, at the timeout and when ctx is done.
func (c *checker) run(ctx context.Context, dir string, env []string, name string, args ...string) result {
	path, err := exec.LookPath(name)
	if err != nil {
		return result{missing: true, err: err}
	}
	ctx, cancel := context.WithTimeout(ctx, c.opts.timeout())
	defer cancel()
	stdout, stderr := &limited{stop: cancel}, &limited{stop: cancel}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, append(os.Environ(), env...), pipeWait
	cmd.Stdout, cmd.Stderr = io.Writer(stdout), io.Writer(stderr)
	if c.opts.Output != nil {
		out, errs := &shown{mu: &c.output, to: c.opts.Output}, &shown{mu: &c.output, to: c.opts.Output}
		cmd.Stdout, cmd.Stderr = io.MultiWriter(stdout, out), io.MultiWriter(stderr, errs)
		defer out.flush()
		defer errs.flush()
	}
	err = childproc.Run(cmd)
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		err = nil
	}
	var ended *exec.ExitError
	return result{
		stdout: stdout.held.String(), stderr: stderr.held.String(), err: err,
		unstarted: err != nil && !errors.As(err, &ended) && ctx.Err() == nil,
		timedOut:  errors.Is(ctx.Err(), context.DeadlineExceeded),
		flooded:   stdout.flooded || stderr.flooded,
	}
}
