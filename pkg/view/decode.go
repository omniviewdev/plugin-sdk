package view

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/manifestschema"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

const (
	tagString = "!!str"
	tagNull   = "!!null"
	tagBool   = "!!bool"
	tagInt    = "!!int"
	tagFloat  = "!!float"
	// noteText says of a value that it is read as a text.
	noteText = "text"
	// pointerType is the place of the type in a view file.
	pointerType = "/type"
	// pairSize is the number of nodes that one member of a mapping takes.
	pairSize = 2

	hintNoFile = "A view file starts with format: " + Format + ", kind: detail, type and sections."
)

// Decode reads one view file. The file is not trusted: its size and its text are checked before it is parsed, and it
// has no alias, anchor, tag, merge key, repeated key or member that the format does not have.
//
// The issues are every problem of the file, in the order of its lines, at most MaxIssues and one that counts the rest.
// A view with an issue that is not LeftOut is not drawn: what is returned beside it holds only what could be read, for
// a tool that says more about the file. Where every issue is LeftOut, the view that is returned is drawn: a file of a
// later version costs the sections that this one cannot read, which the view is returned without, and never its
// conditions.
func Decode(data []byte) (View, []Issue) {
	var found issues
	view, _ := decode("", data, &found)
	return view, found.list()
}

// decode reads one file into found, and gives the view and the line of its type.
func decode(file string, data []byte, found *issues) (View, int) {
	d := decoder{file: file, found: found}
	start, before, leftOut := len(found.kept), found.count(), found.leftOut
	root := d.parse(data)
	if root == nil {
		return View{}, 0
	}
	view, typeLine := d.view(root)
	found.sortFrom(start)
	// The sections are taken out of a view that is drawn: a tool reads all of one that is not.
	if len(d.lost) > 0 && found.count()-before == found.leftOut-leftOut {
		view.Sections = without(view.Sections, d.lost)
	}
	return view, typeLine
}

type decoder struct {
	file  string
	found *issues
	// path is the place of the node that is being read, as segments of a pointer. Each is a name of the format or a
	// position, so none needs an escape.
	path []string
	// lost are the positions of the sections that have a word of a later version.
	lost []int
}

// report adds an issue at line, at the place of the node that is being read or, with below, at a member of it.
func (d *decoder) report(line int, message, hint string, below ...string) {
	d.add(Issue{File: d.file, Line: line, Message: message, Hint: hint}, below)
}

// unknown reports a word or a member that this version does not have, and a later one may.
func (d *decoder) unknown(line int, message, hint string, below ...string) {
	d.add(Issue{File: d.file, Line: line, Message: message, Hint: hint, unknown: true}, below)
}

func (d *decoder) add(issue Issue, below []string) {
	// The path of an issue that is left out is not built.
	if !d.found.full() && len(d.path)+len(below) > 0 {
		issue.Path = "/" + strings.Join(append(slices.Clone(d.path), below...), "/")
	}
	d.found.add(issue)
}

// at reads a member or an item of the node that is being read.
func (d *decoder) at(segment string, read func()) {
	d.path = append(d.path, segment)
	read()
	d.path = d.path[:len(d.path)-1]
}

// parse reads the bytes of a file into the mapping at its root, or reports why it cannot and gives nil.
func (d *decoder) parse(data []byte) *yaml.Node {
	switch {
	case len(data) > MaxFileBytes:
		d.report(0, "A view file is at most "+strconv.Itoa(MaxFileBytes/kibi)+" KiB.", "Make the file smaller.")
		return nil
	case !utf8.Valid(data):
		d.report(0, "The file is not UTF-8 text.", "Save the file as UTF-8.")
		return nil
	}
	parser := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	switch err := parser.Decode(&document); {
	case errors.Is(err, io.EOF):
		d.report(0, "The file is empty.", hintNoFile)
		return nil
	case err != nil:
		d.notYAML(err)
		return nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		d.report(root.Line, "A view is a mapping.", hintNoFile)
		return nil
	}
	// The walk of plugin.yaml, with a table that has no key: it refuses what no member of any format may be.
	if err := manifestschema.NewTable(reflect.TypeFor[map[string]any]()).CheckPlain(root); err != nil {
		d.refused(err)
		return nil
	}
	var second yaml.Node
	switch err := parser.Decode(&second); {
	case errors.Is(err, io.EOF):
		return root
	case err != nil:
		d.notYAML(err)
	default:
		d.report(second.Line, "A view file holds one document.", "Put each view in a file of its own.")
	}
	return nil
}

