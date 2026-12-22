package eval_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/txtar"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/agent/eval"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const (
	// helperEnv names the mode in which this test binary acts as the author's runner command.
	helperEnv = "OV_EVAL_TEST_HELPER"
	// fifoEnv names the folder with the two named pipes that the process-group tests use.
	fifoEnv = "OV_EVAL_TEST_FIFOS"
)

// environmentDigest is the SHA-256 of the sorted KEY=VALUE entries of env, each with its length in front. A test
// compares digests and never prints an environment: it can hold a secret.
func environmentDigest(env []string) string {
	entries := slices.Sorted(slices.Values(env))
	hash := sha256.New()
	for _, entry := range entries {
		var size [binary.MaxVarintLen64]byte
		hash.Write(size[:binary.PutUvarint(size[:], uint64(len(entry)))])
		hash.Write([]byte(entry))
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// block never returns: it reads a pipe whose write end it keeps.
func block() {
	r, w, err := os.Pipe()
	if err != nil {
		return
	}
	_ = w
	_, _ = r.Read(make([]byte, 1))
}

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
		os.Stdout.WriteString(environmentDigest(os.Environ()))
	case "big":
		os.Stdout.Write(bytes.Repeat([]byte("a"), eval.MaxAnswerBytes+10))
	case "hang", "descendant-exit":
		// A command that starts a descendant, which holds the standard output and one end of the alive pipe for ever.
		dir := os.Getenv(fifoEnv)
		alive, err := os.OpenFile(filepath.Join(dir, "alive"), os.O_WRONLY, 0)
		if err != nil {
			return 4
		}
		holder := exec.Command(os.Args[0])
		holder.Env = append(os.Environ(), helperEnv+"=hold")
		holder.Stdout = os.Stdout
		holder.ExtraFiles = []*os.File{alive}
		if holder.Start() != nil {
			return 4
		}
		alive.Close()
		if mode == "descendant-exit" {
			os.Stdout.WriteString("answer")
			return 0
		}
		ready, err := os.OpenFile(filepath.Join(dir, "ready"), os.O_WRONLY, 0)
		if err != nil {
			return 4
		}
		_, _ = ready.Write([]byte{1})
		ready.Close()
		block()
	case "hold":
		block()
	}
	return 0
}

func program() eval.ExecRunner { return eval.ExecRunner{Program: os.Args[0]} }

// loadPack writes the recorded pack to a new folder and loads it: its skill, the folder, and the folder opened as a
// root.
func loadPack(t *testing.T) (agent.Skill, string, *os.Root) {
	t.Helper()
	archive, err := txtar.ParseFile(filepath.Join("testdata", "recorded", "pack.txtar"))
	require.NoError(t, err)
	dir := t.TempDir()
	var manifest []byte
	for _, f := range archive.Files {
		if f.Name == "plugin.yaml" {
			manifest = f.Data
		}
		name := filepath.Join(dir, filepath.FromSlash(f.Name))
		require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o750))
		require.NoError(t, os.WriteFile(name, f.Data, 0o600))
	}
	var meta config.PluginMeta
	require.NoError(t, meta.Load(bytes.NewReader(manifest)))
	pack, findings := agent.LoadDir(dir, *meta.Agent, meta.ID)
	require.Empty(t, findings)
	require.Len(t, pack.Skills, 1)
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { root.Close() })
	return pack.Skills[0], dir, root
}

func inputFor(t *testing.T) eval.Input {
	t.Helper()
	skill, _, root := loadPack(t)
	refs, err := eval.ReadReferences(root, skill)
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
	skill, _, _ := loadPack(t)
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
	skill, dir, root := loadPack(t)
	refs, err := eval.ReadReferences(root, skill)
	require.NoError(t, err)
	require.Equal(t, []eval.ReferenceText{
		{Name: "memory.md", Text: "Memory grows until each restart.\n"},
		{Name: "sizes.md", Text: "A small widget holds one item.\n"},
	}, refs)

	memory := filepath.Join(dir, "agent", "skills", "inspect", "references", "memory.md")
	require.NoError(t, os.WriteFile(memory, []byte("Changed after the check.\n"), 0o600))
	_, err = eval.ReadReferences(root, skill)
	require.EqualError(t, err, "the reference memory.md changed after it was checked")

	require.NoError(t, os.Remove(memory))
	_, err = eval.ReadReferences(root, skill)
	require.EqualError(t, err, "the reference memory.md cannot be read")

	// A file that grew past the bound is refused before it is read, by what the loader recorded and by the file.
	big := skill
	big.References = []agent.Reference{{Name: "x.md", File: "x.md", Size: agent.MaxReferenceBytes + 1}}
	_, err = eval.ReadReferences(root, big)
	require.EqualError(t, err, "the reference x.md is above its bound")

	grown := skill
	grown.References = []agent.Reference{{Name: "x.md", File: "x.md", Size: 1}}
	tooBig := bytes.Repeat([]byte("a"), agent.MaxReferenceBytes+1)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "x.md"), tooBig, 0o600))
	_, err = eval.ReadReferences(root, grown)
	require.EqualError(t, err, "the reference x.md is above its bound")
}

// A reference that is a folder, or a link, is not a reference.
func TestReadReferencesRefusesWhatIsNotARegularFile(t *testing.T) {
	skill, dir, root := loadPack(t)
	memory := filepath.Join(dir, "agent", "skills", "inspect", "references", "memory.md")
	require.NoError(t, os.Remove(memory))
	require.NoError(t, os.Mkdir(memory, 0o750))
	_, err := eval.ReadReferences(root, skill)
	require.EqualError(t, err, "the reference memory.md is not a regular file")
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
	// Digests only: a failure must not print an environment, which can hold a secret.
	require.Equal(t, environmentDigest(os.Environ()), got)
}

func TestEnvironmentDigestSeesEveryEntry(t *testing.T) {
	base := []string{"A=1", "B=2\nC=3"}
	require.Equal(t, environmentDigest(base), environmentDigest([]string{"B=2\nC=3", "A=1"}), "order is not part of it")
	require.NotEqual(t, environmentDigest(base), environmentDigest([]string{"A=1", "B=2", "C=3"}),
		"a value with a newline is not two entries")
	require.NotEqual(t, environmentDigest(base), environmentDigest(append(slices.Clone(base), "D=4")))
	require.NotEqual(t, environmentDigest([]string{"A=1", "B=2"}), environmentDigest([]string{"A=1B=2"}))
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

// importsOf returns the import paths of a Go file.
func importsOf(t *testing.T, name string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
	require.NoError(t, err)
	var paths []string
	for _, spec := range parsed.Imports {
		path, unquoteErr := strconv.Unquote(spec.Path.Value)
		require.NoError(t, unquoteErr)
		paths = append(paths, path)
	}
	return paths
}

// Nothing of the eval reaches a network: neither package imports one. Neither package handles signals either:
// the entry point of ov owns them, and hands the commands a context.
func TestNoNetworkOrSignalImports(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	cli, err := filepath.Glob(filepath.Join("..", "cli", "*.go"))
	require.NoError(t, err)
	files = append(files, cli...)
	require.NotEmpty(t, files)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, path := range importsOf(t, name) {
			require.False(t, path == "net" || strings.HasPrefix(path, "net/") || path == "os/signal",
				"%s imports %s", name, path)
		}
	}
	main := filepath.Join("..", "..", "..", "cmd", "ov", "main.go")
	require.Contains(t, importsOf(t, main), "os/signal", "the entry point of ov owns the interrupt")
}
