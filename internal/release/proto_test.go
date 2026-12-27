package release_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/release"
)

// commands is a runner that records each command, answers buf lint with findings, and fails the commands it is told to.
type commands struct {
	ran      []string
	fail     map[string]error
	missing  map[string]bool // programs that are not installed
	lintNow  []string        // findings of buf lint on the tree, as buf writes them
	lintThen []string        // findings of buf lint on the previous tag
	archived []string
	// apidiffReport is what the comparison of apidiff writes.
	apidiffReport string
	// lintRaw is written after the findings of buf lint, as it is, and lintFlood writes without end.
	lintRaw   string
	lintFlood bool
	// lintExit is how buf lint ends: 0 as buf does (100 with findings, success without), a status to end with it, -1
	// for success whatever was written, -2 for a program that was killed.
	lintExit int
	// views is what npm view answers for a package, where it is not the answer of a day-old nightly.
	views map[string]string
}

// exitError is the error of a program that exited with a status.
type exitError int

func (e exitError) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitError) ExitCode() int { return int(e) }

// finding is a finding of buf lint as buf writes it with --error-format=json.
func finding(path, kind, message string, line int) string {
	return `{"path":"` + path + `","start_line":` + strconv.Itoa(line) +
		`,"type":"` + kind + `","message":"` + message + `"}`
}

// lint is buf lint: the findings of the tree, or of the previous tag, written as buf writes them, then whatever the
// test adds, and the end that the test chose.
func (c *commands) lint(stdout io.Writer, previous bool) error {
	findings := c.lintNow
	if previous {
		findings = c.lintThen
	}
	for _, f := range findings {
		_, _ = io.WriteString(stdout, f+"\n")
	}
	_, _ = io.WriteString(stdout, c.lintRaw)
	for c.lintFlood {
		if _, err := io.WriteString(stdout, strings.Repeat("x", 1<<20)); err != nil {
			return err
		}
	}
	switch {
	case c.lintExit == -1:
		return nil
	case c.lintExit == -2:
		return errors.New("signal: killed")
	case c.lintExit > 0:
		return exitError(c.lintExit)
	case len(findings) > 0 || c.lintRaw != "":
		return exitError(100) // buf exits with 100 when it has findings
	}
	return nil
}

func (c *commands) tools() release.ProtoTools {
	return release.ProtoTools{
		Run: func(_ context.Context, _ string, stdout io.Writer, name string, args ...string) error {
			line := name + " " + strings.Join(args, " ")
			c.ran = append(c.ran, line)
			for prefix, err := range c.fail {
				if strings.HasPrefix(line, prefix) {
					return err
				}
			}
			if strings.HasPrefix(line, "npm view ") {
				answer, set := c.views[args[1]]
				if !set {
					answer = view("0.36.0", nightly, time.Now().Add(-24*time.Hour), nightly, "0.36.0")
				}
				_, _ = io.WriteString(stdout, answer)
				return nil
			}
			if strings.HasPrefix(line, "buf lint") {
				return c.lint(stdout, strings.Contains(line, ".git#tag="))
			}
			if strings.HasPrefix(line, "apidiff -incompatible") {
				_, _ = io.WriteString(stdout, c.apidiffReport)
				return nil
			}
			_, _ = io.WriteString(stdout, "output of "+name+"\n")
			return nil
		},
		Found: func(name string) bool { return !c.missing[name] },
		Archive: func(_ context.Context, _, tag string) (string, func(), error) {
			c.archived = append(c.archived, tag)
			return "/fake/" + tag, func() {}, nil
		},
	}
}

const wireJSON = `{"version":"v1","breaking":{"use":["WIRE_JSON"]}}`

