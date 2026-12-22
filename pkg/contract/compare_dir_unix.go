//go:build unix

package contract

import "syscall"

// nonBlock keeps the open of a pipe from waiting for a writer.
const nonBlock = syscall.O_NONBLOCK
