package signals

import (
	"slices"
	"strings"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// Target says which resources a descriptor applies to: those of one provider whose type it matches. It has the grammar
// of the targets of visual rules and of the targets of checks, which pkg/check holds too: this package may not import
// pkg/check, so the grammar is written here once more, and Matches is the one reader of it.
type Target struct {
	// Provider is the provider whose resources the descriptor applies to.
	Provider string
	// Type is one exact type, "<prefix>/*" for every type that begins with the prefix and a slash, such as ec2/*, or
	// "*" for every type of the provider.
	Type string
}

// Matches reports whether the target holds a resource of the provider and the type.
func (t Target) Matches(provider, typ string) bool {
	if t.Provider != provider {
		return false
	}
	if t.Type == "*" || t.Type == typ {
		return true
	}
	prefix, wildcard := strings.CutSuffix(t.Type, "*")
	return wildcard && strings.HasSuffix(prefix, "/") && strings.HasPrefix(typ, prefix)
}

// Applies says which subjects a descriptor applies to: the connection itself, and the resources that match one of its
// targets. It is never empty.
type Applies struct {
	// Connection is true when the descriptor applies to the connection itself, which is a subject that has no resource.
	Connection bool
	// Targets are the resources that it applies to. There are at most MaxTargets and none is repeated.
	Targets []Target
}

// Covers reports whether the descriptor applies to the subject. A part of a resource is covered by what covers the
// resource.
func (a Applies) Covers(subject resourcev2.Subject) bool {
	ref := subject.Reference
	if ref == nil {
		return a.Connection
	}
	for _, target := range a.Targets {
		if target.Matches(ref.Address.Provider, ref.Address.Type) {
			return true
		}
	}
	return false
}

// RecipeParam is one parameter of a recipe: a name and the text of its value.
type RecipeParam struct {
	Name  string
	Value string
}

// Recipe is the recipe of an owner: a signal that its plugin defines in terms of another source, which another plugin
// evaluates. The host never reads a recipe. It carries it from the descriptor to the evaluator in a QueryRequest as it
// is, so that nothing of it is ever formatted into a command, a query or a path.
type Recipe struct {
	// ID is the id of the signal that the recipe defines: that of its descriptor, and in a query one of
	// QueryRequest.Signals. It is at most MaxNameBytes.
	ID string
	// Evaluator names what evaluates the recipe, as the owner and the evaluator agree on it. It is at most MaxIDBytes.
	Evaluator string
	// Expression is the recipe, in the evaluator's own language. It is at most MaxRecipeExpressionBytes.
	Expression string
	// Params are the values that the expression takes: at most MaxRecipeParams, each with a name that is not repeated.
	Params []RecipeParam
	// Unit is the unit of the values that the recipe evaluates to, which an evaluator puts on its frames. A new
	// publisher sets it to the unit of the recipe's signal (Catalog.ValidatePublished). It is empty in a catalog from
	// before the member, or a unit of the registry.
	Unit unit.ID
}

// RecipeUsable reports whether another plugin may evaluate the recipe of the descriptor for its signal: the signal is
// a metric, and the recipe is named by it and in its unit. A descriptor whose recipe may not be is still a signal: an
// installed plugin may hold such a recipe, from before the rule.
func (d Descriptor) RecipeUsable() bool {
	return d.Recipe != nil && (d.Kind == KindSeries || d.Kind == KindNumeric) && d.Recipe.ID == d.ID &&
		d.Recipe.Unit == d.Unit
}

// ValidatePublished is Validate for the catalog that a publisher builds now, which the SDK's server and signalstest
// ask for: it also refuses a recipe that is not usable (Descriptor.RecipeUsable), with RuleRecipe. A host validates
// with Validate, which refuses no installed plugin for it.
func (c Catalog) ValidatePublished() error {
	if err := c.Validate(); err != nil {
		return err
	}
	for i := range c.Descriptors {
		if d := &c.Descriptors[i]; d.Recipe != nil && !d.RecipeUsable() {
			return refuseFrame(RuleRecipe,
				"a recipe is not of a series or a numeric signal, or is not named by its signal and in its unit")
		}
	}
	return nil
}

// Size returns the bytes of the texts of the recipe.
func (r Recipe) Size() int {
	size := len(r.ID) + len(r.Evaluator) + len(r.Expression) + len(r.Unit)
	for i := range r.Params {
		size += len(r.Params[i].Name) + len(r.Params[i].Value)
	}
	return size
}

// Validate checks the recipe against its caps, and returns the refusal as an *Error of the rule RuleRecipe, or nil.
func (r Recipe) Validate() error {
	if err := checkRecipe(&r); err != nil {
		return err
	}
	return nil
}

func checkRecipe(r *Recipe) *Error {
	for _, text := range [...]struct {
		what, value string
		limit       int
		// data is a text that is the evaluator's own language, which the host never reads: it keeps its line breaks and
		// is held to length and UTF-8 only.
		data bool
	}{
		{"the id of the recipe", r.ID, MaxNameBytes, false},
		{"the evaluator of the recipe", r.Evaluator, MaxIDBytes, false},
		{"the expression of the recipe", r.Expression, MaxRecipeExpressionBytes, true},
	} {
		if text.value == "" {
			return refuseFrame(RuleRecipe, text.what+" is empty")
		}
		check := refuseProviderText
		if text.data {
			check = refuseText
		}
		if err := check(RuleRecipe, "", text.what, text.value, text.limit); err != nil {
			return err
		}
	}
	if r.Unit != "" && !unit.Valid(r.Unit) {
		return refuseFrame(RuleRecipe, "the unit of the recipe is not in the registry of units")
	}
	if len(r.Params) > MaxRecipeParams {
		return refuseFrame(RuleRecipe, "the recipe has more params than the cap allows")
	}
	for i := range r.Params {
		name := r.Params[i].Name
		if name == "" {
			return refuseFrame(RuleRecipe, "the name of a param of the recipe is empty")
		}
		if err := refuseProviderText(RuleRecipe, "", "the name of a param", name, MaxNameBytes); err != nil {
			return err
		}
		if err := refuseText(RuleRecipe, "", "the value of a param", r.Params[i].Value, MaxLabelValueBytes); err != nil {
			return err
		}
		for j := range i {
			if r.Params[j].Name == name {
				return refuseFrame(RuleRecipe, "the name of a param of the recipe is repeated")
			}
		}
	}
	return nil
}

// Descriptor says what a provider can answer for one signal: its id, what its answers hold, the subjects it applies to
// and how often it may be read.
type Descriptor struct {
	// ID is the id of the signal, which is the name of the value field of the frames that answer for it. It is one or
	// more words that dots separate, each of a lowercase letter and then lowercase letters, digits and underscores, such
	// as cpu, cpu.usage and pod.memory_working_set, and at most MaxNameBytes. Ids are stable once released. For a logs
	// or an events signal, which has no value field, it only names the signal.
	ID string
	// Kind says what the signal's answers hold, and which reads it takes:
	//
	//   - KindSeries: a range read is answered by series frames, and a current read by a numeric frame. It is the kind of
	//     a metric that has a history.
	//   - KindNumeric: a current read, by a numeric frame, and nothing else: a value that the source holds as of now.
	//   - KindLogs and KindEvents: a read of rows, by a logs frame or an events frame.
	//
	// FrameKind says it for a read.
	Kind Kind
	// Unit is the unit of the signal's value, for a series or a numeric signal, and empty for a logs or an events one.
	Unit unit.ID
	// Display is the name that a person reads for the signal. It is at most MaxDisplayBytes.
	Display string
	// Applies says which subjects the signal applies to.
	Applies Applies
	// Source is where the data of the signal comes from, as the frames that answer for it say. For a descriptor with a
	// Recipe it says whose definition it is instead: the frames of an evaluated recipe say the source of the
	// evaluator. Two descriptors of one catalog may share an id when their sources differ, so a recipe and a native
	// signal of one id need two sources (two ProviderIDs, say), or the catalog is refused.
	Source Source
	// MinInterval is the quickest that the host may read the signal again, which a poller keeps to however often it was
	// asked to read. It has the name and the rule of the MinInterval of an action. It is zero or at most MaxInterval.
	MinInterval time.Duration
	// RangeReuse is the provider's promise that every ok range answer for the signal is a series of points that are
	// each a pure evaluation on the grid From+n*Step: a point's value and presence do not depend on From, To, or on
	// what else was asked. It lets the host answer a range from the spans that it already holds and ask only for the
	// holes. Only a series signal has it.
	RangeReuse bool
	// RangeToCurrent is the provider's promise that the latest point of a range answer is the current value, so that the
	// host may answer a current read from a range that it holds. Only a series signal has it.
	RangeToCurrent bool
	// Stream is the provider's statement that it serves the signal live, through Streamer.Open. False says how the host
	// gets the signal without it: a series or a numeric signal is polled by the host, with the reads that its kind
	// takes, and a logs or an events signal is read by rows only. It is the one fact that a kind does not say: the
	// shapes current, range and tail follow from Kind (FrameKind), and live follows from this. Validate refuses nothing
	// new for it, and a provider that serves no Streamer has it false for every signal.
	Stream bool
	// Recipe is not nil for the recipe of an owner, which another plugin evaluates. The host never reads it. A new
	// publisher gives it the descriptor's id and unit, and only a series or a numeric signal has one (RecipeUsable).
	Recipe *Recipe
	// RecipeDropped is true in the catalog that a client returns for a descriptor whose recipe it took away, because no
	// other plugin may evaluate it (RecipeUsable). Such a descriptor is the definition of another plugin's metric and
	// not a signal that its own plugin answers, which its missing Recipe would otherwise say. It is not on the wire.
	RecipeDropped bool
	// Dimensions are the label keys of the sources of a logs signal that a view may group and filter by, in order: at
	// most MaxFacets, none repeated. Only a logs signal has them.
	Dimensions []Dimension
	// Options are what a view of a logs signal may offer, at most one of each kind. Only a logs signal has them.
	Options []LogOption
}

// Dimension names a label key that a view may group and filter by.
type Dimension struct {
	// Key is a key of the labels of a log source: not empty and at most MaxSourceLabelKeyBytes.
	Key string
	// Label is what a view shows, at most MaxDisplayBytes.
	Label string
}

// LogOptionKind is a kind of option that a view of logs may offer.
type LogOptionKind string

const (
	// LogOptionSince offers the lines since a time.
	LogOptionSince LogOptionKind = "since"
	// LogOptionPrevious offers the previous instance of each source.
	LogOptionPrevious LogOptionKind = "previous"
	// LogOptionTail offers the last lines.
	LogOptionTail LogOptionKind = "tail"
)

// LogOptionKinds returns the kinds in code order.
func LogOptionKinds() []LogOptionKind {
	return []LogOptionKind{LogOptionSince, LogOptionPrevious, LogOptionTail}
}

// Code returns the wire code of k, and 0 when k is not a kind.
func (k LogOptionKind) Code() int { return codeOf(k, LogOptionKinds()) }

// LogOptionKindFromCode returns the kind with the wire code, and the empty text for a code that no kind has.
func LogOptionKindFromCode(code int) LogOptionKind { return wordOf(code, LogOptionKinds()) }

// LogOption is one option that a view of logs may offer.
type LogOption struct {
	Kind LogOptionKind
	// Label is what a view shows for the option, at most MaxDisplayBytes.
	Label string
}

// Evaluator says that a provider evaluates the recipes of other plugins: the name that a recipe asks for it by, and the
// source that the frames of what it evaluates say. A host offers it the recipes of that name, and names its datasource
// in the queries that carry them.
//
// Such a query comes on a connection of the evaluator's own plugin. Its subjects are reached through that connection
// and keep the PluginID of the owner; the owner's connection is not said. The answer is in the unit of each recipe
// (Recipe.Unit). There is no MinInterval of an evaluator: a datasource that is limited in rate answers the limit as
// the status of what it could not read.
type Evaluator struct {
	// Name is what Recipe.Evaluator names, such as "promql". It is not empty and at most MaxIDBytes.
	Name string
	// Source is the source of its frames, and names at least its plugin. Its DatasourceUID is the Datasource.ID that
	// the host made for the settings of the datasource (not an id that the datasource's own server has), is empty for
	// an evaluator that has no datasource, and is at most MaxDatasourceIDBytes. No two evaluators of a catalog have one
	// name and one DatasourceUID, which is all that a query says of an evaluator.
	Source Source
	// RangeReuse and RangeToCurrent are the promises of Descriptor, for every series that the evaluator answers. A host
	// reuses a range of an evaluated recipe only when the owner's descriptor promises it too.
	RangeReuse     bool
	RangeToCurrent bool
}

// FrameKind returns the kind of frame that answers a read of the shape that window names for the signal, and false when
// the signal takes no read of that shape: the answer is a status of unsupported and not a call to the provider. A
// window that names no read, or more than one, is taken by no signal.
func (d Descriptor) FrameKind(window ReadWindow) (Kind, bool) {
	switch {
	case window.Current != nil && window.Range == nil && window.Rows == nil:
		return KindNumeric, d.Kind == KindSeries || d.Kind == KindNumeric
	case window.Range != nil && window.Current == nil && window.Rows == nil:
		return KindSeries, d.Kind == KindSeries
	case window.Rows != nil && window.Current == nil && window.Range == nil:
		return d.Kind, d.Kind == KindLogs || d.Kind == KindEvents
	default:
		return "", false
	}
}

// Size returns the bytes of the texts of the descriptor.
func (d Descriptor) Size() int {
	s := &d.Source
	size := len(d.ID) + len(d.Unit) + len(d.Display) + len(s.PluginID) + len(s.ConnectionID) + len(s.ProviderID) +
		len(s.DatasourceUID) + len(s.DatasourceKind)
	for i := range d.Applies.Targets {
		size += len(d.Applies.Targets[i].Provider) + len(d.Applies.Targets[i].Type)
	}
	if d.Recipe != nil {
		size += d.Recipe.Size()
	}
	for i := range d.Dimensions {
		size += len(d.Dimensions[i].Key) + len(d.Dimensions[i].Label)
	}
	for i := range d.Options {
		size += len(d.Options[i].Label)
	}
	return size
}

// Validate checks the descriptor against its caps, and returns the refusal as an *Error, or nil. The rules are the ones
// of the frame's field of a value, RuleFieldName for the id, which is also the rule of an id that breaks the grammar
// of ids, RuleKind, RuleUnit, RuleDisplay and RuleSource, and the rules RuleApplies, RuleDuration and RuleRecipe. A
// promise of reuse on a signal that is not a series is RuleKind.
func (d Descriptor) Validate() error {
	if err := checkDescriptor(&d); err != nil {
		return err
	}
	return nil
}

func checkDescriptor(d *Descriptor) *Error {
	if err := checkSignalID(d.ID); err != nil {
		return err
	}
	if err := checkDescriptorKind(d); err != nil {
		return err
	}
	if err := refuseProviderText(
		RuleDisplay, "", "the display name of the signal", d.Display, MaxDisplayBytes,
	); err != nil {
		return err
	}
	if err := checkSourceTexts(&d.Source); err != nil {
		return err
	}
	if err := checkApplies(&d.Applies); err != nil {
		return err
	}
	if d.MinInterval < 0 || d.MinInterval > MaxInterval {
		return refuseFrame(RuleDuration, "the minimum interval is negative or above its cap")
	}
	if err := checkLogControls(d); err != nil {
		return err
	}
	if d.Recipe != nil {
		return checkRecipe(d.Recipe)
	}
	return nil
}

// checkLogControls checks what a view of a logs signal may group, filter and offer.
func checkLogControls(d *Descriptor) *Error {
	if d.Kind != KindLogs && (len(d.Dimensions) > 0 || len(d.Options) > 0) {
		return refuseFrame(RuleKind, "a signal that is not logs has dimensions or options")
	}
	if err := checkDimensions(d.Dimensions); err != nil {
		return err
	}
	// A kind is not repeated, so there are at most as many options as there are kinds.
	seen := 0
	for _, option := range d.Options {
		code := option.Kind.Code()
		if code == 0 || seen&(1<<code) != 0 {
			return refuseFrame(RuleKind, "an option is of no kind, or of the kind of another")
		}
		seen |= 1 << code
		if err := refuseProviderText(RuleDisplay, "", "the label of an option", option.Label, MaxDisplayBytes); err != nil {
			return err
		}
	}
	return nil
}

func checkDimensions(dimensions []Dimension) *Error {
	if len(dimensions) > MaxFacets {
		return refuseFrame(RuleLabels, "the signal has more dimensions than the cap allows")
	}
	for i, d := range dimensions {
		if d.Key == "" {
			return refuseFrame(RuleLabels, "the key of a dimension is empty")
		}
		if err := refuseProviderText(RuleLabels, "", "the key of a dimension", d.Key, MaxSourceLabelKeyBytes); err != nil {
			return err
		}
		if refusedLabelKey(d.Key) {
			return refuseFrame(RuleLabels, "the key of a dimension is one that is refused")
		}
		if err := refuseProviderText(RuleDisplay, "", "the label of a dimension", d.Label, MaxDisplayBytes); err != nil {
			return err
		}
		if slices.ContainsFunc(dimensions[:i], func(o Dimension) bool { return o.Key == d.Key }) {
			return refuseFrame(RuleLabels, "a dimension is repeated")
		}
	}
	return nil
}

// checkSignalID checks the id of a signal where it is declared (a descriptor) and where it is asked for (a query and
// the opening of a session). An id is one or more words that a dot separates, each of a lowercase letter and then
// lowercase letters, digits and underscores, in at most MaxNameBytes, as cpu, cpu.usage and pod.memory_working_set are.
// Ids are stable once released and skills cite them, so they are plain and have no case. A frame's field name has its
// own rules (a value field is named by the id of its signal, and the rules of the field name are those of any field),
// so this is not checked on a frame. The check reads the bytes once and allocates nothing.
func checkSignalID(id string) *Error {
	if id == "" {
		return refuseFrame(RuleFieldName, "the id of a signal is empty")
	}
	if len(id) > MaxNameBytes {
		return refuseFrame(RuleFieldName, "the id of a signal is longer than its cap")
	}
	if !validSignalID(id) {
		return refuseFrame(RuleFieldName, "the id of a signal is not words of lowercase letters, digits and "+
			"underscores that begin with a letter and are separated by dots")
	}
	return nil
}

// validSignalID reports whether id is words of [a-z][a-z0-9_]* separated by single dots. Any other byte, a byte that
// is not UTF-8 included, is not in the grammar.
func validSignalID(id string) bool {
	wordStart := true
	for i := range len(id) {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z':
			wordStart = false
		case (c >= '0' && c <= '9') || c == '_':
			if wordStart {
				return false
			}
		case c == '.':
			if wordStart {
				return false
			}
			wordStart = true
		default:
			return false
		}
	}
	return !wordStart
}

