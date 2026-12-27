package plugincheck

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// Nobody knows every type of a cluster, nor every label: a name that stands alone and looks odd is not reported.
// What is, is two names of one plugin that differ by one letter.

// The kinds of names that are compared, each among its own.
const (
	kindType = iota
	kindGroup
	kindPlugin
	kindLabel
)

// The words that a message puts before a name of each kind.
var nameWords = map[int]string{ //nolint:gochecknoglobals // A table.
	kindGroup: "The group ", kindPlugin: "The plugin ", kindLabel: "The label ",
}

const (
	// maxNamed bounds the names that are compared: a longer one is no type, group, plugin or label.
	maxNamed = 317
	// shownName is how much of a name a message shows.
	shownName = 128
	// labelsMember is the member of an object that holds its labels.
	labelsMember = "labels"
	// maxNear bounds the names that are reported as near another: each is looked up in the sources.
	maxNear = 100
	// minLabel is how long a label key without a domain has to be to be compared: cpu and gpu are two words.
	minLabel = 5
	// The files of the plugin's own that are searched for what it names.
	maxSources     = 2000
	maxSourceBytes = 1 << 20
)

// origin is where a name was written: a file of the plugin, or an offer of its built UI.
type origin struct {
	file, offer string
	// line is the line in file, when it is known already.
	line int
}

// named is one name as the plugin writes it.
type named struct {
	kind         int
	scope, value string
	// required is a name that requires asks for, or the plugin's own.
	required bool
	// places counts where it was written; first is the first of them and order when that was.
	places, order int
	first         origin
}

type nameKey struct {
	kind         int
	scope, value string
}

// names are the names of one plugin, each once.
type names struct {
	held map[nameKey]*named
	list []*named
}

func (n *names) add(kind int, scope, value string, required bool, at origin) {
	if value == "" || len(value) > maxNamed || !utf8.ValidString(value) {
		return
	}
	key := nameKey{kind, scope, value}
	found := n.held[key]
	if found == nil {
		if n.held == nil {
			n.held = map[nameKey]*named{}
		}
		found = &named{kind: kind, scope: scope, value: value, order: len(n.list), first: at}
		n.held[key], n.list = found, append(n.list, found)
	}
	found.required = found.required || required
	found.places++
}

// selected takes the names of one type or pattern of types of a provider.
func (n *names) selected(provider, pattern string, required bool, at origin) {
	n.add(kindPlugin, "", provider, required, at)
	exact, wide := strings.CutSuffix(pattern, "/*")
	if wide {
		n.add(kindGroup, provider, exact+"/", required, at)
		return
	}
	if strings.Contains(pattern, "*") {
		return
	}
	if end := strings.LastIndexByte(pattern, '/'); end >= 0 {
		n.add(kindGroup, provider, pattern[:end+1], required, at)
	}
	n.add(kindType, provider, pattern, required, at)
}

// group is the part of an exact type up to its name.
func group(typ string) string { return typ[:strings.LastIndexByte(typ, '/')+1] }

// pairs gives each two names of one kind and scope that differ by one letter, the earlier first. Exact types are
// compared within their group: a group that is misspelled is said once, as a group.
func (n *names) pairs(said func(a, b *named)) {
	// Two names that differ by one letter give the same string when a letter is taken from one, or from each.
	shorter := map[nameKey][]*named{}
	for _, one := range n.list {
		if one.kind == kindLabel && !comparedLabel(one.value) {
			continue
		}
		scope := one.scope
		if one.kind == kindType {
			scope += "\x00" + group(one.value)
		}
		seen := map[*named]bool{}
		for at := -1; at < len(one.value); at++ {
			less := one.value
			if at >= 0 {
				less = one.value[:at] + one.value[at+1:]
			}
			key := nameKey{one.kind, scope, less}
			for _, other := range shorter[key] {
				if other != one && !seen[other] && oneLetterApart(other.value, one.value) {
					seen[other] = true
					said(other, one)
				}
			}
			shorter[key] = append(shorter[key], one)
		}
	}
}

// comparedLabel is whether a label key is long enough, or has its domain, to be told from another word.
func comparedLabel(key string) bool { return len(key) >= minLabel || strings.Contains(key, "/") }

