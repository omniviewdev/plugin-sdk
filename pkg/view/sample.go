package view

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/credentialshape"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// MaxObjectBytes is the most bytes of a sample object.
const MaxObjectBytes = 4 << 20

// Object is a sample of an object of a type, in which an author looks up the paths of a view.
type Object struct {
	root *yaml.Node
	// secret says that the object is of a kind that holds secrets, so that none of its values is shown.
	secret bool
}

// ParseObject reads a sample object, in YAML or JSON, as kubectl get -o yaml writes one. It refuses an alias and a
// repeated key, so that a lookup is bounded and has one answer. Its errors are fixed sentences that quote nothing.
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
	return Object{root: root, secret: kind != nil && namesSecret(kind.Value)}, nil
}

// notAnObject says why the parser could not read a sample, with the line and no word of its diagnostic.
func notAnObject(err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New("the sample is empty")
	}
	if line := lineIn(err.Error()); line > 0 {
		return errors.New("the sample is not valid YAML or JSON at line " + strconv.Itoa(line))
	}
	return errors.New("the sample is not valid YAML or JSON")
}

func checkSample(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode {
		return errors.New("the sample has a YAML alias at line " + strconv.Itoa(node.Line) + ": write the value out")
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
	// Path is the place of the path in the view file, such as /sections/0/items/0/value.
	Path string `json:"path"`
	// Pointer is the path into the object. The pointer of a column is from each item of its table.
	Pointer Path  `json:"pointer"`
	State   State `json:"state"`
	// Value is the value as it is shown: quoted, cut to a short text, and empty when it is not shown.
	Value string `json:"value,omitempty"`
	// Note says what the cell reads the value as, or why it cannot.
	Note string `json:"note,omitempty"`
}

// Read says for each path of a view what the object has there, in the order of the view. A value that may be secret is
// never in it: one under a name of a credential, of a secret or of a payload, one beside such a name, one with the form
// of a credential, a text of several lines or that holds a serialized object, and every value of an object of a kind
// of secrets. A schema can mark a value as secret too, which a sample does not say.
func (o Object) Read(view View) []Reading {
	var out []Reading
	for i := range view.Sections {
		section := &view.Sections[i]
		base := "/sections/" + strconv.Itoa(i)
		add := func(path string, pointer Path, as shape) {
			if pointer != "" {
				out = append(out, o.at(pointer).read(as).reading(base+path, pointer))
			}
		}
		switch section.Kind {
		case SectionFacts:
			for j := range section.Rows {
				row := &section.Rows[j]
				add("/rows/"+strconv.Itoa(j)+"/value", row.Value, shape{row.Cell, row.Unit, row.Roles})
			}
		case SectionMeters:
			for j := range section.Meters {
				meter := &section.Meters[j]
				item, amount := "/items/"+strconv.Itoa(j), shape{cell: CellQuantity, unit: meter.Unit}
				add(item+"/value", meter.Value, amount)
				add(item+"/of", meter.Of, amount)
			}
		case SectionTags:
			add("/items", section.Items, shape{cell: CellTags})
		case SectionTable:
			out = o.table(out, base, section)
		case SectionIdentity, SectionConditions, SectionFields:
		}
	}
	return out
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
	for _, item := range items {
		at := spot{node: item, hidden: s.hidden, depth: s.depth + 1}.walk(column.Value)
		value := at.read(shape{column.Cell, column.Unit, column.Roles})
		if count[value.state] == 0 {
			first[value.state] = value
		}
		count[value.state]++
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
	result.note = in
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
	cell  CellKind
	unit  unit.ID
	roles map[string]string
}

// spot is a place in a sample: the node there, or why there is none.
type spot struct {
	node   *yaml.Node
	hidden bool
	depth  int
	// onWay says what stood in the place of an object on the way, and is empty otherwise.
	onWay string
}

func (o Object) at(path Path) spot {
	return spot{node: o.root, hidden: o.secret}.walk(path)
}

// walk goes down the keys of a path. A place is hidden when the name of a member on the way says that what it holds may
// be secret.
func (s spot) walk(path Path) spot {
	for _, key := range path.Keys() {
		if s.node == nil || s.node.ShortTag() == tagNull {
			return spot{hidden: s.hidden}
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
	address, err := url.Parse(text)
	return err == nil && address.Host != "" && (address.User != nil || address.RawQuery != "")
}

// found is what a spot reads as.
type found struct {
	state State
	value string
	note  string
}

func (f found) reading(path string, pointer Path) Reading {
	return Reading{Path: path, Pointer: pointer, State: f.state, Value: f.value, Note: f.note}
}

func unknown(why string) found { return found{state: StateUnknown, note: why} }

// missing is what a spot reads as when it holds nothing that a cell could be asked about.
func (s spot) missing() (found, bool) {
	switch {
	case s.onWay != "":
		return unknown(s.onWay), true
	case s.node == nil || s.node.ShortTag() == tagNull:
		return found{state: StateAbsent}, true
	}
	return found{}, false
}

// read reads a spot as a cell. A row or a column whose cell could not be read is shown as text.
func (s spot) read(as shape) found {
	if nothing, is := s.missing(); is {
		return nothing
	}
	if as.cell == CellTags {
		return s.tags()
	}
	node := s.node
	if node.Kind != yaml.ScalarNode {
		return unknown(formOf(node) + ", not " + wantedBy(as.cell))
	}
	note, ok := scalarAs(node, as)
	switch {
	case s.hidden || node.ShortTag() == tagString && secretText(node.Value):
		return found{state: StateHidden}
	case !ok:
		return unknown(formOf(node) + ", not " + wantedBy(as.cell))
	}
	return found{state: StatePresent, value: show(node), note: note}
}

// scalarAs says what a cell reads a scalar as, and false when it cannot.
func scalarAs(node *yaml.Node, as shape) (string, bool) {
	tag := node.ShortTag()
	switch as.cell {
	case CellNumber:
		return "number", isNumber(node)
	case CellBool:
		return "bool", tag == "!!bool"
	case CellAge, CellTime:
		if tag == "!!timestamp" {
			return string(as.cell), true
		}
		_, err := time.Parse(time.RFC3339, node.Value)
		return string(as.cell), tag == tagString && err == nil
	case CellStatus:
		role, ok := as.roles[node.Value]
		if !ok {
			role = "no role"
		}
		return "status, " + role, tag == tagString
	case CellQuantity:
		note := "amount"
		if as.unit != "" && as.unit != unit.None {
			note += ", " + string(as.unit)
		}
		if tag == tagString {
			_, ok := ParseAmount(node.Value)
			return note, ok
		}
		return note, isNumber(node)
	case CellText, CellTags:
	}
	return "text", tag == tagString
}

func isNumber(node *yaml.Node) bool {
	if tag := node.ShortTag(); tag != "!!int" && tag != "!!float" {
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
	case CellStatus, CellText, CellTags:
	}
	return "text"
}

// formOf names the form of a node, and nothing of its value.
func formOf(node *yaml.Node) string {
	switch {
	case node.Kind == yaml.MappingNode:
		return "an object"
	case node.Kind == yaml.SequenceNode:
		return "a list"
	case node.ShortTag() == "!!int" || node.ShortTag() == "!!float":
		return "a number"
	case node.ShortTag() == "!!bool":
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
		return unknown(formOf(s.node) + ", not a list")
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
func (s spot) tags() found {
	pairs := s.node.Kind == yaml.MappingNode
	if !pairs && s.node.Kind != yaml.SequenceNode {
		return unknown(formOf(s.node) + ", not a list or an object of texts")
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
	shown, open, shut := shownList(s.node.Content), "[", "]"
	if pairs {
		shown, open, shut = shownPairs(s.node.Content), "{", "}"
	}
	if count > len(shown) {
		shown = append(shown, "…")
	}
	return found{
		state: StatePresent, value: open + strings.Join(shown, ", ") + shut, note: plural(count, "tag"),
	}
}

const hiddenTag = "(hidden)"

// shownPairs writes the first tags of an object of texts, without what may be secret.
func shownPairs(content []*yaml.Node) []string {
	var shown []string
	for i := 0; i+1 < len(content) && len(shown) < maxShownTags; i += pairSize {
		key, value := hiddenTag, hiddenTag
		if !secretText(content[i].Value) {
			key = show(content[i])
		}
		if !namesSecret(content[i].Value) && !secretText(content[i+1].Value) {
			value = show(content[i+1])
		}
		shown = append(shown, key+": "+value)
	}
	return shown
}

// shownList writes the first tags of a list of texts, without what may be secret.
func shownList(content []*yaml.Node) []string {
	var shown []string
	// afterFlag says that the item before is a flag that names a credential, so that this one holds it.
	afterFlag := false
	for _, item := range content[:min(len(content), maxShownTags)] {
		if afterFlag || secretText(item.Value) {
			shown = append(shown, hiddenTag)
		} else {
			shown = append(shown, show(item))
		}
		afterFlag = strings.HasPrefix(item.Value, "-") && !strings.Contains(item.Value, "=") && namesSecret(item.Value)
	}
	return shown
}

// maxShownRunes is the most characters of a value that a reading shows.
const maxShownRunes = 60

// show writes a scalar: a text quoted, with every character that does not print escaped.
func show(node *yaml.Node) string {
	value, cut := node.Value, ""
	runes := 0
	for i := range value {
		if runes == maxShownRunes {
			value, cut = value[:i], "…"
			break
		}
		runes++
	}
	if node.ShortTag() == tagString {
		return strconv.Quote(value) + cut
	}
	// A number, a boolean and a date are printable as they are written, but for what a block may hold.
	quoted := strconv.Quote(value)
	return quoted[1:len(quoted)-1] + cut
}