func checkDescriptorKind(d *Descriptor) *Error {
	if d.Kind.Code() == 0 {
		return refuseFrame(RuleKind, "the kind of the signal is not a kind of frame")
	}
	metric := d.Kind == KindSeries || d.Kind == KindNumeric
	if metric && !unit.Valid(d.Unit) {
		return refuseFrame(RuleUnit, "the unit of the signal is not in the registry of units")
	}
	if !metric && d.Unit != "" {
		return refuseFrame(RuleUnit, "a signal of logs or of events has a unit")
	}
	if (d.RangeReuse || d.RangeToCurrent) && d.Kind != KindSeries {
		return refuseFrame(RuleKind, "a signal that is not a series promises the reuse of a range")
	}
	return nil
}

func checkApplies(a *Applies) *Error {
	if !a.Connection && len(a.Targets) == 0 {
		return refuseFrame(RuleApplies, "the descriptor applies to nothing")
	}
	if len(a.Targets) > MaxTargets {
		return refuseFrame(RuleApplies, "the descriptor has more targets than the cap allows")
	}
	for i := range a.Targets {
		if err := checkTarget(a.Targets[i]); err != nil {
			return err
		}
		for j := range i {
			if a.Targets[j] == a.Targets[i] {
				return refuseFrame(RuleApplies, "a target of the descriptor is repeated")
			}
		}
	}
	return nil
}

