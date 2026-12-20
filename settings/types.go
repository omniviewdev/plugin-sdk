package settings

// SettingType identifies the form control and expected value family for a preference.
type SettingType string

const (
	// Text is the type for a text field entry.
	Text SettingType = "text"
	// Select is the type for a single-select field entry.
	Select SettingType = "select"
	// MultiSelect is the type for a multi-select field entry.
	MultiSelect SettingType = "multiselect"
	// Integer is the type for an integer field entry.
	Integer SettingType = "integer"
	// Float is the type for a float field entry.
	Float SettingType = "float"
	// Toggle is the type for a toggle field entry.
	Toggle SettingType = "toggle"
	// Color is the type for a color field entry.
	Color SettingType = "color"
	// DateTime is the type for a date time field entry.
	DateTime SettingType = "datetime"
	// Password is the type for a password field entry.
	Password SettingType = "password"
)

// SettingFileSelection describes file-picker capabilities and initial selection.
// Extensions is caller-owned; an empty slice does not restrict extensions.
type SettingFileSelection struct {
	// Whether file selection should be allowed.
	Enabled bool `json:"enabled"`
	// Allow the selection of folders.
	AllowFolders bool `json:"allowFolders"`
	// The allowed extensions that should be selectable.
	Extensions []string `json:"extensions"`
	// Multiple files can be selected.
	Multiple bool `json:"multiple"`
	// Whether the file selection should be saved as a relative path.
	Relative bool `json:"relative"`
	// DefaultPath is the default path for the file selection.
	DefaultPath string `json:"defaultPath"`
}

// AllSettingTypes is a list of all setting types. Necessary for Wails
// to bind the enums.
//
//nolint:gochecknoglobals // this is a necessary for enum binding
var AllSettingTypes = []struct {
	Value  SettingType
	TSName string
}{
	{Text, "TEXT"},
	{Select, "SELECT"},
	{MultiSelect, "MULTISELECT"},
	{Integer, "INTEGER"},
	{Float, "FLOAT"},
	{Toggle, "TOGGLE"},
	{Color, "COLOR"},
	{DateTime, "DATETIME"},
	{Password, "PASSWORD"},
}

// SettingOption pairs a selectable value with its display metadata.
type SettingOption struct {
	// Label is the human readable label of the option
	Label string `json:"label"`
	// Description is an optional human readable description of the option
	Description string `json:"description"`
	// Value is the value of the option
	Value any `json:"value"`
	// Disabled shows the option but prevents choosing it.
	Disabled bool `json:"disabled,omitempty"`
	// Group is an optgroup label.
	Group string `json:"group,omitempty"`
}

// DisplayHint selects an alternative rendering for a setting's control.
type DisplayHint string

const (
	// DisplaySegmented renders a select as a segmented control.
	DisplaySegmented DisplayHint = "segmented"
	// DisplaySlider renders a number as a slider.
	DisplaySlider DisplayHint = "slider"
	// DisplayRadio renders a select as a radio group.
	DisplayRadio DisplayHint = "radio"
	// DisplayTextarea renders text as a multi-line field.
	DisplayTextarea DisplayHint = "textarea"
	// DisplayList renders an array as an editable list.
	DisplayList DisplayHint = "list"
	// DisplayColor renders text as a color field.
	DisplayColor DisplayHint = "color"
	// DisplayMono renders text in a monospace face.
	DisplayMono DisplayHint = "mono"
)

// AllDisplayHints lists every display hint. Necessary for Wails to bind the enum.
//
//nolint:gochecknoglobals // this is a necessary for enum binding
var AllDisplayHints = []struct {
	Value  DisplayHint
	TSName string
}{
	{DisplaySegmented, "SEGMENTED"},
	{DisplaySlider, "SLIDER"},
	{DisplayRadio, "RADIO"},
	{DisplayTextarea, "TEXTAREA"},
	{DisplayList, "LIST"},
	{DisplayColor, "COLOR"},
	{DisplayMono, "MONO"},
}

// Condition is a predicate over sibling setting values. Exactly one form is used:
// a leaf (Setting plus at most one of Equals, NotEquals, In, Truthy) or a
// combinator (All or Any). A leaf with no operator tests that the setting is truthy.
type Condition struct {
	// Setting is the ID of a sibling setting in the same Category.
	Setting string `json:"setting,omitempty"`
	// Equals matches when the sibling value equals this value.
	Equals any `json:"equals,omitempty"`
	// NotEquals matches when the sibling value differs from this value.
	NotEquals any `json:"notEquals,omitempty"`
	// In matches when the sibling value equals any listed value.
	In []any `json:"in,omitempty"`
	// Truthy matches when the sibling value's truthiness equals this flag.
	Truthy *bool `json:"truthy,omitempty"`
	// All matches when every nested condition matches.
	All []Condition `json:"all,omitempty"`
	// Any matches when at least one nested condition matches.
	Any []Condition `json:"any,omitempty"`
}

// clone returns a deep copy; nil stays nil.
func (c *Condition) clone() *Condition {
	if c == nil {
		return nil
	}
	cp := *c
	cp.Equals = CloneValue(c.Equals)
	cp.NotEquals = CloneValue(c.NotEquals)
	if c.In != nil {
		cp.In = make([]any, len(c.In))
		for i, v := range c.In {
			cp.In[i] = CloneValue(v)
		}
	}
	if c.Truthy != nil {
		t := *c.Truthy
		cp.Truthy = &t
	}
	cp.All = cloneConditions(c.All)
	cp.Any = cloneConditions(c.Any)
	return &cp
}

func cloneConditions(in []Condition) []Condition {
	if in == nil {
		return nil
	}
	out := make([]Condition, len(in))
	for i := range in {
		out[i] = *in[i].clone()
	}
	return out
}

func cloneFloat(f *float64) *float64 {
	if f == nil {
		return nil
	}
	v := *f
	return &v
}
