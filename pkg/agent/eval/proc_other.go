//go:build !unix && !windows

package eval

import "os/exec"

// processGroup is only the command on a system that has neither process groups nor job objects in package
// os/exec: a cancel kills the command, and a descendant that holds the standard output is released by the wait
// delay, not stopped.
type processGroup struct{}

func newProcessGroup(*exec.Cmd) *processGroup { return &processGroup{} }

func (*processGroup) started() error { return nil }

func (*processGroup) kill() error { return nil }

func (*processGroup) close() {}
