package release

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/childproc"
	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
)

// wireJSONConfig is the buf configuration of the breaking check: the WIRE_JSON rule set, since several services carry
// JSON. It is given inline so that the check does not depend on a buf.yaml setting that a lint run would also read.
const wireJSONConfig = `{"version":"v1","breaking":{"use":["WIRE_JSON"]}}`

// modulePath is the module whose API apidiff compares.
const modulePath = "github.com/omniviewdev/plugin-sdk"

const (
	// pipeDeadline is how long the output of a program may stay open after it has ended.
	pipeDeadline = 5 * time.Second
	// maxOutputTail bounds what a failed command adds to the error: the end of its output.
	maxOutputTail = 2048
	// maxLintOutput bounds the lint findings that are read from buf: the tree has a few hundred.
	maxLintOutput = 16 << 20
	// maxNewFindings is how many new lint findings the report lists.
	maxNewFindings = 20
	// maxArchiveBytes and maxArchiveFiles bound the previous tag as it is unpacked for apidiff.
	maxArchiveBytes = 512 << 20
	maxArchiveFiles = 100000
	exportFile      = "apidiff.export"
	// scanStart and scanMax bound a line of lint output.
	scanStart = 64 << 10
	scanMax   = 1 << 20
	// folderMode and fileMode are the modes of what is unpacked for apidiff.
	folderMode = 0o750
	fileMode   = 0o600
)

// ProtoTools are the parts of the proto check that run other programs.
type ProtoTools struct {
	// Run runs a command in dir with its output on stdout; a non-zero exit is an error.
	Run func(ctx context.Context, dir string, stdout io.Writer, name string, args ...string) error
	// Found is whether a program is installed.
	Found func(name string) bool
	// Archive unpacks the tree of a tag into a new temporary folder, read-only for the repository, and returns it with
	// the function that removes it.
	Archive func(ctx context.Context, dir, tag string) (string, func(), error)
	// ContractCheck is the contract rules, as for a release.
	ContractCheck func(ctx context.Context, dir, previous string) error
}

// ProtoOptions is one run of the proto check.
type ProtoOptions struct {
	// Dir is the root of the repository.
	Dir string
	// Previous names the tag to compare with; empty is the one git describe finds.
	Previous string
	// Stdout receives the report.
	Stdout io.Writer
}

