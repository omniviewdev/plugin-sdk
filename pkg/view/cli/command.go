// Package cli implements the view commands of ov.
package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

// maxRead is the most files that one check reads. A plugin has at most view.MaxViews, which Check says: this bounds
// what is read of a folder that holds far more.
const maxRead = 4 * view.MaxViews

// The layout of the columns of what a sample has.
const (
	tabWidth  = 8
	columnGap = 2
)

// NewCommand returns the view command tree. Commands return *cliexit.Error values, which the ov binary renders.
func NewCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "view",
		Short: "Check the view files of a plugin and write their schema",
		Long: "Check the view files of a plugin and write their JSON Schema.\n\n" +
			"Exit status: 0 success, 1 invalid input, 2 command usage, 5 tool or I/O failure.",
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SetFlagErrorFunc(cliexit.FlagError)
	root.AddCommand(checkCommand(), schemaCommand())
	return root
}

func checkCommand() *cobra.Command {
	var object string
	var asJSON, values bool
	command := &cobra.Command{
		Use:   "check [file or folder]...",
		Short: "Say all that is wrong with the view files of a plugin",
		Long: "Check view files, by default those of the folder views: every .yaml and .yml file of a folder that is " +
			"named. The problems of a file are said at once, with file, line, place and what to write, at most 64 of " +
			"them. A fault of the YAML itself, such as an anchor or a repeated key, is said one at a time.\n\n" +
			"With --object, a sample object of the type, in YAML or JSON, each path " +
			"of a view also says what the sample has there: its shape and the first 40 characters of its value, or " +
			"with --values the whole value. A value that may be secret is (hidden) either way. A path that the " +
			"sample has nothing at is no error. A sample whose apiVersion and kind are those of another type, or that " +
			"has nothing at any path, is one.\n\n" +
			"Omniview draws a view only of a plugin's own types yet: a provider that names another plugin is warned of, " +
			"by the nearest plugin.yaml above the views.\n\n" +
			"The check is offline: it cannot tell whether a type exists, and warns of it unless the apiVersion and kind " +
			"of a sample confirm it. A warning fails nothing.\n\n" +
			"Exit status: 0 no error, 1 errors, 2 command usage, 5 a file cannot be read.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("object") && object == "" {
				return cliexit.Usage("--object is empty")
			}
			if values && object == "" {
				return cliexit.Usage("--values shows what a sample has: give --object")
			}
			if len(args) == 0 {
				args = []string{"views"}
			}
			report, err := check(args, object, values)
			if err != nil {
				return err
			}
			if asJSON {
				encoder := json.NewEncoder(cmd.OutOrStdout())
				encoder.SetIndent("", "  ")
				encoder.SetEscapeHTML(false)
				err = encoder.Encode(report)
			} else {
				err = writeText(cmd.OutOrStdout(), report)
			}
			switch {
			case err != nil:
				return cliexit.Exit(cliexit.StatusFailure)
			case report.Errors > 0:
				return cliexit.Exit(cliexit.StatusInvalid)
			}
			return nil
		},
	}
	command.Flags().StringVar(&object, "object", "", "a sample object in YAML or JSON: say what it has at each path")
	command.Flags().BoolVar(&values, "values", false, "with --object, show each value whole")
	command.Flags().BoolVar(&asJSON, "json", false, "write one JSON document")
	return command
}

func schemaCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "schema [file]",
		Short: "Write the JSON Schema of a view file, for an editor",
		Long: "Write the JSON Schema of a view file to a file, or to standard output. Point an editor at it with a first " +
			"line of the view file:\n\n  # yaml-language-server: $schema=<path of the schema>",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			schema, err := view.Schema()
			if err != nil {
				return cliexit.Fail(cliexit.StatusFailure, "schema", err.Error())
			}
			if len(args) == 0 {
				_, err = cmd.OutOrStdout().Write(schema)
			} else {
				err = os.WriteFile(args[0], schema, 0o644) //nolint:gosec,mnd // An editor reads it, as any source file.
			}
			if err != nil {
				return cliexit.Fail(cliexit.StatusFailure, "io", err.Error())
			}
			return nil
		},
	}
}

type finding struct {
	Severity string `json:"severity"`
	view.Issue
}

type value struct {
	File string `json:"file"`
	view.Reading
}

type report struct {
	Findings []finding `json:"findings"`
	Values   []value   `json:"values,omitempty"`
	// NotCompared are the views of a set that the sample is not of the type of.
	NotCompared []string `json:"notCompared,omitempty"`
	Views       int      `json:"views"`
	Errors      int      `json:"errors"`
	Warnings    int      `json:"warnings"`
}