// notYAML reports what the parser could not read, with its line and what is wrong, in no word of its diagnostic.
func (d *decoder) notYAML(err error) {
	// The parser refuses an alias of no anchor itself, and names no line.
	if strings.Contains(err.Error(), "unknown anchor") {
		d.report(0, "An alias is not allowed.", "Write the value out where it is used.")
		return
	}
	message, hint := "The file is not valid YAML.", "Correct the YAML at this line."
	if fault, fix, known := yamlFault(err); known {
		message, hint = "The file is not valid YAML: "+fault+".", fix
	}
	d.report(faultLine(err), message, hint)
}

// refused reports a refusal of the walk. Its sentence is taken from the walk's reason and its path is rewritten, so
// that neither quotes the file.
func (d *decoder) refused(err error) {
	var node *manifestschema.NodeError
	if !errors.As(err, &node) {
		d.report(0, "The file is not valid YAML.", "Correct the YAML.")
		return
	}
	message, hint := "The file is nested too deep or has too many members.", "Remove what the format does not have."
	switch node.Reason {
	case "YAML aliases are not allowed":
		message, hint = "An alias is not allowed.", "Write the value out where it is used."
	case "YAML anchors are not allowed":
		message, hint = "An anchor is not allowed.", "Remove the &name."
	case "YAML merge keys are not allowed":
		message, hint = "A merge key is not allowed.", "Write the members out."
	case "unsupported YAML tag":
		message, hint = "A tag is not allowed.", "Remove the !tag."
	case "mapping keys must be strings":
		message, hint = "A key is not a text.", `Put it in quotes, as in {"True": healthy}.`
	case "duplicate key":
		message, hint = "This member is written twice.", "Keep one of the two."
	}
	d.found.add(Issue{File: d.file, Line: node.Line, Path: ownWords(node.Pointer), Message: message, Hint: hint})
}

// ownWords replaces each segment of a pointer that is not a name of the format or a position by *.
func ownWords(pointer string) string {
	if pointer == "" {
		return ""
	}
	segments := strings.Split(pointer[1:], "/")
	for i, segment := range segments {
		position := i > 0 && isDigits(segment) && slices.Contains(listMembers(), segments[i-1])
		if !position && !isMember(segment) {
			segments[i] = "*"
		}
	}
	return "/" + strings.Join(segments, "/")
}

func listMembers() []string {
	return []string{memberSections, memberRows, memberMeters, memberColumns, memberRepresentations}
}

// isMember reports whether some object of the format has a member of this name.
func isMember(name string) bool {
	return slices.Contains(viewMembers(), name) || slices.Contains(sectionMembers(""), name) ||
		slices.Contains(rowMembers(), name) || slices.Contains(columnMembers(), name) ||
		slices.Contains(meterMembers(), name)
}

func isDigits(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}

// lineIn reads the number after the first "line " of a diagnostic of the parser, and no other word of it.
func lineIn(text string) int {
	_, after, _ := strings.Cut(text, "line ")
	digits, _, _ := strings.Cut(after, ":")
	line, err := strconv.Atoi(digits)
	if err != nil {
		return 0
	}
	return line
}

// members is one mapping of the file: the value of each member that its object has.
type members struct {
	line   int
	values map[string]*yaml.Node
}

// members reads the mapping at node, which has only the members of allowed. what names the object in a sentence.
func (d *decoder) members(node *yaml.Node, what string, allowed []string) (members, bool) {
	out := members{line: node.Line, values: make(map[string]*yaml.Node, len(allowed))}
	if node.Kind != yaml.MappingNode {
		d.report(node.Line, "A mapping is expected here.", "Write the members "+strings.Join(allowed, ", ")+".")
		return out, false
	}
	for i := 0; i < len(node.Content); i += pairSize {
		key, value := node.Content[i], node.Content[i+1]
		hint := "Its members are " + strings.Join(allowed, ", ") + "."
		switch {
		case slices.Contains(allowed, key.Value):
			out.values[key.Value] = value
		case isMember(key.Value):
			d.unknown(key.Line, `This version has no member "`+key.Value+`" in a `+what+".", hint, key.Value)
		default:
			d.unknown(key.Line, "This version does not know this member of a "+what+".", hint)
		}
	}
	return out, true
}

