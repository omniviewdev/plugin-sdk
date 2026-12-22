//go:build !unix

package contract

// nonBlock is nothing where a file cannot be a pipe that blocks the open.
const nonBlock = 0
