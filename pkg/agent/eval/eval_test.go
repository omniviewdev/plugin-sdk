package eval_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/txtar"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/agent/eval"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// helperEnv names the mode in which this test binary acts as the author's runner command.
const helperEnv = "OV_EVAL_TEST_HELPER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		os.Exit(helper(mode))
	}
	os.Exit(m.Run())
}

// helper is the runner command that the tests run. It reads one request from its standard input.
func helper(mode string) int {
	input, _ := io.ReadAll(os.Stdin)
	switch mode {
	case "stdin":
		os.Stdout.Write(input)
	case "fail":
		fmt.Fprint(os.Stdout, "SECRET-STDOUT")
		fmt.Fprint(os.Stderr, "SECRET-STDERR")
		return 3
	case "stderr":
		fmt.Fprint(os.Stdout, "fine")
		fmt.Fprint(os.Stderr, "SECRET-STDERR")
	case "env":
		os.Stdout.WriteString(strings.Join(os.Environ(), "\n"))
	case "big":
		os.Stdout.Write(bytes.Repeat([]byte("a"), eval.MaxAnswerBytes+10))
	}
	return 0
}

func program() eval.ExecRunner { return eval.ExecRunner{Program: os.Args[0]} }

// loadPack loads the recorded pack: its skill and the plugin bundle.
func loadPack(t *testing.T) (agent.Skill, fs.FS) {
	t.Helper()
	archive, err := txtar.ParseFile(filepath.Join("testdata", "recorded", "pack.txtar"))
	require.NoError(t, err)
	var manifest []byte
	files := archive.Files[:0]
	for _, f := range archive.Files {
		if f.Name == "plugin.yaml" {
			manifest = f.Data
		} else {
			files = append(files, f)
		}
	}
	archive.Files = files
	fsys, err := txtar.FS(archive)
	require.NoError(t, err)
	var meta config.PluginMeta
	require.NoError(t, meta.Load(bytes.NewReader(manifest)))
	pack, findings := agent.Load(fsys, *meta.Agent, meta.ID)
	require.Empty(t, findings)
	require.Len(t, pack.Skills, 1)
	return pack.Skills[0], fsys
}

func inputFor(t *testing.T) eval.Input {
	t.Helper()
	skill, fsys := loadPack(t)
	refs, err := eval.ReadReferences(fsys, skill)
	require.NoError(t, err)
	system, err := eval.System(skill.Evals)
	require.NoError(t, err)
	return eval.Input{
		Name: skill.Name, SkillSHA256: skill.SHA256, SkillText: eval.SkillText(skill, refs), System: system,
		Cases: skill.Evals.Cases, Inputs: skill.Evals.Inputs,
	}
}

// replay answers a request with the recorded response for it, and keeps the request.
type replay struct {
	responses map[string]string
	prompts   map[string]string // prompt -> case name
	requests  []eval.Request
}

func newReplay(t *testing.T, in eval.Input) *replay {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "recorded", "responses.json"))
	require.NoError(t, err)
	r := &replay{prompts: map[string]string{}}
	require.NoError(t, json.Unmarshal(data, &r.responses))
	for _, c := range in.Cases {
		r.prompts[c.Prompt] = c.Name
	}
	return r
}

func (r *replay) Run(_ context.Context, req eval.Request) (string, error) {
	r.requests = append(r.requests, req)
	var key string
	switch {
	case req.Task == eval.TaskGrade:
		key = "grade:" + req.Answer
	case req.Skill != "":
		key = "answer:with-skill:" + r.prompts[req.Prompt]
	default:
		key = "answer:baseline:" + r.prompts[req.Prompt]
	}
	text, ok := r.responses[key]
	if !ok {
		return "", fmt.Errorf("no recorded response for %q", key)
	}
	return text, nil
}

