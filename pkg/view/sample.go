package view

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/credentialshape"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// MaxObjectBytes is the most bytes of a sample object.
const MaxObjectBytes = 4 << 20

// Object is a sample of an object of a type, in which an author looks up the paths of a view.
type Object struct {
	// WholeValues shows each value whole, not its first characters only. It shows no value that is hidden without it.
	WholeValues bool

	root *yaml.Node
	// secret says that the object is of a kind that holds secrets, so that none of its values is shown.
	secret bool
}

// ParseObject reads a sample object, in YAML or JSON. It refuses an alias and a
// repeated key, so that a lookup is bounded and has one answer, and a List, which is not one object. A date of YAML
// that is not quoted is the text it is written as, as a host reads the JSON of an object. Its errors are fixed
// sentences that quote nothing.
func ParseObject(data []byte) (Object, error) {
	switch {
	case len(data) > MaxObjectBytes:
		return Object{}, errors.New("the sample is larger than " + strconv.Itoa(MaxObjectBytes/mebi) + " MiB")
	case !utf8.Valid(data):
		return Object{}, errors.New("the sample is not UTF-8 text")
	}
	parser := yaml.NewDecoder(bytes.NewReader(data))
	var document, second yaml.Node
	if err := parser.Decode(&document); err != nil {
		return Object{}, notAnObject(err)
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return Object{}, errors.New("the sample is not one object")
	}
	if err := parser.Decode(&second); !errors.Is(err, io.EOF) {
		return Object{}, errors.New("the sample holds more than one document: give one object")
	}
	if err := checkSample(root); err != nil {
		return Object{}, err
	}
	kind := member(root, memberKind)
	if kind != nil && strings.HasSuffix(kind.Value, "List") {
		if items := member(root, memberItems); items != nil && items.Kind == yaml.SequenceNode {
			return Object{}, errors.New("the sample is a list of objects: give one object, got by its name")
		}
	}
	return Object{root: root, secret: kind != nil && namesSecret(kind.Value)}, nil
}

// notAnObject says why the parser could not read a sample, with the line and what is wrong, in no word of its
// diagnostic.
func notAnObject(err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New("the sample is empty")
	}
	message := "the sample is not valid YAML or JSON"
	if line := faultLine(err); line > 0 {
		message += " at line " + strconv.Itoa(line)
	}
	if fault, _, known := yamlFault(err); known {
		message += ": " + fault
	}
	return errors.New(message)
}

func checkSample(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode {
		return errors.New("the sample has a YAML alias at line " + strconv.Itoa(node.Line) + ": write the value out")
	}
	// A date of YAML is a text of JSON, which is what a host reads.
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!timestamp" {
		node.Tag = tagString
	}
	var keys map[string]bool
	if node.Kind == yaml.MappingNode {
		keys = make(map[string]bool, len(node.Content)/pairSize)
	}
	for i, child := range node.Content {
		if keys != nil && i%pairSize == 0 {
			if keys[child.Value] {
				return errors.New("the sample has a repeated key at line " + strconv.Itoa(child.Line))
			}
			keys[child.Value] = true
		}
		if err := checkSample(child); err != nil {
			return err
		}
	}
	return nil
}

