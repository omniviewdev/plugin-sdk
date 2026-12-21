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
	// maxFrontMatterDepth bounds the nesting of front matter, the root
	// mapping at depth one. A prompt needs five: root, arguments, an
	// argument, types, a type.
	maxFrontMatterDepth = 8
	// maxFrontMatterNodes bounds the nodes of front matter, keys included.
	maxFrontMatterNodes = 1024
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
	if !strings.HasPrefix(text, fenceRow) {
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

// parseFrontMatter reads one YAML mapping. Before the parser runs, a YAML
// directive (a line starting with %) is refused, so no %TAG is expanded; the
// parser's tree is bounded by MaxFrontMatterBytes. Before any value is read,
// plainNodes refuses an alias, an anchor, a tag, a key that is not a plain
// string, a merge key, depth past maxFrontMatterDepth and more than
// maxFrontMatterNodes nodes; then the key table of the front matter type
// refuses an unknown or repeated key with its line, as plugin.yaml is walked.
// No finding quotes the front matter.
func parseFrontMatter(c *findings, file string, fm frontMatter, keys *manifestschema.Table) (*yaml.Node, bool) {
	for i, row := range strings.Split(fm.yaml, "\n") {
		if strings.HasPrefix(row, "%") {
			c.errorf(file, fileLine(i+1), RuleFrontMatter, "the front matter may not hold a YAML directive")
			return nil, false
		}
	}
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
	nodes := 0
	if line := plainNodes(root, 1, &nodes); line != 0 {
		c.errorf(file, fileLine(line), RuleFrontMatter, "the front matter may hold no anchor, alias, tag or "+
			"merge key, only string keys, at most %d levels and at most %d nodes",
			maxFrontMatterDepth, maxFrontMatterNodes)
		return nil, false
	}
	if _, err := keys.Check(root); err != nil {
		line := 1
		var nodeErr *manifestschema.NodeError
		if errors.As(err, &nodeErr) {
			line = nodeErr.Line
		}
		if errors.Is(err, manifestschema.ErrUnknownKey) {
			c.errorf(file, fileLine(line), RuleUnknownKey, "a front matter key that the format does not have")
		} else {
			c.errorf(file, fileLine(line), RuleFrontMatter, "a front matter key is repeated or the front matter "+
				"is too complex")
		}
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

// plainNodes returns the line of the first node that is not plain YAML or
// passes a bound, or 0. depth is the depth of node.
func plainNodes(node *yaml.Node, depth int, nodes *int) int {
	*nodes++
	switch {
	case *nodes > maxFrontMatterNodes, depth > maxFrontMatterDepth,
		node.Kind == yaml.AliasNode, node.Anchor != "", node.Style&yaml.TaggedStyle != 0:
		return node.Line
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%pairSize == 0 && (child.Kind != yaml.ScalarNode || child.ShortTag() != strTag) {
			return child.Line
		}
		if line := plainNodes(child, depth+1, nodes); line != 0 {
			return line
		}
	}
	return 0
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
