// Command r2real is three real processes for one experiment: a backend over HTTP, a plugin served by sdk.Plugin.Serve,
// and a stand-in host that starts the plugin with go-plugin as Omniview does and saves each run before it sends it.
package main

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// pluginVersion is set by the linker: a plugin of version 2 reads the handles of 1, and 1 does not read those of 2.
var pluginVersion = "1" //nolint:gochecknoglobals // The linker sets it.

// lost names what this version of the plugin lost, set by the linker.
var lost string //nolint:gochecknoglobals // The linker sets it.

const (
	connectionID = "one"
	kindString   = "string"
	looking      = "looking" // A pause of the host: it looks, and has nothing to say yet.
	ownerOnly    = 0o600
	ownerFolder  = 0o700
)

func main() {
	if len(os.Args) == 1 { // go-plugin starts the binary without arguments.
		servePlugin()
		return
	}
	var err error
	switch os.Args[1] {
	case "backend":
		err = serveBackend(os.Args[2])
	case "host":
		err = serveHost(os.Args[2], os.Args[3], os.Args[4])
	case "store":
		err = benchStore(os.Args[2])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, os.Args[1]+":", err)
		os.Exit(1)
	}
}

// fault ends this process with SIGKILL, or stops it, at the point that the file in R2_FAULT names. It fires once.
func fault(point string) {
	path := os.Getenv("R2_FAULT")
	if path == "" {
		return
	}
	said, err := os.ReadFile(path) //nolint:gosec // The test names the file.
	if err != nil {
		return
	}
	switch string(said) {
	case "kill " + point:
		_ = os.Remove(path) //nolint:gosec // The test names the file.
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	case "stop " + point:
		_ = os.Remove(path) //nolint:gosec // The test names the file.
		_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
		time.Sleep(time.Millisecond)
	}
}
