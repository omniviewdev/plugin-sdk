package eval

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
)

// The tasks a runner is asked for.
const (
	// TaskAnswer asks for the answer to a prompt.
	TaskAnswer = "answer"
	// TaskGrade asks for a grade of an answer against assertions.
	TaskGrade = "grade"
)

// Bounds. Each is checked before the text it bounds is kept.
const (
	// MaxAnswerBytes bounds one answer, and one grade answer, read from a runner.
	MaxAnswerBytes = 64 << 10
	// MaxEvidenceBytes bounds the evidence a grader gives for one assertion.
	MaxEvidenceBytes = 1 << 10
	// MaxSystemBytes bounds the system text of a fixture.
	MaxSystemBytes = agent.MaxEvalInputBytes
)

// Request is the one JSON object a runner reads on its standard input. It holds
// only text that the pack loader checked, and, for a grade, the answer being
// graded.
type Request struct {
	// Task is TaskAnswer or TaskGrade.
	Task string `json:"task"`
	// System is the system text of the evals fixture, or empty.
	System string `json:"system"`
	// Prompt is the prompt of the case.
	Prompt string `json:"prompt"`
	// Skill is the text of the skill and its references. It is set for the
	// with-skill answer only.
	Skill string `json:"skill,omitempty"`
	// Files are the files the case names.
	Files []File `json:"files,omitempty"`
	// Answer is the answer to grade. It is set for TaskGrade only.
	Answer string `json:"answer,omitempty"`
	// ExpectedOutput describes a good answer. It is set for TaskGrade only.
	ExpectedOutput string `json:"expected_output,omitempty"`
	// Assertions are what the answer is graded against. It is set for
	// TaskGrade only.
	Assertions []string `json:"assertions,omitempty"`
}

// File is a file a case names: its path in the skill folder and its text.
type File struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Runner answers a request with text. A runner is the author's own tool: this
// package never chooses a model, holds no key and opens no connection.
type Runner interface {
	Run(ctx context.Context, req Request) (string, error)
}

// Input is what one skill's run reads. Every part comes from agent.Load.
type Input struct {
	// Name is the skill's name.
	Name string
	// SkillSHA256 is the digest of the SKILL.md that Load checked.
	SkillSHA256 string
	// SkillText is the text appended for the with-skill answer.
	SkillText string
	// System is the system text for every answer.
	System string
	// Cases are the cases of evals.json.
	Cases []agent.EvalCase
	// Inputs holds the text of each file the cases name, by path.
	Inputs map[string]string
}

// Result is the outcome of one skill's run.
type Result struct {
	Skill       string       `json:"skill"`
	SkillSHA256 string       `json:"skill_sha256"`
	Cases       []CaseResult `json:"cases"`
}

// CaseResult is the outcome of one case.
type CaseResult struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
	// Baseline and WithSkill are the answers.
	Baseline  string `json:"baseline"`
	WithSkill string `json:"with_skill"`
	// Assertions are the assertions of the case.
	Assertions []string `json:"assertions"`
	// BaselineGrades and WithSkillGrades are one grade per assertion.
	BaselineGrades  []Grade `json:"baseline_grades"`
	WithSkillGrades []Grade `json:"with_skill_grades"`
}

// Counts holds assertions met, for a skill.
type Counts struct {
	Assertions int
	Baseline   int
	WithSkill  int
}

// Counts returns the assertions of the result and how many each variant met.
func (r Result) Counts() Counts {
	var counts Counts
	for _, c := range r.Cases {
		counts.Assertions += len(c.Assertions)
		for _, g := range c.BaselineGrades {
			if g.Met {
				counts.Baseline++
			}
		}
		for _, g := range c.WithSkillGrades {
			if g.Met {
				counts.WithSkill++
			}
		}
	}
	return counts
}

// The sentences that describe a failure. A failure never holds a byte that a
// runner wrote.
var (
	// ErrRunnerFailed says that the runner command failed.
	ErrRunnerFailed = errors.New("the runner failed")
	// ErrAnswerInvalid says that an answer is not valid UTF-8 text.
	ErrAnswerInvalid = errors.New("the answer is not valid UTF-8 text")
	// ErrAnswerTooLarge says that an answer is above its bound.
	ErrAnswerTooLarge = errors.New("the answer is above its bound")
	// ErrGradeInvalid says that a grade answer is not the expected JSON.
	ErrGradeInvalid = errors.New("the grade answer is not in the expected form")
)

