//go:build !unix

package pack

import "os/exec"

// isolate leaves the command as it is: the context kills its process, and the pipe deadline closes what a child of it
// holds open.
func isolate(*exec.Cmd) func() { return func() {} }
