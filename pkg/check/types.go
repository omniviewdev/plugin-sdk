package check

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// PackSchema is the schema of a pack file, the value of Pack.Schema.
const PackSchema = "omniview.checks/v1"

// Pack is a file of checks, shipped by a plugin or written by a person.
type Pack struct {
	// Schema is PackSchema.
	Schema string `json:"schema" yaml:"schema"`
	// Checks are the checks of the pack.
	Checks []Check `json:"checks" yaml:"checks"`
}

// Check is one rule. It names a problem, says where it applies, tests a subject with one CEL expression and says how a
// finding of it reads. It holds no code and no host type: the engine that runs it decides what the expressions read.
type Check struct {
	// ID names the check as <owner>/<name>, such as kubernetes/pod.no-memory-limit. The owner is the plugin that ships the
	// check, or user for a check that a person wrote.
	ID string `json:"id" yaml:"id"`
	// Version is a semantic version, such as 1.2.0. A new major number gives every finding of the check a new
	// fingerprint: see Major.
	Version string `json:"version" yaml:"version"`
	// Title names the problem in a few words.
	Title string `json:"title" yaml:"title"`
	// Description says what the problem is and why it matters.
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	// Category is the kind of problem, one of a closed set.
	Category Category `json:"category" yaml:"category"`
	// Class is a dotted taxonomy name, such as resources.memory.oom-after-limit-change, so that checks, fixes and agents
	// speak of one problem in the same words.
	Class string `json:"class,omitempty" yaml:"class,omitempty"`
	// Severity is the step of the severity scale that a finding of the check has. ValidSeverity says which steps a check
	// may have.
	Severity severity.Severity `json:"severity" yaml:"severity"`
	// Maturity says how settled the check is, and so whether it is on by default.
	Maturity Maturity `json:"maturity" yaml:"maturity"`
	// Target says which resources the check applies to.
	Target Target `json:"target" yaml:"target"`
	// Params are the typed knobs of the check by name, which a person can override for a connection. The expressions of
	// the check read them as params.<name>.
	Params map[string]Param `json:"params,omitempty" yaml:"params,omitempty"`
	// Needs lists the inputs beyond the facts of the subject that the check reads, so that only the checks that ask for
	// an input do the work of reading it. The facts are always there.
	Needs []Need `json:"needs,omitempty" yaml:"needs,omitempty"`
	// Bind names the other inputs of the check: the neighbours, the history, the signal, the events, the findings or the
	// detector value that the expressions of the check read as a variable with the name of the binding. A name is a plain
	// identifier, and a binding holds exactly one declaration.
	Bind map[string]Binding `json:"bind,omitempty" yaml:"bind,omitempty"`
	// Each makes the check judge every element of a list of the subject, with one finding for each element, instead of
	// judging the subject as a whole.
	Each *Each `json:"each,omitempty" yaml:"each,omitempty"`
	// Clock is a duration, such as 1m, for a check that compares ages. The check then has a variable, now, that is the
	// time rounded down to this step, and it is judged again at this cadence. It is empty for a check that does not read
	// the time.
	Clock string `json:"clock,omitempty" yaml:"clock,omitempty"`
	// When is the predicate: one CEL expression that is true when the subject, or the element of Each, has the problem.
	When string `json:"when" yaml:"when"`
	// Evidence names the values that explain a finding. The value of a name is a CEL expression that is evaluated only
	// when When is true.
	Evidence map[string]string `json:"evidence,omitempty" yaml:"evidence,omitempty"`
	// Message is the sentence of a finding. A placeholder such as {evidence.name} is filled in from the evidence, the
	// variable of Each or the subject.
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
	// Fixes are the things that can be done about a finding of the check.
	Fixes []Fix `json:"fixes,omitempty" yaml:"fixes,omitempty"`
	// Explains declares that a finding of this check is the cause of findings of other classes on the objects of a related
	// binding.
	Explains []Explain `json:"explains,omitempty" yaml:"explains,omitempty"`
	// SameAs lists classes that mean the same problem as the class of this check, such as a class of alerts that a plugin
	// reports. A finding of one and a finding of the other on one subject show as one problem.
	SameAs []string `json:"same_as,omitempty" yaml:"same_as,omitempty"`
	// Controls map the check to the controls of published frameworks, which posture views group by.
	Controls []Control `json:"controls,omitempty" yaml:"controls,omitempty"`
	// Skill is the key of a skill that an agent may load to work on a finding of the check.
	Skill string `json:"skill,omitempty" yaml:"skill,omitempty"`
	// Docs is the Markdown file that explains the check. It is a path from the plugin's folder, the one that holds
	// plugin.yaml, and not from the file of the check pack.
	Docs string `json:"docs,omitempty" yaml:"docs,omitempty"`
	// Tests names the fixtures that prove what the check does.
	Tests *Tests `json:"tests,omitempty" yaml:"tests,omitempty"`
}