// usualType is how a catalog mostly writes the id of a type: a name in a namespace, such as <namespace>:<name>, or a
// plain word. Nothing says that it must.
var usualType = regexp.MustCompile(`^([a-z][a-z0-9_.-]*(::?[A-Za-z0-9_./-]+)+|[A-Za-z][A-Za-z0-9_-]*)$`)

// unchecked warns that nothing here says whether there is such a type as the view's.
func (r *report) unchecked(file, resourceType string) {
	issue := view.Issue{
		File: file, Path: "/type", Message: "Not checked: the type.",
		Hint: "Compare it with the plugin's catalog: this check is offline.",
	}
	if !usualType.MatchString(resourceType) {
		issue.Message = "Not checked: the type, which is not written as namespace:name or a plain word."
		issue.Hint = "Write it as the plugin's catalog does."
	}
	r.warn(issue)
}

func (r *report) warn(issue view.Issue) {
	r.Findings = append(r.Findings, finding{Severity: "warning", Issue: issue})
	r.Warnings++
}

// add puts an issue among the findings and counts it, with those that it says were left out.
func (r *report) add(issue view.Issue) {
	r.Findings = append(r.Findings, finding{Severity: "error", Issue: issue})
	r.Errors += max(1, issue.More)
}

func check(paths []string, object string, wholeValues bool) (report, error) {
	files, err := readViews(paths)
	if err != nil {
		return report{}, err
	}
	var sample view.Object
	if object != "" {
		data, readErr := readRegular(object, view.MaxObjectBytes)
		if readErr != nil {
			return report{}, cliexit.Fail(cliexit.StatusFailure, "io", readErr.Error())
		}
		if sample, err = view.ParseObject(data); err != nil {
			return report{}, cliexit.Fail(cliexit.StatusInvalid, "object", printable(object)+": "+err.Error())
		}
		sample.WholeValues = wholeValues
	}
	owners := owners(files)
	results, issues := view.Check(oneOf(owners), files)
	out := report{Findings: []finding{}, Views: len(files)}
	for _, issue := range issues {
		out.add(issue)
	}
	for i := range results {
		if issue, foreign := view.Foreign(owners[i], results[i].View); foreign {
			issue.File = files[i].Name
			out.warn(issue)
		}
	}
	confirmed := make([]bool, len(results))
	if object != "" {
		confirmed = out.compare(sample, files, results)
	}
	for i := range results {
		if results[i].View.Type != "" && !confirmed[i] {
			out.unchecked(files[i].Name, results[i].View.Type)
		}
	}
	return out, nil
}

// maxManifest is the most bytes that are read of a plugin.yaml.
const maxManifest = 256 << 10

// manifestFolders is how far above a view file its plugin.yaml is looked for: its folder and those above it.
const manifestFolders = 5

// owners is, for each file, the id of the plugin of the nearest plugin.yaml in its folder or above it, or empty where
// there is none or it does not load.
func owners(files []view.File) []string {
	found := map[string]string{}
	of := func(folder string) string {
		if id, seen := found[folder]; seen {
			return id
		}
		var id string
		at := folder
		for range manifestFolders {
			data, err := readRegular(filepath.Join(at, "plugin.yaml"), maxManifest)
			if errors.Is(err, fs.ErrNotExist) {
				at = filepath.Join(at, "..")
				continue
			}
			var manifest config.PluginMeta
			if err == nil && manifest.Load(bytes.NewReader(data)) == nil {
				id = manifest.ID
			}
			break
		}
		found[folder] = id
		return id
	}
	out := make([]string, len(files))
	for i, file := range files {
		out[i] = of(filepath.Dir(filepath.FromSlash(file.Name)))
	}
	return out
}

// oneOf is the id that all of ids are, or empty.
func oneOf(ids []string) string {
	if len(slices.Compact(slices.Clone(ids))) == 1 {
		return ids[0]
	}
	return ""
}

// compare reads each view against the sample, and says of which views the sample confirms the type. A view whose type
// the sample is not of is an error, but where the sample is one of another view of the set: that view is then left out.
// A plugin has one view of a type, so a sample that confirms the type of one view is of no other.
func (r *report) compare(sample view.Object, files []view.File, results []view.Result) []bool {
	readings := make([][]view.Reading, len(results))
	unfit := make([]*view.Unfit, len(results))
	confirmed := make([]bool, len(results))
	fits := false
	for i := range results {
		readings[i] = sample.Read(results[i].View)
		unfit[i] = sample.Unfit(results[i].View, readings[i])
		confirmed[i] = sample.Confirms(results[i].View)
		fits = fits || unfit[i] == nil && results[i].View.Type != ""
	}
	known := slices.Contains(confirmed, true)
	for i := range results {
		name := files[i].Name
		if known && !confirmed[i] && results[i].View.Type != "" || unfit[i] != nil && unfit[i].MayBeOther && fits {
			r.NotCompared = append(r.NotCompared, name)
			continue
		}
		if unfit[i] != nil {
			issue := unfit[i].Issue
			issue.File = name
			r.add(issue)
		}
		for _, reading := range readings[i] {
			r.Values = append(r.Values, value{File: name, Reading: reading})
			if reading.Refused {
				r.add(view.Issue{
					File: name, Path: reading.Path,
					Message: "A path has no index, and what is there in the sample is a list.",
					Hint:    "Name members of objects only. A table shows what a list holds.",
				})
			}
		}
	}
	return confirmed
}