// required reads a member that an object cannot be without.
func (d *decoder) required(m members, name, hint string, read func(*yaml.Node)) {
	node, ok := m.values[name]
	if !ok {
		d.report(m.line, "The member "+name+" is missing.", hint, name)
		return
	}
	d.at(name, func() { read(node) })
}

func (d *decoder) optional(m members, name string, read func(*yaml.Node)) {
	if node, ok := m.values[name]; ok {
		d.at(name, func() { read(node) })
	}
}

// text reads a single text. A number, a boolean or a date is not one until it is quoted.
func (d *decoder) text(node *yaml.Node) (string, bool) {
	switch {
	case node.Kind == yaml.ScalarNode && node.ShortTag() == tagString:
		return node.Value, true
	case node.Kind != yaml.ScalarNode:
		d.report(node.Line, "A single text is expected here.", "Write one text.")
	case node.ShortTag() == tagNull:
		d.report(node.Line, "This member has no value.", "Write a value, or remove the member.")
	default:
		d.report(node.Line, "A text is expected here.", "Put it in quotes.")
	}
	return "", false
}

// list reads a list of one to limit items. A longer one is reported and still read, so that every item is checked.
func (d *decoder) list(node *yaml.Node, limit int, of string) []*yaml.Node {
	switch {
	case node.Kind != yaml.SequenceNode:
		d.report(node.Line, "A list is expected here.", "Write each of the "+of+" on a line that starts with -.")
		return nil
	case len(node.Content) == 0:
		d.report(node.Line, "This list is empty.", "Add one of the "+of+", or remove what holds the list.")
	case len(node.Content) > limit:
		d.report(node.Line, "There are more than "+strconv.Itoa(limit)+" "+of+" here.",
			"Keep at most "+strconv.Itoa(limit)+".")
	}
	return node.Content
}

func (d *decoder) view(root *yaml.Node) (View, int) {
	var out View
	// A file of another format is not read by the rules of this one.
	for i := 0; i < len(root.Content); i += pairSize {
		if value := root.Content[i+1]; root.Content[i].Value == memberFormat &&
			(value.Kind != yaml.ScalarNode || value.Value != Format) {
			d.report(value.Line, "This version does not know this format.",
				"Write format: "+Format+", or check the file with a newer ov.", memberFormat)
			return out, 0
		}
	}
	m, _ := d.members(root, "view", viewMembers())
	d.required(m, memberFormat, "Write format: "+Format+".", func(node *yaml.Node) { out.Format, _ = d.text(node) })
	d.required(m, memberKind, "Write kind: detail.", func(node *yaml.Node) {
		if text, ok := d.text(node); ok && text != KindDetail {
			d.report(node.Line, "This version does not know this kind of view.", "Write kind: detail.")
		} else {
			out.Kind = text
		}
	})
	d.optional(m, memberProvider, func(node *yaml.Node) {
		text, ok := d.text(node)
		switch {
		case !ok:
		case ident.CheckPluginID(text) != nil:
			d.report(node.Line, "This is not the id of a plugin.",
				"Write the id of the plugin that owns the type, or remove provider for a type of your own.")
		default:
			out.Provider = text
		}
	})
	typeLine := 0
	d.required(m, memberType, "Write the one type that the view is for, as its catalog writes it.",
		func(node *yaml.Node) { out.Type, typeLine = d.resourceType(node), node.Line })
	d.optional(m, memberRepresentations, func(node *yaml.Node) { out.Representations = d.representations(node) })
	d.required(m, memberSections, "Add sections with one section or more.", func(node *yaml.Node) {
		out.Sections = d.sections(node)
	})
	return out, typeLine
}