// The hand-run check is one command: buf lint (no finding that the previous tag lacks), buf breaking against the
// previous tag with the WIRE_JSON rule set, the contract rules against the same tag (the committed snapshots and the
// change control), and apidiff as a report on the unpacked previous tag. Every step runs, whatever an earlier one said,
// so one run shows everything that is wrong.
func TestTheProtoCheckRunsEveryStepAgainstThePreviousTag(t *testing.T) {
	f := newFixture(t)
	c := &commands{}
	rec := &recorder{}
	tools := c.tools()
	tools.ContractCheck = rec.tools().ContractCheck
	var out bytes.Buffer
	err := release.ProtoCheck(t.Context(), release.ProtoOptions{Dir: f.dir, Stdout: &out}, tools)
	require.NoError(t, err)

	require.Equal(t, []string{
		"buf lint --error-format=json",
		"buf lint .git#tag=v0.1.0 --error-format=json",
		"buf breaking --against .git#tag=v0.1.0 --config " + wireJSON,
		"apidiff -m -w /fake/v0.1.0/apidiff.export github.com/omniviewdev/plugin-sdk",
		"apidiff -incompatible -m /fake/v0.1.0/apidiff.export github.com/omniviewdev/plugin-sdk",
	}, c.ran)
	require.Equal(t, [][2]string{{f.dir, "v0.1.0"}}, rec.calls)
	require.Equal(t, []string{"v0.1.0"}, c.archived)
	text := out.String()
	for _, step := range []string{"buf lint", "buf breaking", "contract rules", "apidiff"} {
		require.Contains(t, text, step)
	}
	require.Contains(t, text, "previous tag v0.1.0")
}

// The previous tag is the one of the release script, and may be named; a name that is not a tag is not run.
func TestTheProtoCheckPreviousTag(t *testing.T) {
	f := newFixture(t)
	c := &commands{}
	tools := c.tools()
	tools.ContractCheck = (&recorder{}).tools().ContractCheck
	require.NoError(t, release.ProtoCheck(t.Context(), release.ProtoOptions{
		Dir: f.dir, Previous: "v0.1.0", Stdout: &bytes.Buffer{},
	}, tools))
	require.Contains(t, c.ran, "buf breaking --against .git#tag=v0.1.0 --config "+wireJSON)

	for _, bad := range []string{"v9.9.9", "main", "v0.1.0 --config x", "--against=x", "HEAD"} {
		c = &commands{}
		tools = c.tools()
		tools.ContractCheck = (&recorder{}).tools().ContractCheck
		options := release.ProtoOptions{Dir: f.dir, Previous: bad, Stdout: &bytes.Buffer{}}
		err := release.ProtoCheck(t.Context(), options, tools)
		require.Error(t, err, bad)
		require.Empty(t, c.ran, "no command runs against %q", bad)
	}
}

// The tree carries a backlog of lint findings, so lint gates only what a release adds: a finding that the previous tag
// did not have fails; one that only moved to another line, or that was fixed, does not; a buf that did not run is a
// failure and not a clean tree.
func TestTheProtoCheckLintGatesOnlyNewFindings(t *testing.T) {
	f := newFixture(t)
	old := finding("proto/a.proto", "SERVICE_SUFFIX", "Service name A should be suffixed.", 10)
	moved := finding("proto/a.proto", "SERVICE_SUFFIX", "Service name A should be suffixed.", 42)
	fresh := finding("proto/b.proto", "RPC_REQUEST_STANDARD_NAME", "RPC request type B should be named C.", 7)

	for name, tc := range map[string]struct {
		now, then []string
		fail      map[string]error
		wantErr   string
	}{
		"the same backlog":         {[]string{old}, []string{old}, nil, ""},
		"a finding that moved":     {[]string{moved}, []string{old}, nil, ""},
		"a finding that was fixed": {nil, []string{old}, nil, ""},
		"a new finding":            {[]string{old, fresh}, []string{old}, nil, "1 new lint findings"},
		"a second copy of one":     {[]string{old, old}, []string{old}, nil, "1 new lint findings"},
		"buf did not run":          {nil, nil, map[string]error{"buf lint": errors.New("no such file")}, "buf lint"},
	} {
		t.Run(name, func(t *testing.T) {
			c := &commands{lintNow: tc.now, lintThen: tc.then, fail: tc.fail}
			tools := c.tools()
			tools.ContractCheck = (&recorder{}).tools().ContractCheck
			var out bytes.Buffer
			err := release.ProtoCheck(t.Context(), release.ProtoOptions{Dir: f.dir, Stdout: &out}, tools)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), "buf lint")
			if tc.fail == nil {
				require.Contains(t, out.String(), tc.wantErr)
				require.Contains(t, out.String(), "  new: proto/")
			}
		})
	}
}

