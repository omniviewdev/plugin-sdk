package cli

import (
	"encoding/json"
	strictjson "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/internal/scaffold"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
)

const (
	maxInterchangeBytes = 1 << 20
	maxImportIDLength   = 64
	interchangeOwner    = "ov"
	formatDTCG          = "dtcg"
	formatVSCode        = "vscode"
	issueUnmapped       = "unmapped"

	rgbChannels  = 3
	rgbaChannels = 4
	colorByteMax = 255
	shortRGBLen  = 1 + rgbChannels
	shortRGBALen = 1 + rgbaChannels
	hexRGBLen    = 1 + 2*rgbChannels
	hexRGBALen   = 1 + 2*rgbaChannels
)

var importIDBreak = regexp.MustCompile(`[^a-z0-9]+`)

type interchangeIssue struct {
	path, kind, message string
}

type importIdentity struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Variant  string `json:"variant"`
	Scheme   string `json:"scheme"`
	Contrast string `json:"contrast,omitempty"`
}

func addInterchangeCommands(root *cobra.Command) {
	root.AddCommand(importCommand(), exportCommand())
}

type importOptions struct {
	format, out, base, id string
}

func importCommand() *cobra.Command {
	var options importOptions
	cmd := &cobra.Command{
		Use:   "import <file>",
		Short: "Convert local DTCG or VS Code colors into a theme family",
		Long:  "Convert local DTCG or VS Code colors into a theme family. VS Code imports and DTCG imports with --base require Node.js on PATH.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return importTheme(cmd, args[0], options)
		},
	}
	cmd.Flags().StringVar(&options.format, "format", formatDTCG, "input format: dtcg or vscode")
	cmd.Flags().StringVarP(&options.out, "out", "o", "-", "write family to a new file (or - for stdout)")
	cmd.Flags().StringVar(&options.base, "base", "", "built-in theme to inherit from")
	cmd.Flags().StringVar(&options.id, "id", "", "override the imported family ID")
	return cmd
}

func importTheme(cmd *cobra.Command, input string, options importOptions) error {
	if options.format != formatDTCG && options.format != formatVSCode {
		return cliexit.Usage("import format must be dtcg or vscode")
	}
	if cmd.Flags().Changed("id") && !theme.ValidID(options.id) {
		return cliexit.Usage("--id must be a lowercase theme ID starting with a letter")
	}
	data, err := readInterchangeInput(input)
	if err != nil {
		var fileErr *os.PathError
		if errors.As(err, &fileErr) {
			return cliexit.Fail(cliexit.StatusFailure, "theme_import", err.Error())
		}
		return cliexit.Fail(cliexit.StatusInvalid, "theme_import", err.Error())
	}

	var output []byte
	var issues []interchangeIssue
	if options.format == formatDTCG {
		output, issues, err = importDTCG(cmd.Context(), input, data, options.base, options.id)
	} else {
		output, issues, err = importVSCode(cmd.Context(), input, data, options.base, options.id)
	}
	if reportErr := writeInterchangeIssues(cmd.ErrOrStderr(), input, issues); reportErr != nil {
		return cliexit.Exit(cliexit.StatusFailure)
	}
	if err != nil {
		var failure *cliexit.Error
		if errors.As(err, &failure) {
			return err
		}
		return cliexit.Fail(cliexit.StatusInvalid, "theme_import", fmt.Sprintf("%q: %v", input, err))
	}
	return writeInterchangeOutput(cmd, options.out, output)
}

func writeInterchangeIssues(out io.Writer, input string, issues []interchangeIssue) error {
	slices.SortStableFunc(issues, func(a, b interchangeIssue) int { return strings.Compare(a.path, b.path) })
	for _, issue := range issues {
		if _, err := fmt.Fprintf(out, "%q: %q: %s: %s\n", input, issue.path, issue.kind, issue.message); err != nil {
			return err
		}
	}
	return nil
}

func exportCommand() *cobra.Command {
	var format, out, selected string
	cmd := &cobra.Command{
		Use:   "export <builtin-id|family-path|plugin-dir>",
		Short: "Export one compiled palette as DTCG color tokens",
		Long:  "Export one compiled palette as DTCG color tokens. " + nodeRequirement,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != formatDTCG {
				return cliexit.Usage("export format must be dtcg")
			}
			variant, err := resolveExportVariant(cmd, args[0], selected)
			if err != nil {
				return err
			}
			data, err := exportDTCG(variant)
			if err != nil {
				return cliexit.Fail(cliexit.StatusInvalid, "theme_export", err.Error())
			}
			return writeInterchangeOutput(cmd, out, data)
		},
	}
	cmd.Flags().StringVar(&format, "format", formatDTCG, "output format: dtcg")
	cmd.Flags().StringVarP(&out, "out", "o", "-", "write tokens to a new file (or - for stdout)")
	cmd.Flags().StringVar(&selected, "variant", "", "variant ID or family/variant when exporting a family or plugin")
	return cmd
}

func resolveExportVariant(cmd *cobra.Command, source, selected string) (CompiledVariant, error) {
	if isBuiltinReference(source) {
		if selected != "" {
			return CompiledVariant{}, cliexit.Usage("--variant requires a family file or plugin directory")
		}
		variant, err := compileBuiltin(cmd.Context(), source)
		if err != nil {
			return CompiledVariant{}, interchangeCompilerError(err)
		}
		return variant, nil
	}
	result, err := compilePath(cmd.Context(), source)
	if err != nil {
		return CompiledVariant{}, interchangeCompilerError(err)
	}
	if result.Failed() {
		return CompiledVariant{}, invalidSource(cmd, result.Findings)
	}
	return selectExportVariant(result.Variants, source, selected)
}

