package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/agent/eval"
)

const (
	codeEvalFailed = "agent_eval_failed"
	// evalResultsDir is where results go by default, in the plugin folder and never under agent/.
	evalResultsDir = ".ov/agent-evals"
	// runIDLayout names a run by the UTC time it started.
	runIDLayout = "20060102T150405Z"
)

var runNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type evalOptions struct {
	runner     string
	runnerArgs []string
	grader     string
	graderArgs []string
	skills     []string
	out        string
	run        string
	json       bool
}

func evalCommand(h hooks) *cobra.Command {
	var o evalOptions
	cmd := &cobra.Command{
		Use:   "eval [path]",
		Short: "Run the evals of the skills of a plugin with a runner command you name",
		Long: "For each case of each skill's evals.json, ask the runner command for an answer to the prompt alone " +
			"(the baseline) and for an answer with the text of the skill and its references added, then ask the " +
			"grader command, which is the runner unless --grader names another, to grade each answer against the " +
			"assertions of the case. Print one line for each skill: the assertions met by the baseline and by the " +
			"skill.\n\n" +
			"A command is run directly, never through a shell, once for each request: the request is one JSON " +
			"object on its standard input, and the answer is the text on its standard output. Give arguments with " +
			"--runner-arg and --grader-arg. The command gets the environment of this process, and ov adds nothing " +
			"to it. ov holds no key, reads no credential and opens no connection: the command is your tool, and " +
			"it picks the model.\n\n" +
			"The pack is checked first, as ov agent lint does, and is not run if it has an error. Results go to " +
			evalResultsDir + "/<skill>/<run>/ in the plugin folder, or to <skill>/<run>/ in the folder named by " +
			"--out, which must exist. Never under agent/: a run changes no file there. A run that fails writes " +
			"nothing.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			return runEvals(cmd, dir, o, h)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&o.runner, "runner", "", "Command that answers each request (required)")
	flags.StringArrayVar(&o.runnerArgs, "runner-arg", nil, "Argument for the runner command; repeat for more")
	flags.StringVar(&o.grader, "grader", "", "Command that grades each answer; the runner by default")
	flags.StringArrayVar(&o.graderArgs, "grader-arg", nil, "Argument for the grader command; repeat for more")
	flags.StringArrayVar(&o.skills, "skill", nil, "Run only this skill; repeat for more")
	flags.StringVar(&o.out, "out", "", "Folder for the results, which must exist, instead of "+evalResultsDir)
	flags.StringVar(&o.run, "run", "", "Name of the run folder; the UTC start time by default")
	flags.BoolVar(&o.json, "json", false, "Emit a JSON report")
	return cmd
}

// skillSummary is one skill's line of the report.
type skillSummary struct {
	Name       string `json:"name"`
	Assertions int    `json:"assertions"`
	Baseline   int    `json:"baseline_met"`
	WithSkill  int    `json:"with_skill_met"`
	Results    string `json:"results"`
}

func runEvals(cmd *cobra.Command, dir string, o evalOptions, h hooks) error {
	switch {
	case o.runner == "":
		return cliexit.Usage("--runner is required")
	case o.grader == "" && len(o.graderArgs) > 0:
		return cliexit.Usage("--grader-arg needs --grader")
	case o.run != "" && !runNamePattern.MatchString(o.run):
		return cliexit.Usage("--run must be 1 to 64 letters, digits, '.', '_' or '-', and start with a letter or digit")
	}
	pluginRoot, err := openPluginFolder(dir, h)
	if err != nil {
		return err
	}
	defer pluginRoot.Close()
	pack, err := loadAgentPack(cmd, dir, pluginRoot)
	if err != nil {
		return err
	}
	skills, err := selectSkills(pack, o.skills)
	if err != nil {
		return err
	}
	outRoot, base, display, err := openResults(pluginRoot, dir, o.out)
	if err != nil {
		return err
	}
	if outRoot != pluginRoot {
		defer outRoot.Close()
	}

	answers := eval.ExecRunner{Program: o.runner, Args: o.runnerArgs}
	var graders eval.Runner = answers
	if o.grader != "" {
		graders = eval.ExecRunner{Program: o.grader, Args: o.graderArgs}
	}
	results := make([]*eval.Result, 0, len(skills))
	for _, skill := range skills {
		result, runErr := evalSkill(cmd.Context(), pluginRoot, skill, answers, graders)
		if runErr != nil {
			return runErr
		}
		results = append(results, result)
	}

	run := o.run
	if run == "" {
		now := time.Now
		if h.now != nil {
			now = h.now
		}
		run = now().UTC().Format(runIDLayout)
	}
	if err = writeResults(outRoot, h, base, run, results); err != nil {
		return err
	}
	summaries := make([]skillSummary, 0, len(results))
	for _, result := range results {
		counts := result.Counts()
		summaries = append(summaries, skillSummary{
			Name: result.Skill, Assertions: counts.Assertions, Baseline: counts.Baseline, WithSkill: counts.WithSkill,
			Results: filepath.ToSlash(filepath.Join(display, result.Skill, run)),
		})
	}
	if err = writeSummaries(cmd, summaries, o.json); err != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	return nil
}

// loadAgentPack loads the pack that plugin.yaml declares, as ov agent lint does, and refuses a pack with an
// error: the findings are printed and nothing is run.
func loadAgentPack(cmd *cobra.Command, dir string, root *os.Root) (agent.Pack, error) {
	data, _, err := readManifest(root, codeEvalFailed)
	if err != nil {
		return agent.Pack{}, err
	}
	meta, err := decodeManifest(data)
	if err != nil {
		return agent.Pack{}, err
	}
	if meta.Agent == nil {
		return agent.Pack{}, errNoAgent()
	}
	pack, findings := agent.LoadDir(dir, *meta.Agent, meta.ID)
	if agent.HasErrors(findings) {
		if err = writeFindings(cmd.OutOrStdout(), findings); err != nil {
			return agent.Pack{}, cliexit.Exit(cliexit.StatusFailure)
		}
		return agent.Pack{}, cliexit.Exit(cliexit.StatusInvalid)
	}
	return pack, nil
}

// selectSkills returns the skills of pack that have evals, or only the ones named.
func selectSkills(pack agent.Pack, names []string) ([]agent.Skill, error) {
	for _, name := range names {
		if !slices.ContainsFunc(pack.Skills, func(s agent.Skill) bool { return s.Name == name }) {
			return nil, cliexit.Usage("the pack has no skill named " + shown(name))
		}
	}
	var skills []agent.Skill
	for _, skill := range pack.Skills {
		if skill.Evals != nil && (len(names) == 0 || slices.Contains(names, skill.Name)) {
			skills = append(skills, skill)
		}
	}
	if len(skills) == 0 {
		return nil, cliexit.Fail(cliexit.StatusInvalid, "no_evals", "no skill of the pack has an evals file")
	}
	return skills, nil
}

// openResults opens the folder the results go into and returns it with the slash path of the folder of results
// inside it and the path to show. By default it is the plugin folder, which is already open. A folder named by
// out must exist and may not be the agent folder or inside it.
func openResults(pluginRoot *os.Root, dir, out string) (*os.Root, string, string, error) {
	if out == "" {
		return pluginRoot, evalResultsDir, filepath.Join(dir, filepath.FromSlash(evalResultsDir)), nil
	}
	root, err := os.OpenRoot(out)
	if err != nil {
		return nil, "", "", cliexit.Fail(cliexit.StatusFailure, codeEvalFailed, "the --out folder cannot be opened")
	}
	inside, err := insideAgentFolder(dir, out)
	if err != nil || inside {
		root.Close()
		if err != nil {
			return nil, "", "", cliexit.Fail(cliexit.StatusFailure, codeEvalFailed, "the --out folder cannot be checked")
		}
		return nil, "", "", cliexit.Usage("--out must not be the agent folder or a folder inside it")
	}
	return root, ".", out, nil
}

// insideAgentFolder reports whether out is the agent folder of the plugin in dir or a folder inside it, once
// links are followed.
func insideAgentFolder(dir, out string) (bool, error) {
	agentPath, err := resolve(filepath.Join(dir, agentFolder))
	if err != nil {
		return false, err
	}
	outPath, err := resolve(out)
	if err != nil {
		return false, err
	}
	rel, err := filepath.Rel(agentPath, outPath)
	if err != nil {
		return false, err
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}

// resolve returns the absolute path of p with every link followed.
func resolve(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// evalSkill runs the evals of one skill. Everything it reads is what the loader kept and checked; the text of
// each reference is read again and must match the digest the loader gave.
func evalSkill(
	ctx context.Context, pluginRoot *os.Root, skill agent.Skill, answers, graders eval.Runner,
) (*eval.Result, error) {
	refs, err := eval.ReadReferences(pluginRoot.FS(), skill)
	if err != nil {
		return nil, cliexit.Fail(cliexit.StatusFailure, codeEvalFailed, shown(err.Error()))
	}
	system, err := eval.System(skill.Evals)
	if err != nil {
		return nil, cliexit.Fail(cliexit.StatusFailure, codeEvalFailed, shown(err.Error()))
	}
	result, err := eval.Run(ctx, eval.Input{
		Name: skill.Name, SkillSHA256: skill.SHA256, SkillText: eval.SkillText(skill, refs), System: system,
		Cases: skill.Evals.Cases, Inputs: skill.Evals.Inputs,
	}, answers, graders)
	if err != nil {
		return nil, cliexit.Fail(cliexit.StatusFailure, codeEvalFailed, describe(skill.Name, err))
	}
	return result, nil
}

// describe words a failed run. It names the skill and the case, and the cause only when it is one of the fixed
// sentences of the eval package: it never holds a byte that a runner wrote.
func describe(skill string, err error) string {
	var failure *eval.CaseError
	text := "skill " + skill + ": " + shown(err.Error())
	if !errors.As(err, &failure) {
		if errors.Is(err, context.Canceled) {
			return text + ": interrupted"
		}
		return text
	}
	switch cause := failure.Unwrap(); {
	case errors.Is(cause, eval.ErrRunnerFailed), errors.Is(cause, eval.ErrAnswerInvalid),
		errors.Is(cause, eval.ErrAnswerTooLarge), errors.Is(cause, eval.ErrGradeInvalid):
		return text + ": " + cause.Error()
	case errors.Is(cause, context.Canceled):
		return text + ": interrupted"
	}
	return text
}

// writeResults writes the result files of every skill under base/<skill>/<run>/ in root. Every folder and file it
// makes is recorded; a failure removes those, and only those that are still what it made.
func writeResults(root *os.Root, h hooks, base, run string, results []*eval.Result) error {
	c := &creator{root: root, h: h}
	if err := writeRuns(c, base, run, results); err != nil {
		c.rollback()
		var failure *cliexit.Error
		if errors.As(err, &failure) {
			return failure
		}
		return cliexit.Fail(cliexit.StatusFailure, codeEvalFailed, shown(err.Error()))
	}
	return nil
}

func writeRuns(c *creator, base, run string, results []*eval.Result) error {
	for _, result := range results {
		files, err := result.Files()
		if err != nil {
			return err
		}
		skillDir := path.Join(base, result.Skill)
		if err = c.ensureDir(skillDir); err != nil {
			return err
		}
		runDir := path.Join(skillDir, run)
		if err = c.mkdir(runDir); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return cliexit.Fail(cliexit.StatusFailure, codeEvalFailed,
					fmt.Sprintf("the run %s of the skill already exists", run))
			}
			return err
		}
		for _, f := range files {
			if err = c.createFile(path.Join(runDir, f.Name), f.Data); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeSummaries(cmd *cobra.Command, summaries []skillSummary, jsonOutput bool) error {
	out := cmd.OutOrStdout()
	if jsonOutput {
		return json.NewEncoder(out).Encode(struct {
			Skills []skillSummary `json:"skills"`
		}{Skills: summaries})
	}
	for _, s := range summaries {
		if _, err := fmt.Fprintf(out, "%s: %d assertions, baseline %d met, with skill %d met\n  results: %s\n",
			s.Name, s.Assertions, s.Baseline, s.WithSkill, shown(s.Results)); err != nil {
			return err
		}
	}
	return nil
}