// oneLetterApart is whether b is a with one letter more, one less, one other or two neighbours swapped.
func oneLetterApart(a, b string) bool {
	if a == b {
		return false
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	switch len(b) - len(a) {
	case 1:
		return a[i:] == b[i+1:]
	case 0:
		return a[i+1:] == b[i+1:] || i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
	}
	return false
}

// odd is which of two names is the one to report: the one that requires does not have; else the one that stands in
// fewer places; else the later one. Two that are both required are two names.
func odd(a, b *named) (*named, *named, bool) {
	switch {
	case a.required && b.required:
		return nil, nil, false
	case a.required != b.required:
		if a.required {
			return b, a, true
		}
		return a, b, true
	case a.places != b.places:
		if a.places < b.places {
			return a, b, true
		}
		return b, a, true
	case a.order > b.order:
		return a, b, true
	}
	return b, a, true
}

// toSay is whether a name is to be reported now, which it is once, and while there is room.
func (c *checker) toSay(said map[*named]bool, one *named) bool {
	switch {
	case said[one]:
		return false
	case len(said) >= maxNear:
		c.unlooked("names one letter apart (too many to report)")
		return false
	}
	said[one] = true
	return true
}

// checkNames says the names of the plugin that differ by one letter.
func (c *checker) checkNames(written *names) {
	// A key that the backend names too is there, and the right one of a pair, however often the other is written.
	var labels []*named
	for _, one := range written.list {
		if one.kind == kindLabel {
			labels = append(labels, one)
		}
	}
	held := map[string]origin{}
	if len(labels) > 0 {
		held = c.goLabels()
	}
	for _, one := range labels {
		if _, read := held[one.value]; read {
			one.required = true
		}
	}
	said := map[*named]bool{}
	written.pairs(func(a, b *named) {
		reported, other, ok := odd(a, b)
		// A name is said once: what is near many is one mistake, or none.
		if !ok || !c.toSay(said, reported) {
			return
		}
		at, found := c.where(reported)
		there, _ := c.where(other)
		c.near(reported, at, found, strconv.Quote(clipped(other.value))+" in "+there.said())
	})
	c.checkLabelsOfBackend(labels, held, said)
}

// qualifiedLabel is a label key with a domain before it, such as karpenter.sh/nodepool.
var qualifiedLabel = regexp.MustCompile(
	`^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}/[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)

// checkLabelsOfBackend compares the label keys that nothing else explains with the keys that the Go code of the plugin
// names: a key that stands once in the offers is often one that the backend reads.
func (c *checker) checkLabelsOfBackend(labels []*named, held map[string]origin, said map[*named]bool) {
	keys := slices.Sorted(maps.Keys(held))
	for _, one := range labels {
		if _, exact := held[one.value]; exact || said[one] || !comparedLabel(one.value) {
			continue
		}
		for _, key := range keys {
			if comparedLabel(key) && oneLetterApart(one.value, key) && c.toSay(said, one) {
				at, found := c.where(one)
				c.near(one, at, found, strconv.Quote(key)+" in "+held[key].said())
				break
			}
		}
	}
}

// goLabels are the label keys that the Go code of the plugin names, each at the first place: every text that is a key
// with a domain, and every text that is looked up in labels.
func (c *checker) goLabels() map[string]origin {
	held := map[string]origin{}
	for _, file := range c.files("", func(name string) bool {
		return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
	}) {
		source, err := c.read(file, maxSourceBytes)
		if err != nil {
			continue
		}
		set := token.NewFileSet()
		parsed, err := parser.ParseFile(set, file, source, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			if _, imported := node.(*ast.ImportSpec); imported {
				return false
			}
			for _, key := range labelKeys(node) {
				value, _ := literal(key)
				if _, seen := held[value]; !seen {
					held[value] = origin{file: file, line: set.Position(key.Pos()).Line}
				}
			}
			return true
		})
	}
	return held
}

// labelKeys are the expressions of a node that write a label key.
func labelKeys(node ast.Node) []ast.Expr {
	var keys []ast.Expr
	take := func(expr ast.Expr, qualified bool) {
		if value, is := literal(expr); is && (!qualified || qualifiedLabel.MatchString(value)) {
			keys = append(keys, expr)
		}
	}
	switch node := node.(type) {
	case *ast.BasicLit:
		take(node, true)
	case *ast.IndexExpr:
		if ofLabels(node.X) {
			take(node.Index, false)
		}
	case *ast.CallExpr:
		for _, argument := range lookedUp(node) {
			take(argument, false)
		}
	}
	return keys
}

// literal is the text of an expression that is a string written out.
func literal(expr ast.Expr) (string, bool) {
	written, is := expr.(*ast.BasicLit)
	if !is || written.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(written.Value)
	return value, err == nil && value != ""
}

// ofLabels is whether the expression reads labels, as its names and texts say it.
func ofLabels(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Ident:
			found = found || strings.Contains(strings.ToLower(node.Name), "label")
		case *ast.BasicLit:
			value, is := literal(node)
			found = found || is && value == labelsMember
		}
		return !found
	})
	return found
}

// lookedUp are the arguments of a call that name label keys: those after "labels" in a path of members, and the key
// that is asked of labels.
func lookedUp(call *ast.CallExpr) []ast.Expr {
	for i, argument := range call.Args {
		if value, is := literal(argument); is && value == labelsMember {
			return call.Args[i+1:]
		}
	}
	method, is := call.Fun.(*ast.SelectorExpr)
	if !is || len(call.Args) == 0 || !ofLabels(method.X) {
		return nil
	}
	switch method.Sel.Name {
	case "Get", "Has", "Lookup":
		return call.Args[:1]
	}
	return nil
}

// files are the regular files under dir of the plugin that keep takes, in order, without what is installed or built.
func (c *checker) files(dir string, keep func(name string) bool) []string {
	var out []string
	root := os.DirFS(filepath.Join(c.dir, filepath.FromSlash(dir)))
	_ = fs.WalkDir(root, ".", func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			// What cannot be listed is not searched.
			return nil //nolint:nilerr // The search is for a line number and for names to compare with.
		case len(out) >= maxSources:
			return fs.SkipAll
		case entry.IsDir():
			switch name := entry.Name(); {
			case name == "node_modules" || name == "dist" || name == "vendor" || name == "testdata",
				name != "." && strings.HasPrefix(name, "."):
				return fs.SkipDir
			}
		case entry.Type().IsRegular() && keep(entry.Name()):
			out = append(out, strings.TrimPrefix(dir+"/"+path, "/"))
		}
		return nil
	})
	return out
}

// near adds the finding of a name that is one letter away from another.
func (c *checker) near(one *named, at origin, found bool, other string) {
	// A type is said as it is: it has no word before it.
	message := nameWords[one.kind] + strconv.Quote(clipped(one.value)) + " is one letter away from " + other + "."
	if !found && at.offer != "" {
		message += " (offer " + strconv.Quote(clipped(at.offer)) + ")"
	}
	stage := StageManifest
	if at.offer != "" {
		stage = StageUI
	}
	c.report(stage, RuleTypesNear, contract.SeverityWarning, at.file, at.line, oneLine(message))
}

// said is a place as a message names it.
func (o origin) said() string {
	switch {
	case o.file != "" && o.line > 0:
		return o.file + ":" + strconv.Itoa(o.line)
	case o.file != "":
		return o.file
	}
	return "the offer " + strconv.Quote(clipped(o.offer))
}

// where finds the line of the first place of a name. A name of an offer is looked for in the sources of the UI, by the
// quoted text: found is false when it is not there.
func (c *checker) where(one *named) (origin, bool) {
	at := one.first
	switch {
	case at.offer != "":
		file, line := c.inSources(one.value, one.kind == kindGroup)
		at.file, at.line = file, line
	case at.line == 0:
		if data, err := c.read(at.file, maxSourceBytes); err == nil {
			at.line = lineOfName(data, one.value, one.kind == kindGroup)
		}
	}
	return at, at.file != ""
}

// lineOfName is the first line of data that holds name as a whole word, or, with begins, as the start of one; 0 when
// none does.
func lineOfName(data []byte, name string, begins bool) int {
	text := string(data)
	word := func(at int) bool {
		if at < 0 || at >= len(text) {
			return false
		}
		b := text[at]
		return b == '_' || b == '-' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for from := 0; ; {
		at := strings.Index(text[from:], name)
		if at < 0 {
			return 0
		}
		at += from
		if !word(at-1) && (begins || !word(at+len(name))) {
			return strings.Count(text[:at], "\n") + 1
		}
		from = at + 1
	}
}

// uiSources are the sources of the UI, tests left out, by their file; they are read once.
func (c *checker) uiSources() map[string]string {
	if c.sources != nil {
		return c.sources
	}
	c.sources = map[string]string{}
	for _, file := range c.files("ui/src", func(name string) bool {
		ext := filepath.Ext(name)
		return (ext == ".ts" || ext == ".tsx" || ext == ".js" || ext == ".jsx") && !strings.Contains(name, ".test.")
	}) {
		if data, err := c.read(file, maxSourceBytes); err == nil {
			c.sources[file] = string(data)
		}
	}
	return c.sources
}

// inSources is the first place in the sources of the UI, tests left out, where value stands quoted, or, with begins,
// starts a quoted text.
func (c *checker) inSources(value string, begins bool) (string, int) {
	sources := c.uiSources()
	for _, file := range slices.Sorted(maps.Keys(sources)) {
		text := sources[file]
		first := -1
		for _, quote := range []string{`'`, `"`, "`"} {
			sought := quote + value
			if !begins {
				sought += quote
			}
			if at := strings.Index(text, sought); at >= 0 && (first < 0 || at < first) {
				first = at
			}
		}
		if first >= 0 {
			return file, strings.Count(text[:first], "\n") + 1
		}
	}
	return "", 0
}