func TestRunSendsTheExactRequests(t *testing.T) {
	in := inputFor(t)
	runner := newReplay(t, in)
	_, err := eval.Run(t.Context(), in, runner, runner)
	require.NoError(t, err)

	var got bytes.Buffer
	for _, req := range runner.requests {
		line, encodeErr := eval.EncodeRequest(req)
		require.NoError(t, encodeErr)
		got.Write(line)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "recorded", "requests.golden"))
	require.NoError(t, err)
	require.Equal(t, string(want), got.String())
}

func TestRunCountsTheAssertionsTheGraderMet(t *testing.T) {
	in := inputFor(t)
	runner := newReplay(t, in)
	result, err := eval.Run(t.Context(), in, runner, runner)
	require.NoError(t, err)
	require.Equal(t, "inspect", result.Skill)
	require.Equal(t, in.SkillSHA256, result.SkillSHA256)
	require.Len(t, result.Cases, 2)
	require.Equal(t, "memory", result.Cases[0].Name)
	require.Equal(t, "It restarts a lot.", result.Cases[0].Baseline)
	require.Equal(t, []eval.Grade{{Met: true, Evidence: "It names the memory."}, {Met: true}},
		result.Cases[0].WithSkillGrades)
	require.Equal(t, []string{"Reads memory", "Suggests a larger widget"}, result.Cases[0].Assertions)
	require.Equal(t, eval.Counts{Assertions: 3, Baseline: 0, WithSkill: 3}, result.Counts())

	// A different record: the baseline meets one assertion.
	runner.responses["grade:It restarts a lot."] = `{"results":[{"met":true},{"met":false}]}`
	result, err = eval.Run(t.Context(), in, runner, runner)
	require.NoError(t, err)
	require.Equal(t, eval.Counts{Assertions: 3, Baseline: 1, WithSkill: 3}, result.Counts())
}

func TestRunUsesTheGraderForGradesAndTheRunnerForAnswers(t *testing.T) {
	in := inputFor(t)
	answers, graders := newReplay(t, in), newReplay(t, in)
	_, err := eval.Run(t.Context(), in, answers, graders)
	require.NoError(t, err)
	for _, req := range answers.requests {
		require.Equal(t, eval.TaskAnswer, req.Task)
	}
	for _, req := range graders.requests {
		require.Equal(t, eval.TaskGrade, req.Task)
	}
	require.Len(t, answers.requests, 4)
	require.Len(t, graders.requests, 4)
}

// failing answers every request with err, after a number of good ones.
type failing struct {
	inner eval.Runner
	after int
	err   error
	calls int
}

func (f *failing) Run(ctx context.Context, req eval.Request) (string, error) {
	f.calls++
	if f.calls > f.after {
		return "", f.err
	}
	return f.inner.Run(ctx, req)
}

func TestRunFailuresNameTheCaseAndNeverTheOutput(t *testing.T) {
	in := inputFor(t)
	cases := []struct {
		name  string
		after int // good requests before the failure
		step  string
	}{
		{"baseline answer of the first case", 0, "case 1 (memory): the baseline answer failed"},
		{"with-skill answer of the first case", 1, "case 1 (memory): the with-skill answer failed"},
		{"grade of the first baseline answer", 2, "case 1 (memory): grading the baseline answer failed"},
		{"grade of the first with-skill answer", 3, "case 1 (memory): grading the with-skill answer failed"},
		{"baseline answer of the second case", 4, "case 2 (size): the baseline answer failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &failing{inner: newReplay(t, in), after: tc.after, err: errors.New("SECRET-RUNNER-OUTPUT")}
			result, err := eval.Run(t.Context(), in, runner, runner)
			require.Nil(t, result)
			require.EqualError(t, err, tc.step)
			var failure *eval.CaseError
			require.ErrorAs(t, err, &failure)
			require.ErrorContains(t, errors.Unwrap(failure), "SECRET-RUNNER-OUTPUT", "the cause is kept for a caller")
			require.NotContains(t, err.Error(), "SECRET")
		})
	}
}