// Explain declares that a finding of a check is the cause of findings of another class on the objects that a related
// binding of the same check reached. The finding of the cause and the findings it explains show as one group, and the
// others stay findings of their own.
//
// A binding that only explains names is no part of the verdict of the check: an evaluation does not read it, so a
// graph that cannot answer leaves the links out and never the finding. A check that fires gives each reason filled
// (Result.Reasons).
type Explain struct {
	// Class is the class of the findings that this check explains. It is a class, or a prefix ending in .*.
	Class string `json:"class" yaml:"class"`
	// Via names the related binding of this check whose objects have the findings.
	Via string `json:"via" yaml:"via"`
	// Reason is the sentence that says why the link exists, in the grammar of Message.
	Reason string `json:"reason" yaml:"reason"`
}

// Control maps a check to one control of a published framework.
type Control struct {
	// Framework names the framework and its version, such as cis-kubernetes-1.9.
	Framework string `json:"framework" yaml:"framework"`
	// ID is the id of the control in the framework, such as 5.2.1.
	ID string `json:"id" yaml:"id"`
}

// Tests names the fixture files of a check, as paths in the pack. A check proves three things: that it fires, that it
// clears, and that it cannot tell. A check that lacks any of the three is not tested.
type Tests struct {
	// Fires are the fixtures in which the check fires.
	Fires []string `json:"fires,omitempty" yaml:"fires,omitempty"`
	// Clears are the fixtures in which the check clears.
	Clears []string `json:"clears,omitempty" yaml:"clears,omitempty"`
	// Unknown are the fixtures in which the check cannot tell.
	Unknown []string `json:"unknown,omitempty" yaml:"unknown,omitempty"`
}

// Target says which resources a check applies to: those of one provider whose type it matches. Its grammar is the
// grammar of the targets of visual rules.
type Target struct {
	// Provider is the provider whose resources the check applies to.
	Provider string `json:"provider" yaml:"provider"`
	// Type is one exact type, "<prefix>/*" for every type that begins with the prefix and a slash, such as ec2/*, or "*"
	// for every type of the provider.
	Type string `json:"type" yaml:"type"`
}

// Param is one typed knob of a check. A person can override its value for a connection, within its schema.
//
// In YAML a param is a mapping of its two members, schema and default. They are read as JSON values and YAML is only
// their syntax, so that the schema dialect has one reader, the one of package action, whichever format a pack is in.
type Param struct {
	// Schema types the value in the one schema dialect of the action contract, and bounds it.
	Schema action.SchemaProperty `json:"schema"`
	// Default is the value that the check runs with until a person overrides it, as one JSON value. It satisfies Schema.
	// It is empty when the param has no default.
	Default json.RawMessage `json:"default,omitempty"`
}

// Each makes a check judge the elements of a list. The check fires and clears once for each element, and the element is
// the part of the finding.
type Each struct {
	// In is the CEL expression of the list, such as self.body.status.containerStatuses.
	In string `json:"in" yaml:"in"`
	// As is the name of the variable that holds one element in the predicate, the evidence and the message.
	As string `json:"as" yaml:"as"`
	// Key is a CEL expression over the element that gives the name of its part. It is <as>.name when empty: see
	// KeyExpression.
	Key string `json:"key,omitempty" yaml:"key,omitempty"`
	// Part is the kind of the part. It is the name of the variable, As, when empty: see PartKind.
	Part string `json:"part,omitempty" yaml:"part,omitempty"`
}

// KeyExpression returns the CEL expression that gives the name of the part of an element: Key, or <as>.name when Key is
// empty.
func (e Each) KeyExpression() string {
	if e.Key != "" {
		return e.Key
	}
	return e.As + ".name"
}

// PartKind returns the kind of the part of an element: Part, or the name of the variable, As, when Part is empty.
func (e Each) PartKind() string {
	if e.Part != "" {
		return e.Part
	}
	return e.As
}

// Need is an input beyond the facts of a subject that a check asks for.
type Need string

// NeedBody says the check reads the body of the subject, the admitted resource value as self.body.
const NeedBody Need = "body"

// Valid reports whether n is a need that a check can have. The zero value is not.
func (n Need) Valid() bool { return n == NeedBody }

// Category is the kind of problem a check finds. The set is closed.
type Category string