func clipped(value string) string {
	if len(value) <= shownName {
		return value
	}
	return strings.ToValidUTF8(value[:shownName], "") + "…"
}

// dataNames takes the names that the manifest and its data files write. A file that cannot be read was said by the
// manifest stage.
func (c *checker) dataNames(written *names) {
	manifest := origin{file: manifestName}
	written.add(kindPlugin, "", c.meta.ID, true, manifest)
	// What an owner that the run was given exports by name is there.
	for _, owner := range c.exported {
		at := origin{file: "the manifest of " + owner.id}
		for _, pattern := range owner.types {
			written.selected(owner.id, pattern, true, at)
		}
	}
	if c.meta.Requires != nil {
		for _, required := range c.meta.Requires.Connections {
			written.add(kindPlugin, "", required.Plugin, true, manifest)
			for _, grant := range required.AsGrants() {
				for _, pattern := range grant.ResourceTypes {
					written.selected(required.Plugin, pattern, true, manifest)
				}
			}
		}
	}
	if c.meta.Visuals != nil {
		for _, file := range c.meta.Visuals.Packs {
			c.visualNames(written, file)
		}
	}
	for file, pack := range c.checkPacks() {
		for _, declared := range pack.Checks {
			written.selected(declared.Target.Provider, declared.Target.Type, false, origin{file: file})
		}
	}
	c.viewNames(written)
}