func TestRunRefusesAnAnswerThatIsNotTextOrIsTooLarge(t *testing.T) {
	in := inputFor(t)
	for name, tc := range map[string]struct {
		answer string
		want   error
	}{
		"not UTF-8": {"\xff\xfe", eval.ErrAnswerInvalid},
		"too large": {strings.Repeat("a", eval.MaxAnswerBytes+1), eval.ErrAnswerTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			runner := newReplay(t, in)
			runner.responses["answer:baseline:memory"] = tc.answer
			_, err := eval.Run(t.Context(), in, runner, runner)
			require.ErrorIs(t, err, tc.want)
			require.EqualError(t, err, "case 1 (memory): the baseline answer failed")
		})
	}
}

func TestParseGrades(t *testing.T) {
	grades, err := eval.ParseGrades(`{"results":[{"met":true,"evidence":"é ok"},{"met":false}]}`, 2)
	require.NoError(t, err)
	require.Equal(t, []eval.Grade{{Met: true, Evidence: "é ok"}, {Met: false}}, grades)

	tooLong := strings.Repeat("a", eval.MaxEvidenceBytes+1)
	refused := map[string]string{
		"not JSON":                  `Sure! Both are met.`,
		"empty":                     ``,
		"too few results":           `{"results":[{"met":true}]}`,
		"too many results":          `{"results":[{"met":true},{"met":true},{"met":true}]}`,
		"unknown key":               `{"results":[{"met":true},{"met":true}],"note":"x"}`,
		"unknown result key":        `{"results":[{"met":true,"why":"x"},{"met":true}]}`,
		"met is a string":           `{"results":[{"met":"yes"},{"met":true}]}`,
		"met is missing":            `{"results":[{"evidence":"x"},{"met":true}]}`,
		"a second object":           `{"results":[{"met":true},{"met":true}]} {}`,
		"null":                      `null`,
		"evidence too long":         `{"results":[{"met":true,"evidence":"` + tooLong + `"},{"met":true}]}`,
		"evidence with a control":   `{"results":[{"met":true,"evidence":"a\u001b[31m"},{"met":true}]}`,
		"evidence with a bidi mark": `{"results":[{"met":true,"evidence":"a\u202eb"},{"met":true}]}`,
		"duplicate key":             `{"results":[{"met":true,"met":false},{"met":true}]}`,
	}
	for name, text := range refused {
		t.Run(name, func(t *testing.T) {
			_, parseErr := eval.ParseGrades(text, 2)
			require.ErrorIs(t, parseErr, eval.ErrGradeInvalid)
			require.NotContains(t, parseErr.Error(), "Sure")
		})
	}
}

func TestSystemComesFromTheFixture(t *testing.T) {
	skill, _ := loadPack(t)
	system, err := eval.System(skill.Evals)
	require.NoError(t, err)
	require.Equal(t, "You answer questions about widgets.", system)

	system, err = eval.System(&agent.Evals{})
	require.NoError(t, err)
	require.Empty(t, system, "no fixture, no system text")

	_, err = eval.System(&agent.Evals{Fixture: "evals/f.json", Inputs: map[string]string{"evals/f.json": `{"system": 3}`}})
	require.Error(t, err)
	_, err = eval.System(&agent.Evals{Fixture: "evals/f.json", Inputs: map[string]string{"evals/f.json": `[1]`}})
	require.Error(t, err)
	plain, err := eval.System(&agent.Evals{Fixture: "evals/f.txt", Inputs: map[string]string{"evals/f.txt": "Plain."}})
	require.NoError(t, err)
	require.Equal(t, "Plain.", plain, "a fixture that is not JSON is the system text itself")
}

