package agent

import (
	"errors"
	"io"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/manifestschema"
)

const (
	fence    = "---"
	fenceRow = fence + "\n"
	strTag   = "!!str"
	boolTag  = "!!bool"
	pairSize = 2
)

// frontMatter is the YAML between the fences at the top of a file.
type frontMatter struct {
	yaml string
	// body is the text after the closing fence, and bodyLine its first line.
	body     string
	bodyLine int
}

// hasFrontMatter reports whether the first line of text is a fence.
func hasFrontMatter(text string) bool {
	return text == fence || strings.HasPrefix(text, fenceRow)
}

// splitFrontMatter finds the closing fence: the first line after the opening
// one that is exactly "---". The front matter, fences included, is at most
// MaxFrontMatterBytes.
func splitFrontMatter(c *findings, file, text string) (frontMatter, bool) {
	if !hasFrontMatter(text) {
		c.errorf(file, 1, RuleFrontMatter, "the file must start with front matter between %s lines", fence)
		return frontMatter{}, false
	}
	rest := text[len(fenceRow):]
	end := -1
	switch {
	case strings.HasPrefix(rest, fenceRow) || rest == fence:
		end = 0
	default:
		if at := strings.Index(rest, "\n"+fenceRow); at >= 0 {
			end = at + 1
		} else if strings.HasSuffix(rest, "\n"+fence) {
			end = len(rest) - len(fence)
		}
	}
	if end < 0 {
		c.errorf(file, 1, RuleFrontMatter, "the front matter has no closing %s line", fence)
		return frontMatter{}, false
	}
	bodyAt := min(len(fenceRow)+end+len(fenceRow), len(text))
	if bodyAt > MaxFrontMatterBytes {
		c.errorf(file, 1, RuleFrontMatter, "the front matter must be at most %d bytes", MaxFrontMatterBytes)
		return frontMatter{}, false
	}
	return frontMatter{
		yaml:     rest[:end],
		body:     text[bodyAt:],
		bodyLine: strings.Count(text[:bodyAt], "\n") + 1,
	}, true
}

// fileLine turns a line of the front matter into a line of the file: the
// opening fence is the file's first line.
func fileLine(yamlLine int) int { return yamlLine + 1 }

// parseFrontMatter decodes one YAML mapping and walks it against the key table
// of the front matter type, as plugin.yaml is walked: an unknown key fails
// with its line, and anchors, aliases, merge keys and tags are refused.
func parseFrontMatter(c *findings, file string, fm frontMatter, keys *manifestschema.Table) (*yaml.Node, bool) {
	decoder := yaml.NewDecoder(strings.NewReader(fm.yaml))
	var document, extra yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			c.errorf(file, 1, RuleFrontMatter, "the front matter is empty")
		} else {
			c.errorf(file, fileLine(yamlErrorLine(err)), RuleFrontMatter, "the front matter is not valid YAML")
		}
		return nil, false
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		c.errorf(file, fileLine(root.Line), RuleFrontMatter, "the front matter must be a mapping")
		return nil, false
	}
	if _, err := keys.Check(root); err != nil {
		line := 1
		var nodeErr *manifestschema.NodeError
		if errors.As(err, &nodeErr) {
			line = nodeErr.Line
		}
		_, diagnostic, _ := strings.Cut(err.Error(), ": ")
		rule := RuleFrontMatter
		if errors.Is(err, manifestschema.ErrUnknownKey) {
			rule = RuleUnknownKey
		}
		c.errorf(file, fileLine(line), rule, "front matter: %s", diagnostic)
		return nil, false
	}
	switch err := decoder.Decode(&extra); {
	case err == nil:
		c.errorf(file, fileLine(extra.Line), RuleFrontMatter, "the front matter holds a second YAML document")
		return nil, false
	case !errors.Is(err, io.EOF):
		c.errorf(file, fileLine(yamlErrorLine(err)), RuleFrontMatter, "the front matter is not valid YAML")
		return nil, false
	}
	return root, true
}

// yamlErrorLine reads the line yaml.v3 puts in a syntax error, or 1.
func yamlErrorLine(err error) int {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(err.Error(), "yaml: "), "line ")
	if !ok {
		return 1
	}
	number, _, _ := strings.Cut(rest, ":")
	line, convErr := strconv.Atoi(number)
	if convErr != nil || line < 1 {
		return 1
	}
	return line
}

// stringValue returns the text of a string scalar. yaml.v3 would turn a number
// or a null into text, so the tag is checked on the node.
func stringValue(node *yaml.Node) (string, bool) {
	if node.Kind != yaml.ScalarNode || node.ShortTag() != strTag {
		return "", false
	}
	return node.Value, true
}

func boolValue(node *yaml.Node) (bool, bool) {
	if node.Kind != yaml.ScalarNode || node.ShortTag() != boolTag {
		return false, false
	}
	var value bool
	if err := node.Decode(&value); err != nil {
		return false, false
	}
	return value, true
}