// readViews reads the files that paths name, and the view files of the folders among them.
func readViews(paths []string) ([]view.File, error) {
	var names []string
	seen := map[string]bool{}
	add := func(name string) {
		if name = filepath.Clean(name); !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, cliexit.Fail(cliexit.StatusFailure, "io", err.Error())
		}
		if !info.IsDir() {
			add(path)
			continue
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, cliexit.Fail(cliexit.StatusFailure, "io", err.Error())
		}
		for _, entry := range entries {
			name := entry.Name()
			if ext := filepath.Ext(name); !entry.IsDir() && !strings.HasPrefix(name, ".") &&
				(ext == ".yaml" || ext == ".yml") {
				add(filepath.Join(path, name))
			}
		}
	}
	switch {
	case len(names) == 0:
		return nil, cliexit.Fail(cliexit.StatusInvalid, "view",
			"there is no view file here: name a .yaml file or a folder that holds one")
	case len(names) > maxRead:
		return nil, cliexit.Fail(cliexit.StatusInvalid, "view", "there are more than "+strconv.Itoa(maxRead)+
			" files here, and a plugin has at most "+strconv.Itoa(view.MaxViews)+" views: name the folder of the views")
	}
	files := make([]view.File, len(names))
	for i, name := range names {
		data, err := readRegular(name, view.MaxFileBytes)
		if err != nil {
			return nil, cliexit.Fail(cliexit.StatusFailure, "io", err.Error())
		}
		files[i] = view.File{Name: filepath.ToSlash(name), Data: data}
	}
	return files, nil
}

// readRegular reads a file of at most limit bytes, and one byte more of a longer one, which the reader of its content
// refuses.
func readRegular(path string, limit int) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	// A pipe or a device would be waited on without end.
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: path, Err: errors.New("not a regular file")}
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, int64(limit)+1))
}

// writeText writes the findings, one line each as ov plugin check writes them, then what the sample has at each path,
// in columns, and the verdict.
func writeText(out io.Writer, r report) error {
	var text strings.Builder
	for _, f := range r.Findings {
		at := f.File
		if f.Line > 0 {
			at += ":" + strconv.Itoa(f.Line)
		}
		if at != "" {
			text.WriteString(printable(at) + ": ")
		}
		text.WriteString(f.Severity + ": ")
		if f.Path != "" {
			text.WriteString(f.Path + ": ")
		}
		text.WriteString(printable(f.Message))
		if f.Hint != "" {
			text.WriteString(" Fix: " + printable(f.Hint))
		}
		text.WriteByte('\n')
	}
	columns := tabwriter.NewWriter(&text, 0, tabWidth, columnGap, ' ', 0)
	for _, v := range r.Values {
		var has string
		switch v.State {
		case view.StatePresent:
			has = strings.TrimLeft(v.Value+"  "+v.Note, " ")
		case view.StateAbsent:
			has = "nothing there"
			if v.Note != "" {
				has += "  " + v.Note
			}
		case view.StateUnknown:
			has = "not known: " + v.Note
		case view.StateHidden:
			has = strings.TrimRight("(hidden)  "+v.Note, " ")
		}
		// No cell of a row holds a tab, which would end its column: a value is escaped and the others are printable.
		if _, err := io.WriteString(columns,
			printable(v.File)+"\t"+v.Path+"\t"+printable(string(v.Pointer))+"\t"+has+"\n"); err != nil {
			return err
		}
	}
	if err := columns.Flush(); err != nil {
		return err
	}
	for _, name := range r.NotCompared {
		text.WriteString("not compared: " + printable(name) + ", the sample is not of its type\n")
	}
	verdict := "ok"
	if r.Errors > 0 {
		verdict = "failed"
	}
	text.WriteString(verdict + " · " + counted(r.Views, "view") + ", " + counted(r.Errors, "error") + ", " +
		counted(r.Warnings, "warning") + "\n")
	_, err := io.WriteString(out, text.String())
	return err
}

func counted(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return strconv.Itoa(n) + " " + noun
}

// printable keeps a name of a file from writing anything to a terminal but itself.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}