// checkTarget checks a provider and a type that is exact, a prefix and "/*", or "*".
func checkTarget(t Target) *Error {
	if t.Provider == "" || t.Type == "" {
		return refuseFrame(RuleApplies, "a target has no provider or no type")
	}
	for _, text := range [...]string{t.Provider, t.Type} {
		if err := refuseProviderText(RuleApplies, "", "a text of a target", text, MaxNameBytes); err != nil {
			return err
		}
	}
	if strings.Contains(t.Provider, "*") {
		return refuseFrame(RuleApplies, "the provider of a target has a wildcard")
	}
	prefix, wildcard := strings.CutSuffix(t.Type, "*")
	exact := !wildcard
	everything := wildcard && prefix == ""
	prefixed := wildcard && len(prefix) > 1 && strings.HasSuffix(prefix, "/")
	valid := exact || everything || prefixed
	if strings.Contains(prefix, "*") || !valid {
		return refuseFrame(RuleApplies, "the type of a target is not an exact type, a prefix and /*, or *")
	}
	return nil
}

// DescribeRequest asks a provider for the signals that it serves for one connection.
type DescribeRequest struct {
	// Connection is the id of the connection. It is not empty and at most MaxIDBytes.
	Connection string
}

// Validate checks the request, and returns the refusal as an *Error of the rule RuleRequest, or nil.
func (r DescribeRequest) Validate() error {
	if err := checkConnection(r.Connection); err != nil {
		return err
	}
	return nil
}