const (
	// CategoryAvailability is a subject that is not serving, or will stop serving.
	CategoryAvailability Category = "availability"
	// CategoryReliability is a subject that fails, or is likely to fail, again and again.
	CategoryReliability Category = "reliability"
	// CategorySecurity is an exposure or a weak setting.
	CategorySecurity Category = "security"
	// CategoryPerformance is a subject that is slow, throttled or starved.
	CategoryPerformance Category = "performance"
	// CategoryEfficiency is capacity that is held and not used, or more of it than the work needs.
	CategoryEfficiency Category = "efficiency"
	// CategoryConfiguration is a setting that is wrong, or that has drifted from what was intended.
	CategoryConfiguration Category = "configuration"
	// CategoryHygiene is a leftover or an upkeep task: something unused, outdated or untidy.
	CategoryHygiene Category = "hygiene"
)

// Valid reports whether c is one of the categories. The zero value is not.
func (c Category) Valid() bool {
	switch c {
	case CategoryAvailability, CategoryReliability, CategorySecurity, CategoryPerformance, CategoryEfficiency,
		CategoryConfiguration, CategoryHygiene:
		return true
	default:
		return false
	}
}

// Categories returns the seven categories in a stable order, the order they are declared in. Every call returns a new
// slice, which the caller may change.
func Categories() []Category {
	return []Category{
		CategoryAvailability, CategoryReliability, CategorySecurity, CategoryPerformance, CategoryEfficiency,
		CategoryConfiguration, CategoryHygiene,
	}
}

// Maturity says how settled a check is. The set is closed.
type Maturity string

const (
	// MaturityStable is a check that is on by default. Only a stable check can offer an automatic fix.
	MaturityStable Maturity = "stable"
	// MaturityIncubating is a check that is off by default and that a person turns on for a connection.
	MaturityIncubating Maturity = "incubating"
	// MaturitySandbox is the least settled check. It is turned on for a connection like an incubating one, and a host may
	// offer it only in developer mode.
	MaturitySandbox Maturity = "sandbox"
)

// Valid reports whether m is one of the three maturities. The zero value is not.
func (m Maturity) Valid() bool {
	switch m {
	case MaturityStable, MaturityIncubating, MaturitySandbox:
		return true
	default:
		return false
	}
}

// Maturities returns the three maturities in a stable order, the order they are declared in. Every call returns a new
// slice, which the caller may change.
func Maturities() []Maturity {
	return []Maturity{MaturityStable, MaturityIncubating, MaturitySandbox}
}

// severityRule is the one rule on the severity of a check.
const severityRule = "a check's severity is info, warning, error or fatal: a finding is not a log line"

// ValidSeverity returns nil when s is a step that a check may have: info, warning, error or fatal. It returns an error
// for trace and debug, which are steps of the scale for logs and events, and for the zero value and any text that is
// not a step. The error is the same sentence for every refusal and never contains the text it refuses.
//
// It is the one rule on the severity of a check, and everything that admits a check calls it.
func ValidSeverity(s severity.Severity) error {
	if s != severity.Info && s != severity.Warning && s != severity.Error && s != severity.Fatal {
		return errors.New(severityRule)
	}
	return nil
}

// versionRule is the one rule on the version of a check.
const versionRule = "a check's version is a semantic version such as 1.0.0"

// versionNumbers is the count of numbers in a version: major, minor and patch.
const versionNumbers = 3

// Major returns the major number of c.Version, the number whose change gives every finding of the check a new
// fingerprint. It returns an error unless Version is a semantic version as semver.org defines version 2.0.0, so a check
// whose version cannot be read never gets a fingerprint. The error never contains the version it refuses.
func (c Check) Major() (int, error) {
	major, ok := majorOf(c.Version)
	if !ok {
		return 0, errors.New(versionRule)
	}
	return major, nil
}

// majorOf reads the major number of a semantic version, and reports false when version is not one.
func majorOf(version string) (int, bool) {
	core, build, hasBuild := strings.Cut(version, "+")
	core, pre, hasPre := strings.Cut(core, "-")
	numbers := strings.Split(core, ".")
	if len(numbers) != versionNumbers || slices.ContainsFunc(numbers, isNotVersionNumber) {
		return 0, false
	}
	if (hasPre && !validIdentifiers(pre, true)) || (hasBuild && !validIdentifiers(build, false)) {
		return 0, false
	}
	major, err := strconv.Atoi(numbers[0])
	return major, err == nil
}

// isVersionNumber reports whether s is a number of a version: ASCII digits with no leading zero.
func isVersionNumber(s string) bool {
	return isDigits(s) && (s == "0" || s[0] != '0')
}

func isNotVersionNumber(s string) bool { return !isVersionNumber(s) }

func isDigits(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}