// member is the value of a key of a mapping, or nil.
func member(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(node.Content); i += pairSize {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// State says what a sample has at a path.
type State string

const (
	// StatePresent is a value that the cell can draw.
	StatePresent State = "present"
	// StateAbsent is nothing: the object has no member there, or its value is null. A page draws a dash.
	StateAbsent State = "absent"
	// StateUnknown is a value of another form than the cell says. A page draws ?, "Not known".
	StateUnknown State = "unknown"
	// StateHidden is a value that may be secret, which is never shown.
	StateHidden State = "hidden"
)

// Reading is what a sample has at one path of a view.
type Reading struct {
	// Path is the place of the path in the view file, such as /sections/0/meters/0/value.
	Path string `json:"path"`
	// Pointer is the path into the object. The pointer of a column is from each item of its table.
	Pointer Path  `json:"pointer"`
	State   State `json:"state"`
	// Value is the value as it is shown: quoted, its first 40 characters unless the object shows whole values, and empty
	// when it is not shown.
	Value string `json:"value,omitempty"`
	// Note says what the cell reads the value as, or why it cannot.
	Note string `json:"note,omitempty"`
	// Refused says that the path itself is wrong for this object: it takes a key of digits where there is a list, and
	// a path has no index.
	Refused bool `json:"refused,omitempty"`
}

// Read says for each path of a view what the object has there, in the order of the view. A value that may be secret is
// never in it: one under a name of a credential, of a secret or of a payload, one beside such a name, one with the form
// of a credential, a text of several lines or that holds a serialized object, and every value of an object of a kind
// of secrets. A schema can mark a value as secret too, which a sample does not say: what no rule of names or forms
// hides is shown.
func (o Object) Read(view View) []Reading {
	var out []Reading
	for i := range view.Sections {
		section := &view.Sections[i]
		base := "/sections/" + strconv.Itoa(i+section.skipped)
		add := func(path string, pointer Path, as shape) {
			if pointer != "" {
				out = append(out, o.at(pointer).read(as).reading(base+path, pointer))
			}
		}
		switch section.Kind {
		case SectionFacts:
			for j := range section.Rows {
				row := &section.Rows[j]
				add("/rows/"+strconv.Itoa(j)+"/value", row.Value, shape{cell: row.Cell, unit: row.Unit, roles: row.Roles})
			}
		case SectionMeters:
			for j := range section.Meters {
				meter := &section.Meters[j]
				item, amount := "/meters/"+strconv.Itoa(j), shape{cell: CellQuantity, unit: meter.Unit, implied: true}
				add(item+"/value", meter.Value, amount)
				add(item+"/of", meter.Of, amount)
			}
		case SectionTags:
			add("/items", section.Items, shape{cell: CellTags, implied: true})
		case SectionTable:
			out = o.table(out, base, section)
		case SectionIdentity, SectionConditions, SectionFields:
		}
	}
	return out
}

// Unfit is why a sample is none of the type of a view.
type Unfit struct {
	Issue Issue
	// MayBeOther says that the sample may well be of another type, which a set of views allows for.
	MayBeOther bool
}

// Unfit says why the object is none of the type of a view, from what Read gave of it: its apiVersion and kind are
// those of another type, or it has nothing at any path of the view. It is nil where the object can be of the type.
func (o Object) Unfit(view View, readings []Reading) *Unfit {
	of := o.typeIs(view.Type)
	present := slices.ContainsFunc(readings, func(r Reading) bool { return r.State != StateAbsent })
	switch {
	case of == isNot || of == otherPlural && !present:
		return &Unfit{MayBeOther: true, Issue: Issue{
			Path: pointerType, Message: "The sample's apiVersion and kind are not those of the view's type.",
			Hint: "Give a sample of the type, or correct the type: it names the plural of the kind.",
		}}
	case len(readings) > 0 && !present:
		return &Unfit{MayBeOther: of == mayBe, Issue: Issue{
			Message: "The sample has nothing at any path of this view.",
			Hint:    "Give a sample of the type of this view, or correct the paths.",
		}}
	}
	return nil
}

// Confirms reports whether the apiVersion and the kind of the object say that it is of the type of the view.
func (o Object) Confirms(view View) bool { return o.typeIs(view.Type) == is }

// What a sample says of a type.
type typed uint8

const (
	// mayBe is a sample that does not say what it is, or a type that is not written with a group.
	mayBe typed = iota
	is
	isNot
	// otherPlural is a sample of the group of the type whose kind has another plural by the rules of English, which a
	// plural need not follow.
	otherPlural
)

// groupedType is a type that names its group and the plural of its kind, as <namespace>:<group>/<plural>, the group
// empty for none.
var groupedType = regexp.MustCompile(`^[a-z][a-z0-9-]*:([a-z0-9.-]*)/([a-z][a-z0-9-]*)$`)

// typeIs reads the apiVersion and the kind of a sample against a type.
func (o Object) typeIs(resourceType string) typed {
	version, kind := member(o.root, "apiVersion"), member(o.root, memberKind)
	grouped := groupedType.FindStringSubmatch(resourceType)
	if grouped == nil || version == nil || kind == nil || version.Value == "" || kind.Value == "" {
		return mayBe
	}
	group, plural, one := grouped[1], grouped[2], strings.ToLower(kind.Value)
	got, _, has := strings.Cut(version.Value, "/")
	if !has {
		got = ""
	}
	switch {
	case got != group:
		return isNot
	case isPluralOf(plural, one):
		return is
	// The kind itself where a plural is due is a mistake, whatever the rules of a plural.
	case plural == one:
		return isNot
	}
	return otherPlural
}

// isPluralOf reports whether plural is how English writes the plural of a kind that is written one in lower case.
func isPluralOf(plural, one string) bool {
	switch plural {
	case one + "s", one + "es":
		return true
	case one:
		return strings.HasSuffix(one, "s")
	}
	stem, y := strings.CutSuffix(one, "y")
	return y && plural == stem+"ies"
}

// table reads the list of a table and, for each column, what its items have: the first value that can be shown and in
// how many items there is one.
func (o Object) table(out []Reading, base string, section *Section) []Reading {
	if section.Items == "" {
		return out
	}
	list := o.at(section.Items)
	items := list.list()
	out = append(out, items.reading(base+"/items", section.Items))
	for j := range section.Columns {
		column := &section.Columns[j]
		if column.Value == "" {
			continue
		}
		result := found{state: items.state}
		switch items.state {
		case StatePresent:
			result = list.column(list.node.Content, column)
		case StateUnknown:
			result.note = "the list of the table is not known"
		case StateAbsent, StateHidden:
		}
		out = append(out, result.reading(base+"/columns/"+strconv.Itoa(j)+"/value", column.Value))
	}
	return out
}

// maxReadItems is the most items of a list that a column is read of: the most rows that a page draws of a table.
const maxReadItems = 500

// column reads one column of the items of a list: what the first item has that can be shown, else why nothing is, and
// in how many items there is a value.
func (s spot) column(items []*yaml.Node, column *Column) found {
	of := plural(len(items), "item")
	if len(items) > maxReadItems {
		items, of = items[:maxReadItems], "the first "+plural(maxReadItems, "item")
	}
	// The first value of each state.
	first := make(map[State]found)
	count := make(map[State]int)
	refused := false
	for _, item := range items {
		at := spot{node: item, hidden: s.hidden, depth: s.depth + 1, room: s.room}.walk(column.Value)
		value := at.read(shape{cell: column.Cell, unit: column.Unit, roles: column.Roles})
		if count[value.state] == 0 {
			first[value.state] = value
		}
		count[value.state]++
		refused = refused || value.refused
	}
	result := found{state: StateAbsent}
	for _, state := range []State{StatePresent, StateHidden, StateUnknown} {
		if count[state] > 0 {
			result = first[state]
			break
		}
	}
	present := count[StatePresent] + count[StateHidden]
	in := "in " + strconv.Itoa(present) + " of " + of
	if wrong := count[StateUnknown]; wrong > 0 && present > 0 {
		in += ", not known in " + strconv.Itoa(wrong)
	}
	if result.note != "" {
		in = result.note + ", " + in
	}
	result.note, result.refused = in, refused
	return result
}

func plural(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return strconv.Itoa(n) + " " + noun
}

// shape is how a value is read: the cell and what goes with it.
type shape struct {
	// cell is empty for a row or a column that states none.
	cell  CellKind
	unit  unit.ID
	roles map[string]string
	// implied says that the cell is the one of the section, which the file does not state.
	implied bool
}

// spot is a place in a sample: the node there, or why there is none.
type spot struct {
	node   *yaml.Node
	hidden bool
	depth  int
	// room is the most characters of a value that are shown.
	room int
	// onWay says what stood in the place of an object on the way, and is empty otherwise.
	onWay string
	// refused says that the path takes an index into a list.
	refused bool
}

func (o Object) at(path Path) spot {
	room := shownRunes
	if o.WholeValues {
		room = math.MaxInt
	}
	return spot{node: o.root, hidden: o.secret, room: room}.walk(path)
}

// walk goes down the keys of a path. A place is hidden when the name of a member on the way says that what it holds may
// be secret.
func (s spot) walk(path Path) spot {
	for _, key := range path.Keys() {
		if s.node == nil || s.node.ShortTag() == tagNull {
			return spot{hidden: s.hidden}
		}
		if s.node.Kind == yaml.SequenceNode && isDigits(key) {
			return spot{hidden: s.hidden, onWay: "a list is on the way, and a path has no index", refused: true}
		}
		if s.node.Kind != yaml.MappingNode {
			return spot{hidden: s.hidden, onWay: formOf(s.node) + " is on the way"}
		}
		s.hidden = s.hidden || hidesMember(s.node, key, s.depth)
		s.node = member(s.node, key)
		s.depth++
	}
	return s
}

// hidesMember reports whether the member key of an object that lies depth steps from the root may be secret, by its
// name or by the name or key that stands beside it.
func hidesMember(object *yaml.Node, key string, depth int) bool {
	if namesSecret(key) || depth == 0 && (key == "data" || key == "stringData" || key == "binaryData") {
		return true
	}
	if key == memberName || key == memberKey {
		return false
	}
	for _, label := range []string{memberName, memberKey} {
		// A name that is too long to judge: what stands beside it is taken for a secret.
		if value := member(object, label); value != nil && (len(value.Value) > maxNameBytes || namesSecret(value.Value)) {
			return true
		}
	}
	return false
}

// maxNameBytes is the longest name beside a value that is read for a word of a secret.
const maxNameBytes = 1024

// secretWords make a name one of a secret wherever they are in it, without its separators.
const secretWords = "secret password passwd passphrase pwd token credential kubeconfig privatekey clientkey " +
	"accesskey apikey authorization cookie"

// separators are what a name may be written with between its words. A replacer is costly to build and never changes.
var separators = strings.NewReplacer("-", "", "_", "", ".", "") //nolint:gochecknoglobals // Safe for concurrent use.

func namesSecret(name string) bool {
	if credentialshape.NamesCredential(name) {
		return true
	}
	plain := strings.ToLower(separators.Replace(name))
	for word := range strings.FieldsSeq(secretWords) {
		if strings.Contains(plain, word) {
			return true
		}
	}
	return false
}

// secretText reports whether a text may be secret whatever its name.
func secretText(text string) bool {
	if credentialshape.Value(text) || strings.Contains(strings.TrimRight(text, "\n"), "\n") {
		return true
	}
	if start := strings.TrimSpace(text); start != "" && (start[0] == '{' || start[0] == '[') && json.Valid([]byte(start)) {
		return true
	}
	// An assignment to a name of a secret, as NAME=value of an environment or --key=value of a command.
	if name, _, assigned := strings.Cut(text, "="); assigned && namesSecret(name) {
		return true
	}
	address, err := url.Parse(text)
	return err == nil && address.Host != "" && (address.User != nil || address.RawQuery != "")
}

// found is what a spot reads as.
type found struct {
	state   State
	value   string
	note    string
	refused bool
}

func (f found) reading(path string, pointer Path) Reading {
	return Reading{Path: path, Pointer: pointer, State: f.state, Value: f.value, Note: f.note, Refused: f.refused}
}

func unknown(why string) found { return found{state: StateUnknown, note: why} }

// missing is what a spot reads as when it holds nothing that a cell could be asked about.
func (s spot) missing() (found, bool) {
	switch {
	case s.onWay != "":
		return found{state: StateUnknown, note: s.onWay, refused: s.refused}, true
	case s.node == nil || s.node.ShortTag() == tagNull:
		return found{state: StateAbsent}, true
	}
	return found{}, false
}

// read reads a spot as a cell.
func (s spot) read(as shape) found {
	if nothing, is := s.missing(); is {
		return nothing
	}
	if as.cell == CellTags {
		return s.tags(as)
	}
	node := s.node
	if node.Kind != yaml.ScalarNode {
		return unknown(as.mismatch(node))
	}
	note, ok := scalarAs(node, as)
	switch {
	case s.hidden || node.ShortTag() == tagString && secretText(node.Value):
		return found{state: StateHidden}
	case !ok:
		return unknown(as.mismatch(node))
	}
	value, cut := (&values{room: s.room}).scalar(node)
	if cut {
		note += ", " + plural(utf8.RuneCountInString(node.Value), "character")
	}
	return found{state: StatePresent, value: value, note: note}
}

// mismatch says what a value is that a cell cannot read.
func (as shape) mismatch(node *yaml.Node) string {
	form, tag := "is "+formOf(node), node.ShortTag()
	number := tag == tagInt || tag == tagFloat
	if number && !isNumber(node) {
		form += " that is not finite"
	}
	stated := as.cell != "" && !as.implied
	switch {
	case tag == tagString && as.cell == CellQuantity && as.unit == unit.Seconds && hasSuffixOfTime(node.Value):
		// 1m is a minute to a person and a thousandth of a second to the rules of an amount.
		form += " with a suffix, which under unit seconds is ambiguous"
		if stated {
			form += ": write cell: duration"
		}
		return form
	case as.cell == CellDuration && number:
		return form + " with no unit: write unit: seconds"
	case !stated:
		return form + ", not " + wantedBy(as.cell)
	case tag == tagString && as.cell == CellQuantity:
		// A text has the form of an amount, a time and a duration: what it holds is what is wrong.
		form += " that is no amount"
	case tag == tagString && (as.cell == CellAge || as.cell == CellTime):
		form += " that is no time of RFC 3339"
	case tag == tagString && as.cell == CellDuration:
		form += " that is no duration"
	}
	return form + ", cell says " + string(as.cell)
}

// hasSuffixOfTime reports whether a text is a duration, or an amount with a suffix.
func hasSuffixOfTime(text string) bool {
	if _, duration := ParseDuration(text); duration {
		return true
	}
	_, amount := ParseAmount(text, unit.None)
	return amount
}

// scalarAs says what a cell reads a scalar as, and false when it cannot.
func scalarAs(node *yaml.Node, as shape) (string, bool) {
	tag := node.ShortTag()
	switch as.cell {
	case "":
		return asItStands(node)
	case CellNumber:
		return noteWithUnit("number", as.unit), isNumber(node)
	case CellBool:
		return "bool", tag == tagBool || tag == tagString && (node.Value == "true" || node.Value == "false")
	case CellDuration:
		return durationOf(node, as.unit)
	case CellAge, CellTime:
		_, ok := ParseTime(node.Value)
		return string(as.cell), tag == tagString && ok
	case CellStatus:
		role, ok := as.roles[node.Value]
		if !ok {
			role = "no role"
		}
		return "status, " + role, tag == tagString
	case CellQuantity:
		note := noteWithUnit("amount", as.unit)
		if tag == tagString {
			_, ok := ParseAmount(node.Value, as.unit)
			return note, ok
		}
		return note, isNumber(node)
	case CellText, CellTags:
	}
	return noteText, tag == tagString
}

func noteWithUnit(form string, id unit.ID) string {
	if id != "" && id != unit.None {
		form += ", " + string(id)
	}
	return form
}

// durationOf reads a text of a duration, or a number where the cell states its unit, and says how long it is.
func durationOf(node *yaml.Node, id unit.ID) (string, bool) {
	var seconds float64
	switch {
	case node.ShortTag() == tagString:
		length, ok := ParseDuration(node.Value)
		if !ok {
			return "", false
		}
		seconds = length
	case id != unit.Seconds || !isNumber(node) || node.Decode(&seconds) != nil:
		return "", false
	}
	return "duration, " + strconv.FormatFloat(seconds, 'f', -1, 64) + " s", true
}

// asItStands says what a scalar is that no cell is stated for: any plain value is drawn.
func asItStands(node *yaml.Node) (string, bool) {
	switch node.ShortTag() {
	case tagString:
		return noteText, true
	case tagBool:
		return "bool", true
	}
	return "number", isNumber(node)
}

func isNumber(node *yaml.Node) bool {
	if tag := node.ShortTag(); tag != tagInt && tag != tagFloat {
		return false
	}
	var number float64
	return node.Decode(&number) == nil && !math.IsNaN(number) && !math.IsInf(number, 0)
}

func wantedBy(cell CellKind) string {
	switch cell {
	case CellNumber:
		return "a number"
	case CellBool:
		return "true or false"
	case CellAge, CellTime:
		return "a time of RFC 3339"
	case CellQuantity:
		return "an amount"
	case CellDuration:
		return "a duration"
	case CellTags:
		return "a list or an object of texts"
	case "":
		return "a plain value"
	case CellStatus, CellText:
	}
	return noteText
}

// formOf names the form of a node, and nothing of its value.
func formOf(node *yaml.Node) string {
	switch {
	case node.Kind == yaml.MappingNode:
		return "an object"
	case node.Kind == yaml.SequenceNode:
		return "a list"
	case node.ShortTag() == tagInt || node.ShortTag() == tagFloat:
		return "a number"
	case node.ShortTag() == tagBool:
		return "true or false"
	case node.ShortTag() == tagString:
		return "a text"
	}
	return "a value"
}

// list reads the items of a table: a list of objects.
func (s spot) list() found {
	if nothing, is := s.missing(); is {
		return nothing
	}
	if s.node.Kind != yaml.SequenceNode {
		return unknown("is " + formOf(s.node) + ", not a list")
	}
	for _, item := range s.node.Content {
		if item.Kind != yaml.MappingNode {
			return unknown("an item of the list is not an object")
		}
	}
	return found{state: StatePresent, note: plural(len(s.node.Content), "item")}
}

// maxShownTags is the most tags of one reading that are shown.
const maxShownTags = 6

// tags reads a list of texts, or an object of texts such as the labels of an object.
func (s spot) tags(as shape) found {
	pairs := s.node.Kind == yaml.MappingNode
	if !pairs && s.node.Kind != yaml.SequenceNode {
		return unknown(as.mismatch(s.node))
	}
	step := 1
	if pairs {
		step = pairSize
	}
	for i := step - 1; i < len(s.node.Content); i += step {
		if item := s.node.Content[i]; item.Kind != yaml.ScalarNode || item.ShortTag() != tagString {
			return unknown("a tag is not a text")
		}
	}
	count := len(s.node.Content) / step
	if s.hidden {
		return found{state: StateHidden}
	}
	out := values{room: s.room}
	most := count
	if s.room != math.MaxInt {
		most = min(most, maxShownTags)
	}
	var shown []string
	open, shut := "[", "]"
	if pairs {
		shown, open, shut = out.pairs(s, most), "{", "}"
	} else {
		shown = out.list(s.node.Content, most)
	}
	if count > len(shown) {
		shown = append(shown, "…")
	}
	return found{
		state: StatePresent, value: open + strings.Join(shown, ", ") + shut, note: plural(count, "tag"),
	}
}

const hiddenTag = "(hidden)"

// shownRunes is the most characters of a value that a reading shows, unless whole values are asked for.
const shownRunes = 40

// values writes the values of one reading.
type values struct {
	// room is how many more characters of the object are shown.
	room int
}

// pairs writes the first tags of an object of texts, without what may be secret: each is hidden by the rules of the
// member that it is, its name and what stands beside it.
func (v *values) pairs(object spot, most int) []string {
	content := object.node.Content
	var shown []string
	for i := 0; i+1 < len(content) && len(shown) < most && v.room > 0; i += pairSize {
		key, value := hiddenTag, hiddenTag
		if !secretText(content[i].Value) {
			key, _ = v.scalar(content[i])
		}
		if !hidesMember(object.node, content[i].Value, object.depth) && !secretText(content[i+1].Value) {
			value, _ = v.scalar(content[i+1])
		}
		shown = append(shown, key+": "+value)
	}
	return shown
}

// list writes the first tags of a list of texts, without what may be secret.
func (v *values) list(content []*yaml.Node, most int) []string {
	var shown []string
	// afterFlag says that the item before is a flag that names a credential, so that this one holds it.
	afterFlag := false
	for _, item := range content {
		if len(shown) == most || v.room <= 0 {
			break
		}
		text := hiddenTag
		if !afterFlag && !secretText(item.Value) {
			text, _ = v.scalar(item)
		}
		shown = append(shown, text)
		afterFlag = strings.HasPrefix(item.Value, "-") && !strings.Contains(item.Value, "=") && namesSecret(item.Value)
	}
	return shown
}

// scalar writes a scalar, a text quoted and every character that does not print escaped, as far as there is room, and
// says whether it was cut.
func (v *values) scalar(node *yaml.Node) (string, bool) {
	value, mark := node.Value, ""
	runes := 0
	for i := range value {
		if runes == v.room {
			value, mark = value[:i], "…"
			break
		}
		runes++
	}
	v.room -= runes
	quoted := strconv.Quote(value)
	// A number, a boolean and a date are printable as they are written, but for what a block may hold.
	if node.ShortTag() != tagString {
		quoted = quoted[1 : len(quoted)-1]
	}
	return quoted + mark, mark != ""
}
