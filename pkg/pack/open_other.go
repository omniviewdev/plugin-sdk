//go:build !unix

package pack

// openFlags is empty: these systems have no non-blocking open in package os.
const openFlags = 0