func checkConnection(connection string) *Error {
	if connection == "" {
		return refuseFrame(RuleRequest, "the connection is empty")
	}
	return refuseText(RuleRequest, "", "the connection", connection, MaxIDBytes)
}

// Catalog is the signals that a provider serves for one connection.
type Catalog struct {
	// Descriptors are the signals: at most MaxDescriptors, and no two share an id and a source.
	Descriptors []Descriptor
	// Epoch changes when the provider's catalog changes, and a host that holds a catalog of another epoch drops it. It
	// is text of at most MaxNameBytes that has no meaning to the host beyond equal and not equal, and the empty text
	// is an epoch too.
	Epoch string
	// Evaluators are what evaluates the recipes of other plugins for this connection, at most MaxDatasources.
	Evaluators []Evaluator
	// Configure says that the plugin serves Configure for its connections. The plugin's server sets it from what the
	// provider is, whatever the provider puts here, and a client sends no Configure to a plugin that has not said it.
	Configure bool
}

// Size returns the bytes of the texts of the catalog, which is what a cache charges for it, and what the cap
// MaxCatalogBytes bounds. It adds up lengths and allocates nothing.
func (c Catalog) Size() int {
	size := len(c.Epoch)
	for i := range c.Descriptors {
		size += c.Descriptors[i].Size()
	}
	for i := range c.Evaluators {
		s := &c.Evaluators[i].Source
		size += len(c.Evaluators[i].Name) + len(s.PluginID) + len(s.ConnectionID) + len(s.ProviderID) + len(s.DatasourceUID) +
			len(s.DatasourceKind)
	}
	return size
}

