// Command release is hack/release.sh and hack/proto-check.sh: the hand-run checks that stand between a version and a
// tag. See package internal/release and docs/releasing.md. Run by a person, never by a workflow.
//
//	go run ./hack/release <version> [flags]     the release check (hack/release.sh)
//	go run ./hack/release proto-check [flags]   the proto and contract check (hack/proto-check.sh)
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/omniviewdev/plugin-sdk/internal/release"
)

func main() { os.Exit(run()) }

func run() int {
	// What the release runs is in a session of its own: it ends when the release is told to, a closed terminal included.
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "proto-check" {
		return release.ProtoMain(ctx, args[1:], release.DefaultProtoTools(), os.Stdout, os.Stderr)
	}
	return release.Main(ctx, args, release.DefaultProtoTools(), os.Stdout, os.Stderr)
}