// resourceType reads a type. A catalog sets no form for the id of a type, so none is asked for here: a type is held to
// what keeps it one exact word of bounded plain text. Whether there is such a type is for Resolve, which has a catalog.
func (d *decoder) resourceType(node *yaml.Node) string {
	text, ok := d.text(node)
	switch {
	case !ok:
	case len(text) > MaxTypeBytes || !isPlain(text) || strings.ContainsFunc(text, unicode.IsSpace):
		d.report(node.Line, "A type is at most "+strconv.Itoa(MaxTypeBytes)+" bytes of text with no space.",
			"Write the id of the type.")
	case text == "" || strings.Contains(text, "*") || !typeselect.Valid(text):
		d.report(node.Line, "A view is for one exact type.", "Write the id of the type, with no *.")
	default:
		return text
	}
	return ""
}

func (d *decoder) representations(node *yaml.Node) []string {
	items := d.list(node, MaxRepresentations, "representations")
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for i, item := range items {
		d.at(strconv.Itoa(i), func() {
			text, ok := d.text(item)
			switch {
			case !ok:
			case text == "" || len(text) > MaxTypeBytes || !isPlain(text):
				d.report(item.Line, "A representation is 1 to "+strconv.Itoa(MaxTypeBytes)+" bytes of plain text.",
					"Write the version as the host says it.")
			case seen[text]:
				d.report(item.Line, "This representation is named twice.", "Keep one of the two.")
			default:
				seen[text] = true
				out = append(out, text)
			}
		})
	}
	return out
}

// ids tells apart the sections of a view, or the rows, items or columns of a section.
type ids map[string]bool

func (d *decoder) id(m members, seen ids, what string) string {
	var id string
	d.required(m, memberID, "Add id: a short name that no other "+what+" has.", func(node *yaml.Node) {
		text, ok := d.text(node)
		switch {
		case !ok:
		case !validID(text):
			d.report(node.Line,
				"An id is a letter and then letters, digits, - or _, at most "+strconv.Itoa(MaxIDBytes)+" bytes.",
				"Write an id such as node-class.")
		case seen[text]:
			d.report(node.Line, "Another "+what+" has this id.", "Give each "+what+" an id of its own.")
		default:
			seen[text], id = true, text
		}
	})
	return id
}

// validID holds an id to a form that is safe as a key of any object. constructor and prototype are names that every
// object of a host inherits; __proto__ does not begin with a letter.
func validID(id string) bool {
	if id == "" || len(id) > MaxIDBytes || id == "constructor" || id == "prototype" {
		return false
	}
	for i, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && (r >= '0' && r <= '9' || r == '-' || r == '_'):
		default:
			return false
		}
	}
	return true
}

// title reads a title or a label, which what names.
func (d *decoder) title(m members, name, what string) string {
	var title string
	d.required(m, name, "Add "+name+": one to three words that name the "+what+".", func(node *yaml.Node) {
		text, ok := d.text(node)
		if !ok {
			return
		}
		if !isPlain(text) || strings.ContainsFunc(text, isBlank) {
			d.report(node.Line, "A "+name+" has no invisible character.",
				"Remove it: a tab, a line break, a direction mark or a filler.")
			return
		}
		units := 0
		for _, r := range text {
			units += utf16.RuneLen(r)
		}
		words := strings.Fields(text)
		switch {
		case len(words) == 0:
			d.report(node.Line, "A "+name+" is empty.", "Name the "+what+".")
		case strings.TrimSpace(text) != text:
			d.report(node.Line, "A "+name+" has no space at its start or end.", "Remove the space.")
		case units > MaxTitleUnits:
			d.report(node.Line, "A "+name+" is at most "+strconv.Itoa(MaxTitleUnits)+" characters.", "Shorten the "+name+".")
		case len(words) > MaxTitleWords:
			d.report(node.Line, "A "+name+" is at most "+strconv.Itoa(MaxTitleWords)+" words.", "Shorten the "+name+".")
		case strings.Contains(strings.ToLower(text), "omniview"):
			d.report(node.Line, "A "+name+" does not name Omniview.", "Name what is shown.")
		default:
			title = text
		}
	})
	return title
}

// isBlank reports whether a character draws nothing though it is no control or format character, such as the fillers
// of Hangul and the blank pattern of Braille.
func isBlank(r rune) bool {
	return unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) || r == '\u2800'
}