// ProtoCheck is the hand-run check of what a release would break: buf lint, for findings that the previous tag did not
// have; buf breaking against the previous tag with the WIRE_JSON rule set; the contract rules (the committed snapshots
// and the change control) against the same tag; and apidiff. It runs every step, whatever an earlier one said, and
// fails when any step fails: a tool that is not installed or does not run is a failure, never a skipped step. What
// apidiff reports (the incompatible changes of the Go API) is information and does not fail the check; apidiff not
// running does. It changes nothing: every step reads, and the previous tag is unpacked in a temporary folder that is
// removed.
func ProtoCheck(ctx context.Context, opts ProtoOptions, tools ProtoTools) error {
	previous, err := previousForCheck(ctx, opts)
	if err != nil {
		return err
	}
	out := opts.Stdout
	if out == nil {
		out = io.Discard
	}
	_, _ = fmt.Fprintf(out, "proto check against the previous tag %s\n", previous)

	var failed []string
	step := func(name string, run func(io.Writer) error) {
		_, _ = fmt.Fprintf(out, "\n== %s\n", name)
		if stepErr := run(out); stepErr != nil {
			_, _ = fmt.Fprintf(out, "FAILED: %v\n", stepErr)
			failed = append(failed, name)
			return
		}
		_, _ = fmt.Fprintf(out, "ok\n")
	}
	step("buf lint", func(w io.Writer) error { return lintNoNewFindings(ctx, opts.Dir, previous, tools, w) })
	step("buf breaking (WIRE_JSON)", func(w io.Writer) error {
		if !tools.Found("buf") {
			return errBufMissing
		}
		return tools.Run(ctx, opts.Dir, w, "buf", "breaking", "--against", ".git#tag="+previous, "--config", wireJSONConfig)
	})
	step("contract rules", func(w io.Writer) error {
		before, readErr := contractgen.ReadBaseline(ctx, opts.Dir, previous)
		if readErr == nil && len(before) == 0 {
			_, _ = fmt.Fprintf(w, "the previous tag, %s, holds no contract snapshots: nothing to compare; "+
				"the first snapshot is the one this tree carries\n", previous)
		}
		return tools.ContractCheck(ctx, opts.Dir, previous)
	})
	step("apidiff", func(w io.Writer) error {
		return apiReport(ctx, opts.Dir, previous, tools, w)
	})
	if len(failed) > 0 {
		return fmt.Errorf("proto check failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

// errBufMissing is the failure of a check that needs buf where it is not installed.
var errBufMissing = errors.New("buf is not installed (https://buf.build/docs/installation)")

// finding is one finding of buf lint, as buf writes it with --error-format=json.
type finding struct {
	Path    string `json:"path"`
	Line    int    `json:"start_line"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

// key identifies a finding without its line, so that a finding that only moved is not a new one.
func (f finding) key() string { return f.Path + "|" + f.Type + "|" + f.Message }

// bufFindingsStatus is the exit status with which buf says that it ran and found problems (buf's documented exit code
// for file annotations). Any other non-zero status is a buf that failed, and zero is a buf with nothing to say.
const bufFindingsStatus = 100

// exitStatus is the exit status of a command that ran and exited, and whether it is one.
func exitStatus(err error) (int, bool) {
	var exited interface{ ExitCode() int }
	if errors.As(err, &exited) {
		return exited.ExitCode(), true
	}
	return 0, false
}

// lintFindings runs buf lint with JSON output on an input ("" is the tree) and reads the findings. The answer is
// trusted only whole: buf exited 0 with no output (no findings) or exactly 100 with findings (every line one finding,
// the output within its limits, read to the end). Any other status, a line that is not a finding, an output that is cut
// short or too large, or a read that failed is a buf that did not give an answer, and is an error.
func lintFindings(ctx context.Context, dir, input string, tools ProtoTools) ([]finding, error) {
	if !tools.Found("buf") {
		return nil, errBufMissing
	}
	args := []string{"lint"}
	if input != "" {
		args = append(args, input)
	}
	args = append(args, "--error-format=json")
	var output bytes.Buffer
	limited := &limitedBuffer{buffer: &output, left: maxLintOutput}
	runErr := tools.Run(ctx, dir, limited, "buf", args...)
	if limited.exceeded {
		return nil, errors.New("buf lint wrote more than the limit")
	}
	status, exited := exitStatus(runErr)
	if runErr != nil && (!exited || status != bufFindingsStatus) {
		return nil, fmt.Errorf("buf lint did not give an answer: %w", runErr)
	}
	var findings []finding
	scanner := bufio.NewScanner(&output)
	scanner.Buffer(make([]byte, 0, scanStart), scanMax)
	for scanner.Scan() {
		var f finding
		if err := json.Unmarshal(scanner.Bytes(), &f); err != nil || f.Path == "" {
			return nil, errors.New("buf lint wrote something that is not a finding")
		}
		findings = append(findings, f)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("buf lint output cannot be read: %w", err)
	}
	switch {
	case runErr == nil && len(findings) > 0:
		return nil, errors.New("buf lint exited 0 and wrote findings")
	case runErr != nil && len(findings) == 0:
		return nil, errors.New("buf lint exited with findings and wrote none")
	}
	return findings, nil
}

// limitedBuffer keeps what is written up to a bound and says that it was too much after.
type limitedBuffer struct {
	buffer   *bytes.Buffer
	left     int
	exceeded bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.left {
		b.exceeded = true
		return 0, errors.New("the output is larger than the limit")
	}
	b.left -= len(p)
	return b.buffer.Write(p)
}

// lintNoNewFindings fails when the tree has a lint finding that the previous tag did not have. The tree carries a
// backlog of findings, so lint cannot be a gate on its own; it can be a gate on what a release adds.
func lintNoNewFindings(ctx context.Context, dir, previous string, tools ProtoTools, out io.Writer) error {
	now, err := lintFindings(ctx, dir, "", tools)
	if err != nil {
		return err
	}
	before, err := lintFindings(ctx, dir, ".git#tag="+previous, tools)
	if err != nil {
		return fmt.Errorf("the lint of %s: %w", previous, err)
	}
	had := map[string]int{}
	for _, f := range before {
		had[f.key()]++
	}
	var added []finding
	for _, f := range now {
		if had[f.key()] > 0 {
			had[f.key()]--
			continue
		}
		added = append(added, f)
	}
	_, _ = fmt.Fprintf(out, "%d findings now, %d at %s, %d new\n", len(now), len(before), previous, len(added))
	for _, f := range added[:min(len(added), maxNewFindings)] {
		_, _ = fmt.Fprintf(out, "  new: %s:%d %s: %s\n", f.Path, f.Line, f.Type, f.Message)
	}
	if len(added) > 0 {
		return fmt.Errorf("%d new lint findings since %s", len(added), previous)
	}
	return nil
}

// apiReport is apidiff over the module: the export data of the previous tag, unpacked in a temporary folder, against
// the tree. Only the incompatible changes are shown, and they are information. That apidiff cannot be run is an error.
func apiReport(ctx context.Context, dir, previous string, tools ProtoTools, out io.Writer) error {
	if !tools.Found("apidiff") {
		return errors.New("apidiff is not installed (go install golang.org/x/exp/cmd/apidiff@latest)")
	}
	old, cleanup, err := tools.Archive(ctx, dir, previous)
	if err != nil {
		return err
	}
	defer cleanup()
	export := filepath.Join(old, exportFile)
	if err = tools.Run(ctx, old, io.Discard, "apidiff", "-m", "-w", export, modulePath); err != nil {
		return fmt.Errorf("the API of %s cannot be read: %w", previous, err)
	}
	var report bytes.Buffer
	into := &limitedBuffer{buffer: &report, left: maxLintOutput}
	runErr := tools.Run(ctx, dir, into, "apidiff", "-incompatible", "-m", export, modulePath)
	for _, line := range strings.Split(strings.TrimRight(report.String(), "\n"), "\n") {
		if line != "" && !strings.HasPrefix(line, "Ignoring internal package ") { // apidiff says it for each one
			_, _ = fmt.Fprintln(out, line)
		}
	}
	return runErr
}

// previousForCheck is the previous tag of the check: the one named, or the one git describe finds, as a release tag.
func previousForCheck(ctx context.Context, opts ProtoOptions) (string, error) {
	previous := opts.Previous
	if previous == "" {
		found, err := git(ctx, opts.Dir, "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*.[0-9]*.[0-9]*")
		if err != nil {
			return "", refuse(ReasonNoPrevious, "no release tag is reachable from HEAD; name one with --previous")
		}
		previous = highestAt(ctx, opts.Dir, found)
	}
	if _, ok := parseVersion(previous); !ok || !strings.HasPrefix(previous, "v") {
		return "", refuse(ReasonNoPrevious, "%q is not a release tag", previous)
	}
	if _, err := git(ctx, opts.Dir, "rev-parse", "--verify", "--quiet", "refs/tags/"+previous+"^{commit}"); err != nil {
		return "", refuse(ReasonNoPrevious, "%q is not a tag of this repository", previous)
	}
	return previous, nil
}

const protoUsage = `usage: hack/proto-check.sh [--previous <tag>]

Runs buf lint (no new finding since the previous tag), buf breaking (WIRE_JSON) against the previous tag, the contract
rules against the same tag, and apidiff as a report. Changes nothing.`

// ProtoMain is the command line of hack/proto-check.sh. It returns the exit code: 0 when the check passes, 1 when a
// step fails, 2 for arguments that are not a command.
func ProtoMain(ctx context.Context, args []string, tools ProtoTools, stdout, stderr io.Writer) int {
	set := flag.NewFlagSet("proto-check", flag.ContinueOnError)
	set.SetOutput(io.Discard)
	var opts ProtoOptions
	set.StringVar(&opts.Previous, "previous", "", "")
	if err := set.Parse(args); err != nil || set.NArg() != 0 {
		if err == nil {
			err = errors.New("no arguments are taken but the flags")
		}
		_, _ = fmt.Fprintf(stderr, "proto-check: %v\n%s\n", err, protoUsage)
		return exitUsage
	}
	root, err := repositoryRoot(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailed
	}
	opts.Dir = root
	opts.Stdout = stdout
	if err = ProtoCheck(ctx, opts, tools); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailed
	}
	return 0
}

// DefaultProtoTools run the real programs.
func DefaultProtoTools() ProtoTools {
	return ProtoTools{
		Run:           runCommand,
		Found:         func(name string) bool { _, err := exec.LookPath(name); return err == nil },
		Archive:       archiveTag,
		ContractCheck: goTestCheck,
	}
}

// contractArgs is the go test command of the contract rules: the whole of internal/contractgen, so that the committed
// files are a fresh generation and the change control passes, whatever the baseline. With a baseline the tests compare
// the tree with it and require it. Without one (a tag from before the snapshots) -against is given empty and
// explicitly: left out, it would default to origin/main, which is not the previous tag.
func contractArgs(previous string, hasBaseline bool) []string {
	if hasBaseline {
		return []string{"test", "./internal/contractgen", "-count=1", "-against=" + previous, "-against-required"}
	}
	return []string{"test", "./internal/contractgen", "-count=1", "-against="}
}

// goTestCheck runs the contract rules of the tree against the snapshots of the previous tag. A tag whose snapshots
// cannot be read is a failure; a tag that holds none (from before the snapshots) has nothing to compare with.
func goTestCheck(ctx context.Context, dir, previous string) error {
	baseline, err := contractgen.ReadBaseline(ctx, dir, previous)
	if err != nil {
		return fmt.Errorf("the snapshots of %s cannot be read: %w", previous, err)
	}
	args := contractArgs(previous, len(baseline) > 0)
	var output bytes.Buffer
	if err = runCommand(ctx, dir, &output, "go", args...); err == nil {
		return nil
	}
	tail := output.Bytes()
	if len(tail) > maxOutputTail {
		tail = tail[len(tail)-maxOutputTail:]
	}
	return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(tail)))
}

// runCommand runs a program with a fixed argument list, no shell, in dir. GOWORK is off, as the module is built. The
// callers name the program and build the arguments from a tag that was checked as a release tag.
func runCommand(ctx context.Context, dir string, stdout io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = environment("GOWORK=off")
	cmd.Stdout, cmd.Stderr = stdout, stdout
	// A deadline ends the program and whatever it started, and a child that holds the output open is not waited for.
	cmd.WaitDelay = pipeDeadline
	return childproc.Run(cmd)
}

// archiveTag unpacks the tree of a tag (git archive) into a new temporary folder. Only regular files and folders are
// written, through a root so that no name leaves the folder, and the size and the count are bounded.
func archiveTag(ctx context.Context, dir, tag string) (string, func(), error) {
	tmp, err := os.MkdirTemp("", "plugin-sdk-apidiff-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	// The tag is checked as a release tag by the caller; no shell reads it.
	args := []string{"-C", dir, "archive", "--format=tar", "refs/tags/" + tag}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = environment()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if err = cmd.Start(); err != nil {
		cleanup()
		return "", nil, err
	}
	extractErr := unpack(tar.NewReader(stdout), tmp)
	_, _ = io.Copy(io.Discard, stdout)
	if waitErr := cmd.Wait(); extractErr == nil {
		extractErr = waitErr
	}
	if extractErr != nil {
		cleanup()
		return "", nil, fmt.Errorf("the tree of %s cannot be unpacked: %w", tag, extractErr)
	}
	return tmp, cleanup, nil
}

func unpack(reader *tar.Reader, into string) error {
	root, err := os.OpenRoot(into)
	if err != nil {
		return err
	}
	defer root.Close()
	var total int64
	for files := 0; ; files++ {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			return nil
		}
		if nextErr != nil {
			return nextErr
		}
		name := path.Clean(header.Name)
		if files >= maxArchiveFiles || total+header.Size > maxArchiveBytes {
			return errors.New("the tree is larger than the limit")
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err = root.MkdirAll(name, folderMode); err != nil {
				return err
			}
		case tar.TypeReg:
			total += header.Size
			if err = writeEntry(root, name, reader, header.Size); err != nil {
				return err
			}
		default: // A link or a device is not part of the module's source.
		}
	}
}

func writeEntry(root *os.Root, name string, reader io.Reader, size int64) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, folderMode); err != nil {
			return err
		}
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}
	_, copyErr := io.CopyN(file, reader, size)
	if closeErr := file.Close(); copyErr == nil {
		copyErr = closeErr
	}
	return copyErr
}
