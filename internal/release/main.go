package release

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The exit codes of both commands: 1 for a refusal or a failed step, 2 for arguments that are not a command.
const (
	exitFailed = 1
	exitUsage  = 2
)

const releaseUsage = `usage: hack/release.sh <version> [--previous <tag>] [--write] [--index-out <file>]
                       [--date YYYY-MM-DD] [--no-fetch]

Checks a release and prints what it would do. Nothing is changed unless --write (CHANGELOG.md, the package versions
of the templates and the files of the latest release in internal/compat/released) or --index-out is given.
It never commits, tags or pushes: it prints the annotated tag command.`

// Main is the command line of hack/release.sh: the version, then flags in any order. It returns the exit code: 0 when
// the release is clear, 1 when it was refused or could not be checked (the reason on stderr, nothing on stdout), 2 for
// arguments that are not a command.
func Main(ctx context.Context, args []string, tools ProtoTools, stdout, stderr io.Writer) int {
	set := flag.NewFlagSet("release", flag.ContinueOnError)
	set.SetOutput(io.Discard)
	var opts Options
	set.StringVar(&opts.Previous, "previous", "", "")
	set.BoolVar(&opts.Write, "write", false, "")
	set.StringVar(&opts.IndexOut, "index-out", "", "")
	set.StringVar(&opts.Date, "date", "", "")
	set.BoolVar(&opts.NoFetch, "no-fetch", false, "")

	// The version comes first or last: flags may stand on either side of it.
	var positional []string
	rest := args
	for len(rest) > 0 {
		if err := set.Parse(rest); err != nil {
			return usage(stderr, err)
		}
		if set.NArg() == 0 {
			break
		}
		positional = append(positional, set.Arg(0))
		rest = set.Args()[1:]
	}
	if len(positional) != 1 {
		return usage(stderr, errors.New("one version is needed"))
	}
	opts.Version = positional[0]
	if _, err := dateOf(opts.Date); err != nil {
		return usage(stderr, err)
	}

	root, err := repositoryRoot(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailed
	}
	opts.Dir = root
	if opts.IndexOut != "" { // A relative path is the caller's: it is taken from the current directory.
		if opts.IndexOut, err = filepath.Abs(opts.IndexOut); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return exitFailed
		}
	}
	var buffer strings.Builder
	opts.Stdout = &buffer
	if _, err = Run(ctx, opts, tools); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailed
	}
	_, _ = io.WriteString(stdout, buffer.String())
	return 0
}

func usage(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "release: %v\n%s\n", err, releaseUsage)
	return exitUsage
}

// repositoryRoot is the top of the git repository that the process is in.
func repositoryRoot(ctx context.Context) (string, error) {
	here, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("release: %w", err)
	}
	root, err := git(ctx, here, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("release: this is not a git repository: %w", err)
	}
	return root, nil
}
