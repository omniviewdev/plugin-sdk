package resourcev2

import (
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Type presentation. A plugin states how a type reads as data in its catalog, so
// a host can draw a list and a detail of every type with no screen written for
// it: which columns a list has, where the creation time and the status word are,
// which word means which role, where the conditions are and which paths the
// server owns. The host reads none of the plugin's code and none of its words.
//
// The block travels only to a host that announced FeatureTypePresentation, so a
// host that predates it is never sent a field its strict admission would refuse.
// It is separate from FeaturePresentation and PresentationProvider, which serve
// the column definitions of the earlier interface and are not touched.

// Bounds of a type's presentation. Text bounds count UTF-8 bytes.
const (
	MaxPresentationColumns       = 32  // columns of one type
	MaxPresentationStatusRoles   = 64  // status words of one type
	MaxPresentationReadOnlyPaths = 64  // read-only paths of one type
	MaxFieldPathSegments         = 16  // segments of one path
	MaxFieldPathSegmentBytes     = 256 // one segment
	MaxColumnIDBytes             = 64
	MaxColumnTitleBytes          = 64
	MaxColumnDescriptionBytes    = 256
	MaxStatusWordBytes           = 128 // a status word, and a condition type that gives one
	MaxPresentationGroupBytes    = 64
)

// MaxPresentationStatusConditions bounds the status conditions of one type.
const MaxPresentationStatusConditions = 4

// CellKind is how a host draws the value of a column.
type CellKind string

// The closed set of cell kinds. The SDK names them as text and imports nothing of
// a host.
const (
	CellKindText   CellKind = "text"
	CellKindNumber CellKind = "number"
	CellKindBool   CellKind = "bool"
	CellKindAge    CellKind = "age"
	CellKindTime   CellKind = "time"
	CellKindStatus CellKind = "status"
)

// The seven roles a status word can take.
const (
	StatusRoleHealthy   = "healthy"
	StatusRoleRunning   = "running"
	StatusRoleProgress  = "progress"
	StatusRoleAttention = "attention"
	StatusRoleError     = "error"
	StatusRoleStopped   = "stopped"
	StatusRoleInfo      = "info"
)

// ListMode says whether a host may serve an unscoped list of a type.
type ListMode string

const (
	// ListModeDefault, the empty mode, lets a host serve an unscoped list.
	ListModeDefault ListMode = ""
	// ListModeNone says the type is listed only where its plugin lists it, such as
	// under a parent, and a host serves no list of it.
	ListModeNone ListMode = "none"
)

// FieldPath names one place in the body of a record by plain keys from the root.
// It has one to MaxFieldPathSegments segments of one to MaxFieldPathSegmentBytes
// bytes. A segment is a key and nothing more: it has no wildcard, filter or index,
// so it holds none of "*", "?", "[" or "]", is not made of digits alone and holds
// no control character.
type FieldPath []string

// TypePresentation is what a plugin declares about how a type reads. Every part is
// optional and a host never derives a default for one that is missing.
type TypePresentation struct {
	// Columns are the columns of a list of the type, at most MaxPresentationColumns.
	// Printer columns differ per version of a type: send the columns of the
	// representation the type serves. A host never merges them.
	Columns []ColumnHint `json:"columns,omitempty"`
	// CreatedField is where the creation time is.
	CreatedField FieldPath `json:"createdField,omitempty"`
	// StatusField is where the status word is. With StatusConditions, it is used
	// when they give no word.
	StatusField FieldPath `json:"statusField,omitempty"`
	// StatusRoles maps a status word to one of the seven StatusRole values, at most
	// MaxPresentationStatusRoles words. A word it does not name has no role.
	StatusRoles map[string]string `json:"statusRoles,omitempty"`
	// ConditionsField says where the list of conditions is.
	ConditionsField *ConditionsHint `json:"conditionsField,omitempty"`
	// StatusConditions takes the type's status word from a condition of the record, at
	// most MaxPresentationStatusConditions entries. It needs ConditionsField, which
	// says where the conditions are: without it the entries do nothing, and
	// ValidateAuthoredCatalog refuses the declaration. It does not change a column:
	// a column of CellKindStatus always reads its own Path.
	//
	// A host looks for the entries in their order. The first entry whose Type the
	// record has a condition of decides, and no later entry is looked for; of two
	// conditions of that type, the first of the record's list counts. The word is the
	// entry's True when the condition's status is true and its False when the status
	// is false, and StatusRoles gives the role of that word. A status is true when the
	// status member is the boolean true or the text "true" in any ASCII case, and false
	// likewise. When there is no word (the status is neither, or the entry's word for
	// it is empty), and when the record has a condition of no listed type, StatusField
	// applies as it does without this member. An entry with one word still ends the
	// search: list it last, unless StatusField is wanted for its other outcome.
	//
	// It travels only to a host that announced FeatureStatusConditions.
	StatusConditions []StatusCondition `budget:"free-when-absent" json:"statusConditions,omitempty"`
	// LeavingField is where the time is at which the object was asked to go. Only a time of RFC 3339 counts there: any
	// other value, and none, says nothing. While a record has such a time, a host says Deleting for its status, over
	// every condition and StatusField, with since when. The word and its role are the host's: neutral at first, a
	// warning once it has taken longer than the host allows. Declare it for a type whose objects stay until something
	// lets them go.
	//
	// It travels only to a host that announced FeatureLeavingField.
	LeavingField FieldPath `budget:"free-when-absent" json:"leavingField,omitempty"`
	// ReadOnlyPaths are the paths the server owns: a person never writes them, and
	// a diff of an edit leaves them out. At most MaxPresentationReadOnlyPaths.
	ReadOnlyPaths []FieldPath `json:"readOnlyPaths,omitempty"`
	// Group is the plugin's own grouping word, at most MaxPresentationGroupBytes
	// bytes. A host reads none of it: it is for the plugin's own sidebar.
	Group string `json:"group,omitempty"`
	// List is ListModeDefault or ListModeNone.
	List ListMode `json:"list,omitempty"`
}

// ColumnHint is one column of a list.
type ColumnHint struct {
	// ID is stable within the type.
	ID    string `json:"id"`
	Title string `json:"title"`
	// Path is where the value is in the body of a record. A column of CellKindStatus
	// reads it too: StatusConditions do not apply to a column.
	Path FieldPath `json:"path"`
	Cell CellKind  `json:"cell"`
	// Priority is 0 for a column that is always shown and 1 for one that wide
	// screens show.
	Priority    int    `json:"priority"`
	Description string `json:"description,omitempty"`
}

// StatusCondition names one condition type and the status word for each outcome of
// it. See TypePresentation.StatusConditions for how a host reads it.
type StatusCondition struct {
	// Type is the condition type as a record spells it, compared byte for byte with
	// the member that ConditionsHint.Type names. It is 1 to MaxStatusWordBytes bytes.
	Type string `json:"type"`
	// True is the status word when the condition is true, and False when it is false,
	// each at most MaxStatusWordBytes bytes. An empty one is no word. At least one of
	// the two is set.
	True  string `json:"true,omitempty"`
	False string `json:"false,omitempty"`
}

// ConditionsHint says where the conditions of a record are and which member of each
// condition holds what. Type is required, and so is exactly one of Status and WithoutStatus; the rest are optional.
type ConditionsHint struct {
	Path    FieldPath `json:"path"`
	Type    string    `json:"type"`
	Status  string    `json:"status,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	Message string    `json:"message,omitempty"`
	Time    string    `json:"time,omitempty"`
	// WithoutStatus says that the conditions of the type have no status member: each is listed while it holds, as an
	// error or a warning is. A host draws them with no verdict of their own. It travels only to a host that announced
	// FeatureConditionsWithoutStatus; another is sent the block without the conditions.
	WithoutStatus bool `budget:"free-when-absent" json:"withoutStatus,omitempty"`
}

// Validate checks every bound and rule of the declaration. A nil declaration is
// valid and declares nothing. A count or a size over its bound is RESOURCE_LIMIT;
// any other violation is INVALID_REQUEST.
func (p *TypePresentation) Validate() error {
	if p == nil {
		return nil
	}
	if len(p.Columns) > MaxPresentationColumns {
		return limited("presentation declares too many columns")
	}
	if len(p.StatusRoles) > MaxPresentationStatusRoles {
		return limited("presentation declares too many status words")
	}
	if len(p.ReadOnlyPaths) > MaxPresentationReadOnlyPaths {
		return limited("presentation declares too many read-only paths")
	}
	if len(p.StatusConditions) > MaxPresentationStatusConditions {
		return limited("presentation declares too many status conditions")
	}
	if err := validateColumns(p); err != nil {
		return err
	}
	if err := validateOptionalPath(p.CreatedField); err != nil {
		return err
	}
	if err := validateOptionalPath(p.StatusField); err != nil {
		return err
	}
	if err := validateOptionalPath(p.LeavingField); err != nil {
		return err
	}
	if err := validateStatusRoles(p.StatusRoles); err != nil {
		return err
	}
	if err := validateConditionsHint(p.ConditionsField); err != nil {
		return err
	}
	if err := validateStatusConditions(p); err != nil {
		return err
	}
	if err := validateReadOnlyPaths(p.ReadOnlyPaths); err != nil {
		return err
	}
	if err := validateBoundedTextOrEmpty(p.Group, MaxPresentationGroupBytes, "group"); err != nil {
		return err
	}
	switch p.List {
	case ListModeDefault, ListModeNone:
	default:
		return invalid("presentation list mode is unknown")
	}
	return nil
}

func validateStatusRoles(roles map[string]string) error {
	for word, role := range roles {
		if err := validateBoundedText(word, MaxStatusWordBytes, "status word"); err != nil {
			return err
		}
		if !isStatusRole(role) {
			return invalid("presentation status word has a role outside the seven")
		}
	}
	return nil
}

// validateAuthored is Validate with the rules that only the author of a declaration
// meets: what breaks one of them does nothing where a block is encoded or read, so
// a host that withholds a member of a block it was sent can still encode it.
func (p *TypePresentation) validateAuthored() error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p != nil && len(p.StatusConditions) > 0 && p.ConditionsField == nil {
		return invalid("presentation has status conditions and no conditions field")
	}
	if p != nil && len(p.StatusConditions) > 0 && p.ConditionsField.WithoutStatus {
		return invalid("presentation has status conditions and its conditions have no status")
	}
	return nil
}

func validateStatusConditions(p *TypePresentation) error {
	for i := range p.StatusConditions {
		condition := &p.StatusConditions[i]
		if err := validateStatusCondition(condition); err != nil {
			return err
		}
		for j := range i {
			if p.StatusConditions[j].Type == condition.Type {
				return invalid("presentation declares a status condition type twice")
			}
		}
	}
	return nil
}

// validateStatusCondition checks one status condition alone.
func validateStatusCondition(c *StatusCondition) error {
	if err := validateBoundedText(c.Type, MaxStatusWordBytes, "status condition type"); err != nil {
		return err
	}
	if c.True == "" && c.False == "" {
		return invalid("presentation status condition gives no word")
	}
	if err := validateBoundedTextOrEmpty(c.True, MaxStatusWordBytes, "status word"); err != nil {
		return err
	}
	return validateBoundedTextOrEmpty(c.False, MaxStatusWordBytes, "status word")
}

func validateReadOnlyPaths(paths []FieldPath) error {
	for i, path := range paths {
		if err := validateFieldPath(path); err != nil {
			return err
		}
		for _, previous := range paths[:i] {
			if slices.Equal(previous, path) {
				return invalid("presentation declares a read-only path twice")
			}
		}
	}
	return nil
}

func validateColumns(p *TypePresentation) error {
	for i := range p.Columns {
		column := &p.Columns[i]
		if err := validateColumn(column); err != nil {
			return err
		}
		if column.Cell == CellKindStatus && len(p.StatusRoles) == 0 {
			return invalid("presentation has a status column and no status roles")
		}
		for j := range i {
			if p.Columns[j].ID == column.ID {
				return invalid("presentation declares a column id twice")
			}
		}
	}
	return nil
}

// validateColumn checks one column alone, not against its siblings or the roles.
func validateColumn(c *ColumnHint) error {
	if err := validateBoundedText(c.ID, MaxColumnIDBytes, "column id"); err != nil {
		return err
	}
	if err := validateBoundedText(c.Title, MaxColumnTitleBytes, "column title"); err != nil {
		return err
	}
	if len(c.Path) == 0 {
		return invalid("presentation column has no path")
	}
	if err := validateFieldPath(c.Path); err != nil {
		return err
	}
	switch c.Cell {
	case CellKindText, CellKindNumber, CellKindBool, CellKindAge, CellKindTime, CellKindStatus:
	default:
		return invalid("presentation column has an unknown cell kind")
	}
	if c.Priority != 0 && c.Priority != 1 {
		return invalid("presentation column priority is 0 or 1")
	}
	return validateBoundedTextOrEmpty(c.Description, MaxColumnDescriptionBytes, "column description")
}

func validateConditionsHint(c *ConditionsHint) error {
	if c == nil {
		return nil
	}
	if len(c.Path) == 0 {
		return invalid("presentation conditions have no path")
	}
	if err := validateFieldPath(c.Path); err != nil {
		return err
	}
	if c.Type == "" {
		return invalid("presentation conditions name no type member")
	}
	if (c.Status == "") != c.WithoutStatus {
		return invalid("presentation conditions name a status member or say that they have none, one of the two")
	}
	members := [...]string{c.Type, c.Status, c.Reason, c.Message, c.Time}
	for i, member := range members {
		if member == "" {
			continue
		}
		if err := validateFieldPathSegment(member); err != nil {
			return err
		}
		if slices.Contains(members[:i], member) {
			return invalid("presentation conditions name one member twice")
		}
	}
	return nil
}

// validateOptionalPath admits a path that is unset, which is an empty one, or
// valid.
func validateOptionalPath(path FieldPath) error {
	if len(path) == 0 {
		return nil
	}
	return validateFieldPath(path)
}

// ValidateMemberPath checks a path of the keys of nested objects: one to MaxFieldPathSegments keys, none of which
// holds "*", "?", "[", "]" or an invisible character, or names a member that every object inherits. It differs from the
// rules of a presentation's paths (see FieldPath) in one thing: a key may be made of digits, as the key of a map of
// ports is. The reader of such a path refuses an index by what it finds: where there is a list, a key is none.
func ValidateMemberPath(path FieldPath) error {
	return validatePath(path, func(segment string) error { return validatePlainSegment(segment, true) })
}

func validateFieldPath(path FieldPath) error { return validatePath(path, validateFieldPathSegment) }

// validatePath holds a path to its length and each of its segments to a rule.
func validatePath(path FieldPath, check func(string) error) error {
	if len(path) == 0 {
		return invalid("presentation path is empty")
	}
	if len(path) > MaxFieldPathSegments {
		return limited("presentation path has too many segments")
	}
	for _, segment := range path {
		if err := check(segment); err != nil {
			return err
		}
	}
	return nil
}

// validateFieldPathSegment admits a plain key: bounded text with none of the
// characters a path syntax gives a meaning ("*", "?", "[" and "]"), that is not a
// number (a number is an index, not a key) and that is not the name of a member
// every object inherits (see isPrototypeKey).
//
// A segment is one literal key, as the body of a record spells it. It is never a
// dotted path, and no escape is read in it: "a.b" is one key with a dot in it, and
// "a~1b" is a key with a tilde in it, not a JSON Pointer.
func validateFieldPathSegment(segment string) error { return validateKeySegment(segment, true) }

// validateKeySegment is validateFieldPathSegment, and with refuseInherited unset it admits the names of inherited
// members as keys, which a patch path does: there they are plain data.
func validateKeySegment(segment string, refuseInherited bool) error {
	if err := validatePlainSegment(segment, refuseInherited); err != nil {
		return err
	}
	if !strings.ContainsFunc(segment, func(r rune) bool { return r < '0' || r > '9' }) {
		return invalid("presentation path segment is an index, not a key")
	}
	return nil
}

// validatePlainSegment is validateKeySegment without the refusal of a key of digits.
func validatePlainSegment(segment string, refuseInherited bool) error {
	if err := validateBoundedText(segment, MaxFieldPathSegmentBytes, "path segment"); err != nil {
		return err
	}
	if strings.ContainsAny(segment, "*?[]") {
		return invalid("presentation path segment is not a plain key")
	}
	if refuseInherited && isPrototypeKey(segment) {
		return invalid("presentation path segment names an inherited member")
	}
	return nil
}

func validateBoundedText(s string, limit int, what string) error {
	if s == "" {
		return invalid("presentation " + what + " is empty")
	}
	return validateBoundedTextOrEmpty(s, limit, what)
}

func validateBoundedTextOrEmpty(s string, limit int, what string) error {
	if len(s) > limit {
		return limited("presentation " + what + " exceeds its byte limit")
	}
	if !plainPresentationText(s) {
		return invalid("presentation " + what + " is not plain UTF-8 text")
	}
	return nil
}

// plainPresentationText reports whether s is valid UTF-8 with no control character
// of either range (C0, C1 and delete), no formatting character (category Cf: the
// bidirectional marks, embeddings, overrides and isolates, the zero-width joiners,
// the byte order mark, the tag characters) and no line or paragraph separator. A
// plain space is text. The rule is the one the search keywords hold, and it holds
// the members of a presentation only: the older members keep the rules they had.
func plainPresentationText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	})
}

// isPrototypeKey names the members that a reader which walks an object by property
// name finds on every object, whether or not the record holds them. A path never
// names one, so a host that reads a path with such a reader reads no inherited
// member by accident or on purpose.
func isPrototypeKey(segment string) bool {
	switch segment {
	case "__proto__", "constructor", "prototype":
		return true
	}
	return false
}

func isStatusRole(role string) bool {
	switch role {
	case StatusRoleHealthy, StatusRoleRunning, StatusRoleProgress, StatusRoleAttention, StatusRoleError,
		StatusRoleStopped, StatusRoleInfo:
		return true
	}
	return false
}

// Clone returns a deep copy that shares no storage with p. It keeps a nil slice
// nil and an empty one empty, and holds every path in one backing array.
func (p *TypePresentation) Clone() *TypePresentation {
	if p == nil {
		return nil
	}
	out := *p
	total := len(p.CreatedField) + len(p.StatusField) + len(p.LeavingField)
	for i := range p.Columns {
		total += len(p.Columns[i].Path)
	}
	if p.ConditionsField != nil {
		total += len(p.ConditionsField.Path)
	}
	for _, path := range p.ReadOnlyPaths {
		total += len(path)
	}
	backing := make([]string, 0, total)
	take := func(path FieldPath) FieldPath {
		if path == nil {
			return nil
		}
		start := len(backing)
		backing = append(backing, path...)
		return backing[start:len(backing):len(backing)]
	}
	out.CreatedField = take(p.CreatedField)
	out.StatusField = take(p.StatusField)
	out.LeavingField = take(p.LeavingField)
	if p.Columns != nil {
		out.Columns = make([]ColumnHint, len(p.Columns))
		for i := range p.Columns {
			out.Columns[i] = p.Columns[i]
			out.Columns[i].Path = take(p.Columns[i].Path)
		}
	}
	out.StatusRoles = maps.Clone(p.StatusRoles)
	out.StatusConditions = slices.Clone(p.StatusConditions)
	if p.ConditionsField != nil {
		conditions := *p.ConditionsField
		conditions.Path = take(conditions.Path)
		out.ConditionsField = &conditions
	}
	if p.ReadOnlyPaths != nil {
		out.ReadOnlyPaths = make([]FieldPath, len(p.ReadOnlyPaths))
		for i, path := range p.ReadOnlyPaths {
			out.ReadOnlyPaths[i] = take(path)
		}
	}
	return &out
}

// UnmarshalJSON decodes TypePresentation, rejecting duplicate members, unknown
// fields, nulls and invalid values.
func (p *TypePresentation) UnmarshalJSON(data []byte) error {
	if err := admitPresentationJSON(data, (*jsonTreeReader).presentationBlock); err != nil {
		return err
	}
	type plain TypePresentation
	var out plain
	if _, err := decodeDomainObject(data, &out); err != nil {
		return err
	}
	value := TypePresentation(out)
	if err := value.Validate(); err != nil {
		return err
	}
	*p = value
	return nil
}

// UnmarshalJSON decodes ColumnHint, rejecting duplicate members, unknown fields,
// nulls and invalid values.
func (c *ColumnHint) UnmarshalJSON(data []byte) error {
	if err := admitPresentationJSON(data, (*jsonTreeReader).presentationColumn); err != nil {
		return err
	}
	type plain ColumnHint
	var out plain
	if _, err := decodeDomainObject(data, &out, "id", "title", "path", "cell"); err != nil {
		return err
	}
	value := ColumnHint(out)
	if err := validateColumn(&value); err != nil {
		return err
	}
	*c = value
	return nil
}

// UnmarshalJSON decodes StatusCondition, rejecting duplicate members, unknown
// fields, nulls and invalid values.
func (c *StatusCondition) UnmarshalJSON(data []byte) error {
	if err := admitPresentationJSON(data, (*jsonTreeReader).presentationStatusCondition); err != nil {
		return err
	}
	type plain StatusCondition
	var out plain
	if _, err := decodeDomainObject(data, &out, "type"); err != nil {
		return err
	}
	value := StatusCondition(out)
	if err := validateStatusCondition(&value); err != nil {
		return err
	}
	*c = value
	return nil
}

// UnmarshalJSON decodes ConditionsHint, rejecting duplicate members, unknown
// fields, nulls and invalid values.
func (c *ConditionsHint) UnmarshalJSON(data []byte) error {
	if err := admitPresentationJSON(data, (*jsonTreeReader).presentationConditions); err != nil {
		return err
	}
	type plain ConditionsHint
	var out plain
	if _, err := decodeDomainObject(data, &out, "path", "type"); err != nil {
		return err
	}
	value := ConditionsHint(out)
	if err := validateConditionsHint(&value); err != nil {
		return err
	}
	*c = value
	return nil
}