func TestReadReferencesVerifiesTheDigestTheLoaderGave(t *testing.T) {
	skill, fsys := loadPack(t)
	refs, err := eval.ReadReferences(fsys, skill)
	require.NoError(t, err)
	require.Equal(t, []eval.ReferenceText{
		{Name: "memory.md", Text: "Memory grows until each restart.\n"},
		{Name: "sizes.md", Text: "A small widget holds one item.\n"},
	}, refs)

	changed := fstest.MapFS{}
	require.NoError(t, fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		data, readErr := fs.ReadFile(fsys, p)
		changed[p] = &fstest.MapFile{Data: data}
		return readErr
	}))
	changed["agent/skills/inspect/references/memory.md"] = &fstest.MapFile{Data: []byte("Changed after the check.\n")}
	_, err = eval.ReadReferences(changed, skill)
	require.EqualError(t, err, "the reference memory.md changed after it was checked")

	delete(changed, "agent/skills/inspect/references/memory.md")
	_, err = eval.ReadReferences(changed, skill)
	require.EqualError(t, err, "the reference memory.md cannot be read")

	sum := sha256.Sum256([]byte(strings.Repeat("a", agent.MaxReferenceBytes+1)))
	big := skill
	big.References = []agent.Reference{
		{Name: "x.md", File: "x.md", Size: agent.MaxReferenceBytes + 1, SHA256: hex.EncodeToString(sum[:])},
	}
	_, err = eval.ReadReferences(fstest.MapFS{"x.md": {Data: bytes.Repeat([]byte("a"), agent.MaxReferenceBytes+1)}}, big)
	require.EqualError(t, err, "the reference x.md is above its bound")
}

func TestSkillTextIsTheBodyThenTheReferences(t *testing.T) {
	skill := agent.Skill{Body: "Body.\n\n"}
	require.Equal(t, "Body.\n", eval.SkillText(skill, nil))
	require.Equal(t, "Body.\n\n## Reference: a.md\n\nOne.\n\n## Reference: b.md\n\nTwo.\n",
		eval.SkillText(skill, []eval.ReferenceText{{Name: "a.md", Text: "One.\n\n"}, {Name: "b.md", Text: "Two."}}))
}

func TestExecRunnerSendsTheRequestOnStandardInput(t *testing.T) {
	t.Setenv(helperEnv, "stdin")
	req := eval.Request{Task: eval.TaskAnswer, System: "S", Prompt: "P <&> \u2028", Skill: "K"}
	want, err := eval.EncodeRequest(req)
	require.NoError(t, err)
	got, err := program().Run(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, string(want), got)
	require.True(t, strings.HasSuffix(got, "\n"))
	var back eval.Request
	require.NoError(t, json.Unmarshal([]byte(got), &back))
	require.Equal(t, req, back)
}

func TestExecRunnerFailureNamesNoOutput(t *testing.T) {
	t.Setenv(helperEnv, "fail")
	answer, err := program().Run(t.Context(), eval.Request{Task: eval.TaskAnswer})
	require.Empty(t, answer)
	require.ErrorIs(t, err, eval.ErrRunnerFailed)
	require.EqualError(t, err, "the runner exited with status 3")
	require.NotContains(t, err.Error(), "SECRET")
}

func TestExecRunnerStartFailureNamesNoPath(t *testing.T) {
	_, err := eval.ExecRunner{Program: filepath.Join(t.TempDir(), "no-such-runner")}.Run(t.Context(), eval.Request{})
	require.ErrorIs(t, err, eval.ErrRunnerFailed)
	require.EqualError(t, err, "the runner could not be started")
}

func TestExecRunnerDiscardsStandardError(t *testing.T) {
	t.Setenv(helperEnv, "stderr")
	got, err := program().Run(t.Context(), eval.Request{Task: eval.TaskAnswer})
	require.NoError(t, err)
	require.Equal(t, "fine", got)
}