// isPlain reports whether a text holds no control or format character and no line or paragraph separator.
func isPlain(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	})
}

const hintPath = "Write a path such as /spec/name."

// pathTo reads the path at a required member.
func (d *decoder) pathTo(m members, name, hint string) Path {
	var path Path
	d.required(m, name, hint, func(node *yaml.Node) { path = d.pathAt(node) })
	return path
}

func (d *decoder) pathAt(node *yaml.Node) Path {
	text, ok := d.text(node)
	if !ok {
		return ""
	}
	path := Path(text)
	keys := path.Keys()
	switch {
	case keys == nil:
		d.report(node.Line, "A path is an RFC 6901 pointer, which begins with /.", hintPath)
	case badEscape(text):
		d.report(node.Line, "In a path, ~ is written ~0 and / is written ~1.", "Write ~0 or ~1 for the ~.")
	case slices.Contains(keys, ""):
		d.report(node.Line, "A path has no empty key.", "Remove the extra /.")
	case slices.Contains(keys, "-"):
		d.report(node.Line, `A path has no "-": it names members of objects only.`,
			"A table shows what a list holds.")
	case resourcev2.ValidateMemberPath(keys) != nil:
		d.report(node.Line, "A path is at most "+strconv.Itoa(resourcev2.MaxFieldPathSegments)+" plain keys of "+
			strconv.Itoa(resourcev2.MaxFieldPathSegmentBytes)+" bytes. A key holds no *, ?, [, ] or invisible "+
			"character and is not __proto__, constructor or prototype.", hintPath)
	default:
		return path
	}
	return ""
}

// badEscape reports whether a ~ of the pointer stands for nothing.
func badEscape(pointer string) bool {
	for i := range len(pointer) {
		if pointer[i] == '~' && (i+1 == len(pointer) || pointer[i+1] != '0' && pointer[i+1] != '1') {
			return true
		}
	}
	return false
}

func (d *decoder) sections(node *yaml.Node) []Section {
	items := d.list(node, MaxSections, "sections")
	out := make([]Section, len(items))
	seen := ids{}
	placed := make(map[SectionKind]bool)
	// lost are the issues of the sections that are left out, and more those of them that were not kept.
	var lost []Issue
	more := 0
	all := d.found
	for i, item := range items {
		var own issues
		d.found = &own
		d.at(strconv.Itoa(i), func() { out[i] = d.section(item, seen, placed) })
		d.found = all
		// Where a section has a word of a later version, that version may mean the rest of it too. The identity and the
		// conditions are never left out.
		if out[i].Kind != SectionIdentity && out[i].Kind != SectionConditions &&
			slices.ContainsFunc(own.kept, isUnknown) {
			d.lost = append(d.lost, i)
			lost, more = append(lost, own.kept...), more+own.more
			continue
		}
		for _, issue := range own.kept {
			all.add(issue)
		}
		all.more += own.more
	}
	// A view of which no section is left is not drawn.
	leftOut := len(d.lost) < len(items)
	for _, issue := range lost {
		issue.LeftOut = leftOut
		all.add(issue)
	}
	all.more += more
	if leftOut {
		all.leftOut += more
	}
	return out
}

// without returns the sections but those at the positions, each with the number of those that were before it.
func without(sections []Section, positions []int) []Section {
	out := make([]Section, 0, len(sections)-len(positions))
	for i := range sections {
		if before := i - len(out); before < len(positions) && positions[before] == i {
			continue
		}
		section := sections[i]
		section.skipped = i - len(out)
		out = append(out, section)
	}
	return out
}

func isUnknown(issue Issue) bool { return issue.unknown }

