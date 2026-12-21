package cli_test

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/agent/eval"
)

const (
	helperEnv   = "OV_EVAL_CLI_TEST_HELPER"
	secretValue = "sk-test-secret-value"
	skillName   = "inspect_resource"
)

// TestMain makes this test binary the author's runner command when helperEnv is set: the tests run it with
// os.Args[0], so no test calls a model.
func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		os.Exit(helper(mode))
	}
	os.Exit(m.Run())
}

// helper replays a scripted model: a with-skill answer meets every assertion and a baseline answer meets none,
// unless its first argument is all-met, which makes a grader that meets every assertion.
func helper(mode string) int {
	input, _ := io.ReadAll(os.Stdin)
	if mode == "fail" {
		fmt.Fprint(os.Stdout, "SECRET-STDOUT")
		fmt.Fprint(os.Stderr, "SECRET-STDERR")
		return 3
	}
	var req eval.Request
	if err := json.Unmarshal(input, &req); err != nil {
		return 4
	}
	args := strings.Join(os.Args[1:], ",")
	switch req.Task {
	case eval.TaskAnswer:
		variant := "baseline"
		if req.Skill != "" {
			variant = "with-skill"
		}
		fmt.Fprintf(os.Stdout, "ANSWER[%s|%s]: %s", variant, args, req.Prompt)
	case eval.TaskGrade:
		met := strings.HasPrefix(req.Answer, "ANSWER[with-skill") || args == "all-met"
		results := make([]map[string]any, len(req.Assertions))
		for i := range results {
			results[i] = map[string]any{"met": met}
		}
		out, _ := json.Marshal(map[string]any{"results": results})
		os.Stdout.Write(out)
	}
	return 0
}

// newPlugin writes the scaffold plugin "widgets" in a new working folder.
func newPlugin(t *testing.T) string {
	t.Helper()
	work := t.TempDir()
	t.Chdir(work)
	status, _, diagnostics := execute(t, "new", "widgets")
	require.Zero(t, status, diagnostics)
	return work
}

func runnerArgs() []string { return []string{"--runner", os.Args[0]} }

