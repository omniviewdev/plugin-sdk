// Package childproc runs the programs that ov starts, so that nothing they start outlives the run.
package childproc

import (
	"errors"
	"os/exec"
)

// Run is cmd.Run with the process isolated (see [Isolate]), and whatever it started killed once it has ended. cmd is
// made with exec.CommandContext.
func Run(cmd *exec.Cmd) error {
	started, kill := Isolate(cmd)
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

// Tail keeps the last Limit bytes written to it.
type Tail struct {
	held  []byte
	Limit int
}

func (t *Tail) Write(p []byte) (int, error) {
	t.held = append(t.held, p[max(0, len(p)-t.Limit):]...)
	t.held = t.held[max(0, len(t.held)-t.Limit):]
	return len(p), nil
}

// Bytes is what is held.
func (t *Tail) Bytes() []byte { return t.held }