func (d *decoder) section(node *yaml.Node, seen ids, placed map[SectionKind]bool) Section {
	var out Section
	// The kind says which members the section has, so it is found first.
	var kind SectionKind
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += pairSize {
			if node.Content[i].Value == memberKind && node.Content[i+1].ShortTag() == tagString {
				kind = SectionKind(node.Content[i+1].Value)
			}
		}
	}
	what := "section"
	if slices.Contains(sectionKinds(), kind) {
		what = string(kind) + " section"
	} else {
		kind = ""
	}
	m, ok := d.members(node, what, sectionMembers(kind))
	if !ok {
		return out
	}
	out.ID = d.id(m, seen, "section")
	hint := "Use " + joinNames(sectionKinds()) + "."
	d.required(m, memberKind, hint, func(node *yaml.Node) {
		if _, text := d.text(node); text && kind == "" {
			d.unknown(node.Line, "This version does not know this kind of section.", hint)
		}
	})
	out.Kind = kind
	switch kind {
	case SectionFacts:
		out.Title = d.title(m, memberTitle, "section")
		d.required(m, memberRows, "Add rows with one row or more.", func(node *yaml.Node) { out.Rows = d.rows(node) })
	case SectionMeters:
		out.Title = d.title(m, memberTitle, "section")
		d.required(m, memberMeters, "Add meters with one amount or more.", func(node *yaml.Node) {
			out.Meters = d.meters(node)
		})
	case SectionTable:
		out.Title = d.title(m, memberTitle, "section")
		out.Items = d.pathTo(m, memberItems, "Add items: the path of the list that the table shows.")
		d.required(m, memberColumns, "Add columns with one column or more.", func(node *yaml.Node) {
			out.Columns = d.columns(node)
		})
	case SectionTags:
		out.Title = d.title(m, memberTitle, "section")
		out.Items = d.pathTo(m, memberItems, "Add items: the path of the list or the object that the tags show.")
	case SectionIdentity, SectionConditions, SectionFields:
		if placed[kind] {
			d.report(m.line, "A view places "+string(kind)+" once.", "Remove the second "+string(kind)+" section.")
		}
		placed[kind] = true
	}
	return out
}

func (d *decoder) rows(node *yaml.Node) []Row {
	items := d.list(node, MaxRows, "rows")
	out := make([]Row, len(items))
	seen := ids{}
	for i, item := range items {
		d.at(strconv.Itoa(i), func() {
			m, ok := d.members(item, "row", rowMembers())
			if !ok {
				return
			}
			row := &out[i]
			row.ID = d.id(m, seen, "row")
			row.Label = d.title(m, memberLabel, "row")
			row.Value = d.pathTo(m, memberValue, "Add value: the path of what the row shows.")
			row.Cell, row.Unit, row.Roles = d.cell(m)
		})
	}
	return out
}

func (d *decoder) columns(node *yaml.Node) []Column {
	items := d.list(node, MaxColumns, "columns")
	out := make([]Column, len(items))
	seen := ids{}
	for i, item := range items {
		d.at(strconv.Itoa(i), func() {
			m, ok := d.members(item, "column", columnMembers())
			if !ok {
				return
			}
			column := &out[i]
			column.ID = d.id(m, seen, "column")
			column.Title = d.title(m, memberTitle, "column")
			column.Value = d.pathTo(m, memberValue, "Add value: the path, from an item, of what the column shows.")
			column.Cell, column.Unit, column.Roles = d.cell(m)
		})
	}
	return out
}

func (d *decoder) meters(node *yaml.Node) []Meter {
	items := d.list(node, MaxRows, "meters")
	out := make([]Meter, len(items))
	seen := ids{}
	for i, item := range items {
		d.at(strconv.Itoa(i), func() {
			m, ok := d.members(item, "meter", meterMembers())
			if !ok {
				return
			}
			meter := &out[i]
			meter.ID = d.id(m, seen, "meter")
			meter.Label = d.title(m, memberLabel, "meter")
			meter.Value = d.pathTo(m, memberValue, "Add value: the path of the amount.")
			d.optional(m, memberOf, func(node *yaml.Node) { meter.Of = d.pathAt(node) })
			d.optional(m, memberUnit, func(node *yaml.Node) { meter.Unit = d.unit(node) })
		})
	}
	return out
}