func isBuiltinReference(source string) bool {
	if !theme.ValidID(source) {
		return false
	}
	_, err := os.Stat(source)
	return errors.Is(err, os.ErrNotExist)
}

func selectExportVariant(variants []CompiledVariant, source, selected string) (CompiledVariant, error) {
	if selected == "" {
		if len(variants) != 1 {
			return CompiledVariant{}, cliexit.Usage("select one variant with --variant")
		}
		return variants[0], nil
	}
	var match *CompiledVariant
	for i := range variants {
		variant := &variants[i]
		if selected != variant.ID && selected != variant.Family+"/"+variant.ID {
			continue
		}
		if match != nil {
			return CompiledVariant{}, cliexit.Usage("variant ID is ambiguous; select --variant <family>/<variant>")
		}
		match = variant
	}
	if match == nil {
		return CompiledVariant{}, cliexit.Fail(
			cliexit.StatusInvalid, "theme_export", fmt.Sprintf("no variant %q in %q", selected, source))
	}
	return *match, nil
}

func readInterchangeInput(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readBundleMember(root, filepath.Base(path), maxInterchangeBytes)
}

func writeInterchangeOutput(cmd *cobra.Command, path string, data []byte) error {
	if path == "-" {
		if _, err := cmd.OutOrStdout().Write(data); err != nil {
			return cliexit.Exit(cliexit.StatusFailure)
		}
		return nil
	}
	folder, name := filepath.Split(path)
	if name == "" {
		return cliexit.Fail(cliexit.StatusFailure, "theme_output", "output path must name a file")
	}
	if folder == "" {
		folder = "."
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return cliexit.Fail(cliexit.StatusFailure, "theme_output", err.Error())
	}
	defer root.Close()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, publicFileMode)
	if err != nil {
		return cliexit.Fail(cliexit.StatusFailure, "theme_output", err.Error())
	}
	info, err := file.Stat()
	if err == nil {
		_, err = file.Write(data)
	}
	if outputErr := errors.Join(err, file.Close()); outputErr != nil {
		scaffold.RemoveIfSame(root, name, info)
		return cliexit.Fail(cliexit.StatusFailure, "theme_output", outputErr.Error())
	}
	return nil
}

func parseInterchangeObject(data []byte) (map[string]any, error) {
	var doc map[string]any
	if err := strictjson.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, errors.New("expected a JSON object")
	}
	return doc, nil
}

func interchangeString(doc map[string]any, key string) (string, error) {
	value, set := doc[key]
	if !set {
		return "", nil
	}
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%q must be a nonblank string", key)
	}
	return text, nil
}

func newImportFamily(source string, identity importIdentity, id, base string, colors map[string]string) authorFamily {
	if identity.Name == "" {
		file := filepath.Base(source)
		identity.Name = strings.TrimSuffix(file, filepath.Ext(file))
		identity.Name = strings.TrimSuffix(identity.Name, "-color-theme")
	}
	if id == "" {
		id = identity.ID
	}
	if id == "" {
		id = strings.Trim(importIDBreak.ReplaceAllString(strings.ToLower(identity.Name), "-"), "-")
		if id == "" || id[0] < 'a' || id[0] > 'z' {
			id = "theme-" + id
		}
		id = strings.TrimRight(id[:min(len(id), maxImportIDLength)], "-")
	}
	if identity.Variant == "" {
		identity.Variant = identity.Scheme
		if identity.Contrast == contrastHigh {
			identity.Variant = "hc-" + identity.Scheme
		}
	}
	variant := newAuthorVariant(identity.Variant, identity.Name, identity.Scheme, identity.Contrast)
	variant.Colors = colors
	if base != "" {
		variant.Extends = "builtin:" + base
	}
	return newAuthorFamily(id, identity.Name, []authorVariant{variant})
}

func encodeInterchange(data any) ([]byte, error) {
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func interchangeCompilerError(err error) error {
	var failure *cliexit.Error
	if errors.As(err, &failure) {
		return err
	}
	return cliexit.Fail(cliexit.StatusFailure, "theme_compiler", err.Error())
}

func interchangeLintErrors(findings []LintFinding) string {
	var message strings.Builder
	for _, finding := range findings {
		if finding.Severity != severityError {
			continue
		}
		if message.Len() != 0 {
			message.WriteString("; ")
		}
		message.WriteString(finding.Rule)
		message.WriteString(": ")
		message.WriteString(finding.Message)
	}
	return message.String()
}

func jsonPointer(prefix string, path ...string) string {
	size := len(prefix)
	for _, segment := range path {
		size += 1 + len(segment)
	}

	var pointer strings.Builder
	pointer.Grow(size)
	pointer.WriteString(prefix)
	for _, segment := range path {
		pointer.WriteByte('/')
		writePointerSegment(&pointer, segment)
	}
	return pointer.String()
}

func writePointerSegment(pointer *strings.Builder, segment string) {
	for {
		i := strings.IndexAny(segment, "~/")
		if i < 0 {
			pointer.WriteString(segment)
			return
		}
		pointer.WriteString(segment[:i])
		if segment[i] == '~' {
			pointer.WriteString("~0")
		} else {
			pointer.WriteString("~1")
		}
		segment = segment[i+1:]
	}
}