// The answer of buf lint is trusted only whole: exit 0 with nothing written, or exactly the findings status (100) with
// findings that are all there. A crash or another status after a finding, a line that is cut short or is not a
// finding, one that is too long to read, an output beyond the limit, a status 0 with findings and a findings status
// with none are each a buf that gave no answer, and fail the check: the findings that were read are not a result.
func TestTheProtoCheckLintIsTrustedOnlyWhole(t *testing.T) {
	f := newFixture(t)
	one := finding("proto/a.proto", "SERVICE_SUFFIX", "Service name A should be suffixed.", 10)
	whole := &commands{lintNow: []string{one}, lintThen: []string{one}}
	tools := whole.tools()
	tools.ContractCheck = (&recorder{}).tools().ContractCheck
	require.NoError(t, release.ProtoCheck(t.Context(), release.ProtoOptions{Dir: f.dir, Stdout: &bytes.Buffer{}}, tools),
		"the same findings, ended with the findings status, are a result")

	for name, c := range map[string]*commands{
		"a crash after one finding":      {lintNow: []string{one}, lintThen: []string{one}, lintExit: -2},
		"another status after a finding": {lintNow: []string{one}, lintThen: []string{one}, lintExit: 1},
		"success with findings":          {lintNow: []string{one}, lintThen: []string{one}, lintExit: -1},
		"the findings status with none":  {lintExit: 100},
		"a line cut short": {
			lintNow: []string{one}, lintThen: []string{one}, lintRaw: `{"path":"proto/b.proto","start_li`,
		},
		"a line that is not a finding": {lintNow: []string{one}, lintThen: []string{one}, lintRaw: "not json\n"},
		"a line too long to read": {
			lintNow: []string{one}, lintThen: []string{one}, lintRaw: `{"path":"` + strings.Repeat("a", 2<<20) + "\"}\n",
		},
		"output beyond the limit": {lintNow: []string{one}, lintThen: []string{one}, lintFlood: true},
	} {
		t.Run(name, func(t *testing.T) {
			broken := c.tools()
			broken.ContractCheck = (&recorder{}).tools().ContractCheck
			var out bytes.Buffer
			err := release.ProtoCheck(t.Context(), release.ProtoOptions{Dir: f.dir, Stdout: &out}, broken)
			require.Error(t, err)
			require.Contains(t, err.Error(), "buf lint")
		})
	}
}