// cell reads the cell of a row or a column, which is empty where none is stated, and the unit and the roles that only
// one kind of cell has.
func (d *decoder) cell(m members) (CellKind, unit.ID, map[string]string) {
	var (
		cell  CellKind
		id    unit.ID
		roles map[string]string
	)
	// A cell that is stated and cannot be read says nothing of what else its row may have.
	unread := false
	d.optional(m, memberCell, func(node *yaml.Node) {
		text, ok := d.text(node)
		if slices.Contains(cellKinds(), CellKind(text)) {
			cell = CellKind(text)
			return
		}
		unread = true
		if ok {
			d.unknown(node.Line, "This version does not know this cell.", "Use "+joinNames(cellKinds())+".")
		}
	})
	switch node, stated := m.values[memberUnit]; {
	case cell == CellQuantity:
		d.required(m, memberUnit, "Add the unit of the amount: "+unitNames()+".", func(node *yaml.Node) { id = d.unit(node) })
	case cell == CellNumber:
		d.optional(m, memberUnit, func(node *yaml.Node) { id = d.unit(node) })
	case cell == CellDuration:
		d.optional(m, memberUnit, func(node *yaml.Node) {
			if id = d.unit(node); id != "" && id != unit.Seconds {
				d.report(node.Line, "A duration cell takes unit: seconds, for a number of the object.",
					"Write unit: seconds, or remove unit for a text such as 1m.")
			}
		})
	case stated && !unread:
		d.report(node.Line, "Only a number, quantity or duration cell has a unit.",
			"Write one of these cells, or remove unit.", memberUnit)
	}
	if cell == CellStatus {
		d.required(m, memberRoles, "Add roles: which status word means which role, such as {\"True\": healthy}.",
			func(node *yaml.Node) { roles = d.roles(node) })
	} else if node, ok := m.values[memberRoles]; ok && !unread {
		d.report(node.Line, "Only a status cell has roles.", "Write cell: status, or remove roles.", memberRoles)
	}
	return cell, id, roles
}

func (d *decoder) unit(node *yaml.Node) unit.ID {
	text, ok := d.text(node)
	if ok && !unit.Valid(unit.ID(text)) {
		d.unknown(node.Line, "This version does not know this unit.", "Use "+unitNames()+".")
		return ""
	}
	return unit.ID(text)
}

// shortWord is a wrong role that an issue says: a bare word of at most 16 letters, - or _. It is the one value of a
// file that an issue holds. A role is a word of the format's own list, written in a file that is published with its
// plugin.
var shortWord = regexp.MustCompile(`^[A-Za-z_-]{1,16}$`)

// roles reads the role of each status word, by the rules of a type's presentation.
func (d *decoder) roles(node *yaml.Node) map[string]string {
	hint := "Use " + joinNames(statusRoles()) + "."
	if node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		d.report(node.Line, "Roles are a mapping of status words to roles.", hint)
		return nil
	}
	if len(node.Content)/pairSize > resourcev2.MaxPresentationStatusRoles {
		most := strconv.Itoa(resourcev2.MaxPresentationStatusRoles)
		d.report(node.Line, "There are more than "+most+" status words here.", "Keep at most "+most+".")
		return nil
	}
	out := make(map[string]string, len(node.Content)/pairSize)
	for i := 0; i < len(node.Content); i += pairSize {
		word := node.Content[i].Value
		role, ok := d.text(node.Content[i+1])
		if !ok {
			continue
		}
		if !slices.Contains(statusRoles(), role) {
			// The one value of a file that an issue says, and only as a short word of letters, which holds no secret.
			message := "This version does not know this role."
			if shortWord.MatchString(role) {
				message = `This version does not know the role "` + role + `".`
			}
			d.unknown(node.Content[i+1].Line, message, hint)
			continue
		}
		pair := resourcev2.TypePresentation{StatusRoles: map[string]string{word: role}}
		if pair.Validate() != nil {
			d.report(node.Content[i].Line, "A status word is 1 to "+strconv.Itoa(resourcev2.MaxStatusWordBytes)+
				" bytes of plain text.", "Write the word as the object has it.")
			continue
		}
		out[word] = role
	}
	return out
}

func joinNames[T ~string](names []T) string {
	var out strings.Builder
	for i, name := range names {
		switch {
		case i == 0:
		case i == len(names)-1:
			out.WriteString(" or ")
		default:
			out.WriteString(", ")
		}
		out.WriteString(string(name))
	}
	return out.String()
}

func unitNames() string {
	entries := unit.All()
	names := make([]unit.ID, len(entries))
	for i := range entries {
		names[i] = entries[i].ID
	}
	return joinNames(names)
}
