//go:build unix

package pack

import "syscall"

// openFlags makes an open return at once for a pipe or a device swapped in for a file.
const openFlags = syscall.O_NONBLOCK