// CaseError says which case of a run failed, and at which step. Its text names
// the case, never the output of a runner: Unwrap returns the cause.
type CaseError struct {
	ID   int
	Name string
	Step string
	Err  error
}

func (e *CaseError) Error() string {
	return fmt.Sprintf("case %d (%s): %s", e.ID, e.Name, e.Step)
}

func (e *CaseError) Unwrap() error { return e.Err }

// Run runs every case of in: a baseline answer, a with-skill answer, and a grade
// of each against the assertions of the case. answers makes the answers and
// graders the grades. It stops at the first failure.
func Run(ctx context.Context, in Input, answers, graders Runner) (*Result, error) {
	result := &Result{Skill: in.Name, SkillSHA256: in.SkillSHA256, Cases: make([]CaseResult, 0, len(in.Cases))}
	for _, c := range in.Cases {
		done, err := runCase(ctx, in, c, answers, graders)
		if err != nil {
			return nil, err
		}
		result.Cases = append(result.Cases, done)
	}
	return result, nil
}

// The steps of a case, as a CaseError names them.
const (
	stepBaseline       = "the baseline answer failed"
	stepWithSkill      = "the with-skill answer failed"
	stepGradeBaseline  = "grading the baseline answer failed"
	stepGradeWithSkill = "grading the with-skill answer failed"
	stepFiles          = "a file of the case is missing"
)

var errInputMissing = errors.New("the input is missing")

func runCase(ctx context.Context, in Input, c agent.EvalCase, answers, graders Runner) (CaseResult, error) {
	fail := func(step string, err error) (CaseResult, error) {
		return CaseResult{}, &CaseError{ID: c.ID, Name: c.Name, Step: step, Err: err}
	}
	var files []File
	for _, p := range c.Files {
		text, ok := in.Inputs[p]
		if !ok {
			return fail(stepFiles, errInputMissing)
		}
		files = append(files, File{Name: p, Text: text})
	}
	baseRequest := Request{Task: TaskAnswer, System: in.System, Prompt: c.Prompt, Files: files}
	skillRequest := baseRequest
	skillRequest.Skill = in.SkillText

	done := CaseResult{ID: c.ID, Name: c.Name, Prompt: c.Prompt, Assertions: c.Assertions}
	var err error
	if done.Baseline, err = ask(ctx, answers, baseRequest); err != nil {
		return fail(stepBaseline, err)
	}
	if done.WithSkill, err = ask(ctx, answers, skillRequest); err != nil {
		return fail(stepWithSkill, err)
	}
	grade := func(answer string) Request {
		return Request{
			Task: TaskGrade, System: in.System, Prompt: c.Prompt, Files: files, Answer: answer,
			ExpectedOutput: c.ExpectedOutput, Assertions: c.Assertions,
		}
	}
	if done.BaselineGrades, err = askGrades(ctx, graders, grade(done.Baseline), len(c.Assertions)); err != nil {
		return fail(stepGradeBaseline, err)
	}
	if done.WithSkillGrades, err = askGrades(ctx, graders, grade(done.WithSkill), len(c.Assertions)); err != nil {
		return fail(stepGradeWithSkill, err)
	}
	return done, nil
}

// ask runs req and checks the answer: text, within its bound.
func ask(ctx context.Context, runner Runner, req Request) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	answer, err := runner.Run(ctx, req)
	if err != nil {
		return "", err
	}
	switch {
	case len(answer) > MaxAnswerBytes:
		return "", ErrAnswerTooLarge
	case !utf8.ValidString(answer):
		return "", ErrAnswerInvalid
	}
	return answer, nil
}

func askGrades(ctx context.Context, runner Runner, req Request, n int) ([]Grade, error) {
	text, err := ask(ctx, runner, req)
	if err != nil {
		return nil, err
	}
	return ParseGrades(text, n)
}