// Validate checks the catalog and every descriptor in it, and returns the first refusal as an *Error, or nil. A catalog
// that has too many descriptors, too many bytes, an epoch that is too long or a descriptor that repeats the id and the
// source of another is RuleCatalog.
func (c Catalog) Validate() error {
	if err := checkCatalog(&c); err != nil {
		return err
	}
	return nil
}

func checkCatalog(c *Catalog) *Error {
	if len(c.Descriptors) > MaxDescriptors {
		return refuseFrame(RuleCatalog, "the catalog has more descriptors than the cap allows")
	}
	if c.Size() > MaxCatalogBytes {
		return refuseFrame(RuleCatalog, "the catalog holds more bytes than the cap allows")
	}
	if err := refuseProviderText(RuleCatalog, "", "the epoch of the catalog", c.Epoch, MaxNameBytes); err != nil {
		return err
	}
	type claim struct {
		id     string
		source Source
	}
	seen := make(map[claim]struct{}, len(c.Descriptors))
	for i := range c.Descriptors {
		if err := checkDescriptor(&c.Descriptors[i]); err != nil {
			return err
		}
		key := claim{c.Descriptors[i].ID, c.Descriptors[i].Source}
		if _, again := seen[key]; again {
			return refuseFrame(RuleCatalog, "two descriptors of the catalog have one id and one source")
		}
		seen[key] = struct{}{}
	}
	return checkEvaluators(c.Evaluators)
}