func keys(entries map[string]string) []string {
	out := make([]string, 0, len(entries))
	for k := range entries {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestEvalWritesResultsOutsideAgent(t *testing.T) {
	work := newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	t.Setenv("OV_FAKE_API_KEY", secretValue)
	agentBefore := tree(t, filepath.Join(work, "widgets", "agent"))

	status, out, diagnostics := execute(t, append([]string{"eval", "widgets", "--run", "r1"}, runnerArgs()...)...)
	require.Zero(t, status, diagnostics)
	require.Empty(t, diagnostics)
	require.Equal(t, "inspect_resource: 2 assertions, baseline 0 met, with skill 2 met\n"+
		"  results: widgets/.ov/agent-evals/inspect_resource/r1\n", out)

	run := filepath.Join(work, "widgets", ".ov", "agent-evals", skillName, "r1")
	files := tree(t, run)
	require.Equal(t, []string{"baseline.json", "grading.json", "with-skill.json"}, keys(files))
	require.Equal(t, agentBefore, tree(t, filepath.Join(work, "widgets", "agent")), "a run changes nothing under agent/")
	for name, text := range files {
		require.NotContains(t, text, secretValue, name)
		require.NotContains(t, text, "OV_FAKE_API_KEY", name)
	}
	var grading struct {
		Skill       string `json:"skill"`
		SkillSHA256 string `json:"skill_sha256"`
		Summary     struct {
			Assertions int `json:"assertions"`
			Baseline   int `json:"baseline_met"`
			WithSkill  int `json:"with_skill_met"`
		} `json:"summary"`
	}
	require.NoError(t, json.Unmarshal([]byte(files["grading.json"]), &grading))
	require.Equal(t, skillName, grading.Skill)
	require.Len(t, grading.SkillSHA256, 64)
	require.Equal(t, 2, grading.Summary.Assertions)
	require.Zero(t, grading.Summary.Baseline)
	require.Equal(t, 2, grading.Summary.WithSkill)
	require.Contains(t, files["baseline.json"], "ANSWER[baseline|]: The widget big-one is pending")
	require.Contains(t, files["with-skill.json"], "ANSWER[with-skill|]: The widget big-one is pending")

	// The same lint still passes: the results are not in the pack.
	status, _, diagnostics = execute(t, "lint", "widgets")
	require.Zero(t, status, diagnostics)
}

func TestEvalPassesArgumentsToTheRunnerAndTheGrader(t *testing.T) {
	work := newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	status, _, diagnostics := execute(t, "eval", "widgets", "--run", "r1", "--runner", os.Args[0],
		"--runner-arg", "one", "--runner-arg", "two", "--grader", os.Args[0], "--grader-arg", "all-met")
	require.Zero(t, status, diagnostics)
	files := tree(t, filepath.Join(work, "widgets", ".ov", "agent-evals", skillName, "r1"))
	require.Contains(t, files["baseline.json"], "ANSWER[baseline|one,two]")
	require.Contains(t, files["grading.json"], `"baseline_met": 2`, "the grader is a command of its own")
}

func TestEvalJSON(t *testing.T) {
	newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	args := append([]string{"eval", "widgets", "--run", "r1", "--json"}, runnerArgs()...)
	status, out, diagnostics := execute(t, args...)
	require.Zero(t, status, diagnostics)
	require.JSONEq(t, `{"skills":[{"name":"inspect_resource","assertions":2,"baseline_met":0,"with_skill_met":2,
		"results":"widgets/.ov/agent-evals/inspect_resource/r1"}]}`, out)
}

func TestEvalOutFlag(t *testing.T) {
	work := newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	out := filepath.Join(t.TempDir(), "results")
	require.NoError(t, os.Mkdir(out, 0o750))
	args := append([]string{"eval", "widgets", "--run", "r1", "--out", out}, runnerArgs()...)
	status, _, diagnostics := execute(t, args...)
	require.Zero(t, status, diagnostics)
	require.Equal(t, []string{"baseline.json", "grading.json", "with-skill.json"}, keys(
		tree(t, filepath.Join(out, skillName, "r1"))))
	require.NoDirExists(t, filepath.Join(work, "widgets", ".ov"))
}

func TestEvalRefusesAnOutFolderInsideAgent(t *testing.T) {
	work := newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	pluginDir := filepath.Join(work, "widgets")
	link := filepath.Join(t.TempDir(), "link")
	linked := os.Symlink(filepath.Join(pluginDir, "agent", "skills"), link) == nil
	outs := []string{
		filepath.Join(pluginDir, "agent"),
		filepath.Join("widgets", "agent", "skills", skillName),
		filepath.Join("widgets", "agent", "..", "agent"),
	}
	if linked {
		outs = append(outs, link)
	}
	before := tree(t, pluginDir)
	for _, out := range outs {
		status, stdout, diagnostics := execute(t, append([]string{"eval", "widgets", "--out", out}, runnerArgs()...)...)
		require.Equal(t, 2, status, out)
		require.Empty(t, stdout)
		require.Equal(t, "usage: --out must not be the agent folder or a folder inside it\n", diagnostics, out)
		require.Equal(t, before, tree(t, pluginDir), "nothing is written: %s", out)
	}
}

func TestEvalOutFolderMustExist(t *testing.T) {
	newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	args := append([]string{"eval", "widgets", "--out", "no-such-folder"}, runnerArgs()...)
	status, _, diagnostics := execute(t, args...)
	require.Equal(t, 5, status)
	require.Equal(t, "agent_eval_failed: the --out folder cannot be opened\n", diagnostics)
}

func TestEvalRunnerIsRequired(t *testing.T) {
	work := newPlugin(t)
	status, out, diagnostics := execute(t, "eval", "widgets")
	require.Equal(t, 2, status)
	require.Empty(t, out)
	require.Equal(t, "usage: --runner is required\n", diagnostics)
	require.NoDirExists(t, filepath.Join(work, "widgets", ".ov"))
}

func TestEvalUsage(t *testing.T) {
	newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	for name, args := range map[string][]string{
		"two paths":        {"eval", "a", "b", "--runner", os.Args[0]},
		"unknown skill":    {"eval", "widgets", "--skill", "no_such_skill", "--runner", os.Args[0]},
		"empty runner":     {"eval", "widgets", "--runner", ""},
		"bad run name":     {"eval", "widgets", "--run", "../x", "--runner", os.Args[0]},
		"hidden run name":  {"eval", "widgets", "--run", ".x", "--runner", os.Args[0]},
		"grader arg alone": {"eval", "widgets", "--grader-arg", "x", "--runner", os.Args[0]},
	} {
		status, out, _ := execute(t, args...)
		require.Equal(t, 2, status, name)
		require.Empty(t, out, name)
	}
	require.NoDirExists(t, "widgets/.ov")
}

// A runner that fails ends the run with status 5, names the case, and leaves nothing behind.
func TestEvalRunnerFailure(t *testing.T) {
	work := newPlugin(t)
	t.Setenv(helperEnv, "fail")
	before := tree(t, work)
	status, out, diagnostics := execute(t, append([]string{"eval", "widgets", "--run", "r1"}, runnerArgs()...)...)
	require.Equal(t, 5, status)
	require.Empty(t, out)
	require.Equal(t, "agent_eval_failed: skill inspect_resource: case 1 (unexpected-state): "+
		"the baseline answer failed: the runner exited with status 3\n", diagnostics)
	require.NotContains(t, diagnostics, "SECRET")
	require.Equal(t, before, tree(t, work), "nothing is written")
}

func TestEvalRunnerThatCannotStart(t *testing.T) {
	work := newPlugin(t)
	before := tree(t, work)
	status, _, diagnostics := execute(t, "eval", "widgets", "--runner", filepath.Join(work, "no-such-runner"))
	require.Equal(t, 5, status)
	require.Contains(t, diagnostics, "the runner could not be started")
	require.NotContains(t, diagnostics, "no-such-runner")
	require.Equal(t, before, tree(t, work))
}

// A pack that fails lint is not run: the loader's findings are printed and the runner is not started.
func TestEvalRefusesAPackThatFailsLint(t *testing.T) {
	work := newPlugin(t)
	writeFile(t, filepath.Join(work, "widgets", "agent", "instructions.md"), "## Too big a heading\n")
	before := tree(t, work)
	status, out, diagnostics := execute(t, "eval", "widgets", "--runner", filepath.Join(work, "no-such-runner"))
	require.Equal(t, 1, status)
	require.Empty(t, diagnostics)
	require.Equal(t, "agent/instructions.md:1: heading: a heading above level 3; use ### or lower\n", out)
	require.Equal(t, before, tree(t, work))
}

func TestEvalNeedsAnAgentPack(t *testing.T) {
	status, _, diagnostics := execute(t, "eval", exampleTheme(), "--runner", os.Args[0])
	require.Equal(t, 1, status)
	require.Equal(t, "no_agent: plugin.yaml declares no agent pack; run ov agent new --dir to add one\n", diagnostics)
}

func TestEvalNeedsASkillWithEvals(t *testing.T) {
	work := newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	// A skill without an evals folder has nothing to run.
	require.NoError(t, os.RemoveAll(filepath.Join(work, "widgets", "agent", "skills", skillName, "evals")))
	status, _, diagnostics := execute(t, append([]string{"eval", "widgets"}, runnerArgs()...)...)
	require.Equal(t, 1, status)
	require.Equal(t, "no_evals: no skill of the pack has an evals file\n", diagnostics)
}

func TestEvalNeverReplacesARun(t *testing.T) {
	work := newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	args := append([]string{"eval", "widgets", "--run", "r1"}, runnerArgs()...)
	status, _, diagnostics := execute(t, args...)
	require.Zero(t, status, diagnostics)
	before := tree(t, work)

	status, out, diagnostics := execute(t, args...)
	require.Equal(t, 5, status)
	require.Empty(t, out)
	require.Equal(t, "agent_eval_failed: the run r1 of the skill already exists\n", diagnostics)
	require.Equal(t, before, tree(t, work))
}

func TestEvalRunNamesAreTheDefaultAndNeverCollideWithAnotherRun(t *testing.T) {
	work := newPlugin(t)
	t.Setenv(helperEnv, "scripted")
	status, out, diagnostics := execute(t, append([]string{"eval", "widgets", "--json"}, runnerArgs()...)...)
	require.Zero(t, status, diagnostics)
	var report struct {
		Skills []struct {
			Results string `json:"results"`
		} `json:"skills"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &report))
	require.Len(t, report.Skills, 1)
	require.Regexp(t, `^widgets/\.ov/agent-evals/inspect_resource/\d{8}T\d{6}Z$`, report.Skills[0].Results)
	require.DirExists(t, filepath.Join(work, filepath.FromSlash(report.Skills[0].Results)))
}

func TestEvalHelp(t *testing.T) {
	status, out, _ := execute(t, "--help")
	require.Zero(t, status)
	require.Regexp(t, `(?m)^  eval\s`, out)
}