// Every tool decides: buf lint, buf breaking, the contract rules, and apidiff, which is information in what it lists
// but a failure when it does not run. A program that is not installed fails its step and is never skipped; the other
// steps run whatever one of them said.
func TestTheProtoCheckFailuresAndTheReport(t *testing.T) {
	f := newFixture(t)
	for name, tc := range map[string]struct {
		fail     map[string]error
		missing  map[string]bool
		contract error
		wantFail string
	}{
		"breaking":         {map[string]error{"buf breaking": errors.New("x")}, nil, nil, "buf breaking"},
		"contract":         {nil, nil, errors.New("x"), "contract rules"},
		"apidiff fails":    {map[string]error{"apidiff": errors.New("x")}, nil, nil, "apidiff"},
		"no apidiff":       {nil, map[string]bool{"apidiff": true}, nil, "apidiff"},
		"no buf":           {nil, map[string]bool{"buf": true}, nil, "buf lint"},
		"no buf, breaking": {nil, map[string]bool{"buf": true}, nil, "buf breaking"},
	} {
		t.Run(name, func(t *testing.T) {
			c := &commands{fail: tc.fail, missing: tc.missing}
			rec := &recorder{err: tc.contract}
			tools := c.tools()
			tools.ContractCheck = rec.tools().ContractCheck
			var out bytes.Buffer
			err := release.ProtoCheck(t.Context(), release.ProtoOptions{Dir: f.dir, Stdout: &out}, tools)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.wantFail)
			require.Len(t, rec.calls, 1, "the contract rules run whatever an earlier step said")
			if tc.missing["buf"] {
				require.NotContains(t, strings.Join(c.ran, "\n"), "buf ", "a buf that is not there is not run")
				require.Contains(t, out.String(), "buf is not installed")
			}
			if tc.missing["apidiff"] {
				require.Contains(t, out.String(), "apidiff is not installed")
				require.Empty(t, c.archived, "the previous tag is not unpacked for a report that cannot be made")
			}
		})
	}

	// What apidiff lists is information: incompatible changes do not fail the check, and are in its report.
	c := &commands{apidiffReport: "- ./pkg/x.Y: removed\n"}
	tools := c.tools()
	tools.ContractCheck = (&recorder{}).tools().ContractCheck
	var out bytes.Buffer
	require.NoError(t, release.ProtoCheck(t.Context(), release.ProtoOptions{Dir: f.dir, Stdout: &out}, tools))
	require.Contains(t, out.String(), "- ./pkg/x.Y: removed")
}

// With a previous tag that holds no snapshot (v0.59.0 is one) the check still runs: buf breaks against the tag's
// protos, and the contract step says that the tag holds no snapshots, so there is nothing to compare and the first
// snapshot is the one this tree carries.
func TestTheProtoCheckAgainstATagWithNoSnapshots(t *testing.T) {
	f := newFixture(t)
	git(t, f.dir, "checkout", "-q", "--orphan", "old")
	git(t, f.dir, "rm", "-rq", "--cached", ".")
	write(t, f.dir, "README.md", "old\n")
	git(t, f.dir, "add", "README.md")
	git(t, f.dir, "commit", "-q", "-m", "before snapshots")
	git(t, f.dir, "tag", "-a", "v0.0.5", "-m", "v0.0.5")
	git(t, f.dir, "checkout", "-q", "-f", "main")

	c := &commands{}
	tools := c.tools()
	rec := &recorder{}
	tools.ContractCheck = rec.tools().ContractCheck
	var out bytes.Buffer
	options := release.ProtoOptions{Dir: f.dir, Previous: "v0.0.5", Stdout: &out}
	require.NoError(t, release.ProtoCheck(t.Context(), options, tools))
	require.Contains(t, out.String(), "the previous tag, v0.0.5, holds no contract snapshots: nothing to compare")
	require.Contains(t, c.ran, "buf breaking --against .git#tag=v0.0.5 --config "+wireJSON)
	require.Equal(t, [][2]string{{f.dir, "v0.0.5"}}, rec.calls)
}

// The command line of both programs: proto-check takes only --previous; usage mistakes exit 2, a failed step exits 1.
func TestTheProtoCheckCommandLine(t *testing.T) {
	f := newFixture(t)
	t.Chdir(f.dir)
	c := &commands{}
	tools := c.tools()
	rec := &recorder{}
	tools.ContractCheck = rec.tools().ContractCheck
	var stdout, stderr bytes.Buffer

	require.Equal(t, 2, release.ProtoMain(t.Context(), []string{"--nope"}, tools, &stdout, &stderr))
	require.Equal(t, 2, release.ProtoMain(t.Context(), []string{"extra"}, tools, &stdout, &stderr))
	require.Equal(t, 0, release.ProtoMain(t.Context(), nil, tools, &stdout, &stderr))
	require.Equal(t, 0, release.ProtoMain(t.Context(), []string{"--previous", "v0.1.0"}, tools, &stdout, &stderr))

	rec.err = errors.New("TestContractChanges failed")
	stderr.Reset()
	require.Equal(t, 1, release.ProtoMain(t.Context(), nil, tools, &stdout, &stderr))
	require.Contains(t, stderr.String(), "contract rules")
}