func (c *checker) visualNames(written *names, file string) {
	data, err := c.read(file, maxSourceBytes)
	if err != nil {
		return
	}
	type target struct {
		Provider string `json:"provider"`
		Type     string `json:"type"`
	}
	var pack struct {
		Types []struct {
			Target target `json:"target"`
		} `json:"types"`
		Rules []struct {
			Target target `json:"target"`
			When   []struct {
				Field string `json:"field"`
				Key   string `json:"key"`
			} `json:"when"`
		} `json:"rules"`
	}
	if json.Unmarshal(data, &pack) != nil {
		return
	}
	at := origin{file: file}
	take := func(t target) {
		if t.Provider != "" {
			written.selected(t.Provider, t.Type, false, at)
		}
	}
	for _, style := range pack.Types {
		take(style.Target)
	}
	for _, rule := range pack.Rules {
		take(rule.Target)
		for _, when := range rule.When {
			if when.Field == labelsMember {
				written.add(kindLabel, "", when.Key, false, at)
			}
		}
	}
}

// checkPacks are the check packs of the manifest that can be read, by their file, in the order of the manifest.
func (c *checker) checkPacks() func(func(string, check.Pack) bool) {
	return func(yield func(string, check.Pack) bool) {
		if c.meta.Checks == nil {
			return
		}
		for _, file := range c.meta.Checks.Packs {
			data, err := c.read(file, check.MaxPackBytes)
			if err != nil {
				continue
			}
			if pack, undecoded := check.DecodePack(data); undecoded == nil && !yield(file, pack) {
				return
			}
		}
	}
}