// The runner gets the environment of this process, and no variable is added to it.
func TestExecRunnerEnvironmentIsTheParents(t *testing.T) {
	t.Setenv(helperEnv, "env")
	t.Setenv("OV_EVAL_TEST_KEY", "value-the-author-set")
	got, err := program().Run(t.Context(), eval.Request{Task: eval.TaskAnswer})
	require.NoError(t, err)
	childEnv := strings.Split(got, "\n")
	parentEnv := os.Environ()
	slices.Sort(childEnv)
	slices.Sort(parentEnv)
	require.Equal(t, parentEnv, childEnv)
}

func TestExecRunnerStopsAtTheAnswerBound(t *testing.T) {
	t.Setenv(helperEnv, "big")
	got, err := program().Run(t.Context(), eval.Request{Task: eval.TaskAnswer})
	require.Empty(t, got)
	require.ErrorIs(t, err, eval.ErrAnswerTooLarge)
}

func TestEncodeEscapesWhatCanHideText(t *testing.T) {
	hostile := "a\x1b[31m b\u202ec\u200dd\ufe0fe\x7ff\u0085g\U000E0041h <tag> & \u2028 ü ok"
	out, err := eval.Encode(map[string]string{"answer": hostile})
	require.NoError(t, err)
	for _, r := range string(out) {
		require.True(t, r == '\n' || (r >= ' ' && r < 0x7f) || r == 'ü', "raw character %U in %q", r, out)
	}
	require.Contains(t, string(out), `\u202e`)
	require.Contains(t, string(out), `\u200d`)
	require.Contains(t, string(out), `\u007f`)
	require.Contains(t, string(out), `\udb40\udc41`, "a character above U+FFFF is a surrogate pair")
	var back map[string]string
	require.NoError(t, json.Unmarshal(out, &back))
	require.Equal(t, hostile, back["answer"], "the escapes decode to the same text")
	require.True(t, strings.HasSuffix(string(out), "}\n"))
}

func TestResultFilesAreThreeEscapedDocuments(t *testing.T) {
	in := inputFor(t)
	runner := newReplay(t, in)
	runner.responses["answer:baseline:memory"] = "a\x1b[31mb\u202ec"
	runner.responses["grade:a\x1b[31mb\u202ec"] = `{"results":[{"met":false},{"met":false}]}`
	result, err := eval.Run(t.Context(), in, runner, runner)
	require.NoError(t, err)
	files, err := result.Files()
	require.NoError(t, err)
	require.Len(t, files, 3)
	require.Equal(t, []string{eval.BaselineFile, eval.WithSkillFile, eval.GradingFile},
		[]string{files[0].Name, files[1].Name, files[2].Name})
	for _, f := range files {
		for _, r := range string(f.Data) {
			require.False(t, eval.Hidden(r) && r != '\n', "%s holds raw %U", f.Name, r)
		}
	}
	var baseline struct {
		Skill string `json:"skill"`
		Cases []struct {
			Answer string `json:"answer"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(files[0].Data, &baseline))
	require.Equal(t, "inspect", baseline.Skill)
	require.Equal(t, "a\x1b[31mb\u202ec", baseline.Cases[0].Answer)
	require.Contains(t, string(files[2].Data), `"baseline_met": 0`)
	require.Contains(t, string(files[2].Data), `"with_skill_met": 3`)
	require.Contains(t, string(files[2].Data), `"skill_sha256": "`+in.SkillSHA256+`"`)
}

// Nothing of the eval reaches a network: neither package imports one.
func TestNoNetworkImports(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	cli, err := filepath.Glob(filepath.Join("..", "cli", "eval*.go"))
	require.NoError(t, err)
	files = append(files, cli...)
	require.NotEmpty(t, files)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, parseErr := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		require.NoError(t, parseErr)
		for _, spec := range parsed.Imports {
			path, unquoteErr := strconv.Unquote(spec.Path.Value)
			require.NoError(t, unquoteErr)
			require.False(t, path == "net" || strings.HasPrefix(path, "net/") || path == "os/signal",
				"%s imports %s", name, path)
		}
	}
}
