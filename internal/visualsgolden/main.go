// Command visualsgolden writes the golden files of pkg/visuals/testdata: what
// the host's validator does with each rule (refusals.golden), graph section
// (graph.golden), pack and declaration (pack.golden) of the corpus in
// host_test.go.txt. A golden is the host's answer, so it is only ever written by
// the host's code, at the commit named by hostCommit. Run it from the module
// root:
//
//	git -C <omniview> worktree add --detach /tmp/omniview-golden <hostCommit>
//	go run ./internal/visualsgolden -host /tmp/omniview-golden
//	git -C <omniview> worktree remove /tmp/omniview-golden
//
// It adds the corpus to the host's package derived as a test, runs that test and
// removes it again. It refuses when the host already has a file of that name.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	_ "embed"
)

// hostCommit is the omniview commit whose validator the goldens record: the
// last one before the rule language moved to the SDK.
const hostCommit = "535b0100aa3ac4199d0cd2cc8ea809676ece10cf"

const goldenDir = "pkg/visuals/testdata"

// ownerOnly is the mode of the test file the host runs.
const ownerOnly = 0o600

//go:embed host_test.go.txt
var corpus []byte

func main() {
	host := flag.String("host", "", "an omniview checkout at the commit the golden records")
	flag.Parse()
	if err := generate(context.Background(), *host); err != nil {
		fmt.Fprintln(os.Stderr, "visualsgolden:", err)
		os.Exit(1)
	}
}

func generate(ctx context.Context, host string) error {
	if host == "" {
		return errors.New("-host is required")
	}
	head, err := exec.CommandContext(ctx, "git", "-C", host, "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("reading the commit of %s: %w", host, err)
	}
	if got := strings.TrimSpace(string(head)); got != hostCommit {
		return fmt.Errorf("%s is at %s, the golden records %s", host, got, hostCommit)
	}
	out, err := filepath.Abs(goldenDir)
	if err != nil {
		return err
	}
	test := filepath.Join(host, "backend", "pkg", "derived", "zz_visuals_golden_test.go")
	return withNewFile(test, corpus, func() error {
		run := exec.CommandContext(ctx, "go", "test", "-run", "^TestWriteVisualsGolden$", "-count=1",
			"./backend/pkg/derived")
		run.Dir = host
		run.Env = append(os.Environ(), "GOWORK=off", "VISUALS_GOLDEN="+out)
		run.Stdout, run.Stderr = os.Stdout, os.Stderr
		return run.Run()
	})
}

// withNewFile runs use while a file of content is at name. It creates the file,
// so it never writes over one, and removes only the file it created.
func withNewFile(name string, content []byte, use func() error) (err error) {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, ownerOnly)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(name)) }()
	_, err = file.Write(content)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return use()
}