func checkEvaluators(evaluators []Evaluator) *Error {
	if len(evaluators) > MaxDatasources {
		return refuseFrame(RuleCatalog, "the catalog has more evaluators than the cap allows")
	}
	type named struct{ name, datasource string }
	seen := make(map[named]struct{}, len(evaluators))
	for i := range evaluators {
		e := &evaluators[i]
		if e.Name == "" {
			return refuseFrame(RuleCatalog, "the name of an evaluator is empty")
		}
		if err := refuseProviderText(RuleCatalog, "", "the name of an evaluator", e.Name, MaxIDBytes); err != nil {
			return err
		}
		if err := checkSourceTexts(&e.Source); err != nil {
			return err
		}
		if e.Source.PluginID == "" {
			return refuseFrame(RuleSource, "the source of an evaluator names no plugin")
		}
		if len(e.Source.DatasourceUID) > MaxDatasourceIDBytes {
			return refuseFrame(RuleSource, "the datasource of an evaluator is longer than a query can name")
		}
		// A query says no more of an evaluator than its name and its datasource.
		key := named{e.Name, e.Source.DatasourceUID}
		if _, again := seen[key]; again {
			return refuseFrame(RuleCatalog, "two evaluators of the catalog have one name and one datasource")
		}
		seen[key] = struct{}{}
	}
	return nil
}