// validIdentifiers reports whether text is a dot-separated list of the identifiers of a pre-release or of build
// metadata: not empty, and made of ASCII letters, digits and hyphens. A pre-release has no leading zero in a number.
func validIdentifiers(text string, numbersHaveNoLeadingZero bool) bool {
	for identifier := range strings.SplitSeq(text, ".") {
		if identifier == "" || strings.ContainsFunc(identifier, isNotIdentifierRune) {
			return false
		}
		if numbersHaveNoLeadingZero && isDigits(identifier) && !isVersionNumber(identifier) {
			return false
		}
	}
	return true
}

func isNotIdentifierRune(r rune) bool {
	return (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && r != '-'
}

// tagString is the YAML tag of text.
const tagString = "!!str"

// UnmarshalYAML reads a param from YAML. Its schema and its default are read as the JSON values they stand for, a date
// such as 2024-01-01 staying the text it was written as, and a member that a param does not have is an error.
func (p *Param) UnmarshalYAML(node *yaml.Node) error {
	var members map[string]yaml.Node
	if err := node.Decode(&members); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if name != "schema" && name != "default" {
			member := members[name]
			return fmt.Errorf("line %d: a param has a schema and a default, and no member %q", member.Line, name)
		}
	}
	var param Param
	if member, ok := members["schema"]; ok {
		data, err := yamlAsJSON(&member)
		if err == nil {
			err = param.Schema.UnmarshalJSON(data)
		}
		if err != nil {
			return fmt.Errorf("line %d: the schema of a param: %w", member.Line, err)
		}
	}
	if member, ok := members["default"]; ok {
		data, err := yamlAsJSON(&member)
		if err != nil {
			return fmt.Errorf("line %d: the default of a param: %w", member.Line, err)
		}
		param.Default = data
	}
	*p = param
	return nil
}

// MarshalYAML writes a param as YAML, its schema first. The members are the JSON values of the param, so the schema
// keeps the spelling of the dialect, minLength and additionalProperties among them.
func (p Param) MarshalYAML() (any, error) {
	schema, err := json.Marshal(p.Schema)
	if err != nil {
		return nil, err
	}
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if err = appendMember(node, "schema", schema); err != nil {
		return nil, err
	}
	if len(p.Default) > 0 {
		if err = appendMember(node, "default", p.Default); err != nil {
			return nil, err
		}
	}
	return node, nil
}

// appendMember adds to a mapping node the member name, whose value is the JSON value data.
func appendMember(mapping *yaml.Node, name string, data []byte) error {
	value, err := jsonAsYAML(data)
	if err != nil {
		return err
	}
	key := &yaml.Node{Kind: yaml.ScalarNode, Tag: tagString, Value: name}
	mapping.Content = append(mapping.Content, key, value)
	return nil
}

// yamlAsJSON reads a YAML node as the compact JSON value it stands for. JSON has no dates, so a scalar that YAML would
// read as a timestamp stays the text it was written as.
func yamlAsJSON(node *yaml.Node) ([]byte, error) {
	untimestamp(node)
	var value any
	if err := node.Decode(&value); err != nil {
		return nil, err
	}
	return canonicalJSON(value)
}

// untimestamp makes every scalar below node that would be a timestamp a string. It follows no alias, because an alias
// can refer to an ancestor, and a node that an alias refers to is reached where it is defined.
func untimestamp(node *yaml.Node) {
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!timestamp" {
		node.Tag = tagString
	}
	for _, child := range node.Content {
		untimestamp(child)
	}
}

// jsonAsYAML reads one JSON value as a YAML node, keeping the order of the members of an object and the text of a
// number.
func jsonAsYAML(data []byte) (*yaml.Node, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return yamlValue(decoder)
}

func yamlValue(decoder *json.Decoder) (*yaml.Node, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token := token.(type) {
	case json.Delim:
		return yamlCollection(decoder, token)
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tagString, Value: token}, nil
	case json.Number:
		tag := "!!int"
		if strings.ContainsAny(token.String(), ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: token.String()}, nil
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(token)}, nil
	default:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
}

// yamlCollection reads the members of the array or the object that open begins, and its closing delimiter.
func yamlCollection(decoder *json.Decoder, open json.Delim) (*yaml.Node, error) {
	node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	isObject := open == '{'
	if isObject {
		node.Kind, node.Tag = yaml.MappingNode, "!!map"
	}
	for decoder.More() {
		if isObject {
			name, err := yamlValue(decoder)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, name)
		}
		value, err := yamlValue(decoder)
		if err != nil {
			return nil, err
		}
		node.Content = append(node.Content, value)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return node, nil
}
