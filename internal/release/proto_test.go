package release_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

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
}

// finding is a finding of buf lint as buf writes it with --error-format=json.
func finding(path, kind, message string, line int) string {
	return `{"path":"` + path + `","start_line":` + strconv.Itoa(line) +
		`,"type":"` + kind + `","message":"` + message + `"}`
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
			if strings.HasPrefix(line, "buf lint") {
				findings := c.lintNow
				if strings.Contains(line, ".git#tag=") {
					findings = c.lintThen
				}
				for _, f := range findings {
					_, _ = io.WriteString(stdout, f+"\n")
				}
				if len(findings) > 0 {
					return errors.New("exit status 100") // buf exits non-zero when it has findings
				}
				return nil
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
