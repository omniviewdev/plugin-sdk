package signals

import (
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// SourceType is a product that a datasource can be of: what a person chooses before the fields of Form that are its
// own. Its texts are the plugin's words, shown as text and never as markup.
type SourceType struct {
	// ID names the type in its form, in the form of the name of a setting, such as grafana_cloud. It is the
	// Datasource.Type of a datasource of it.
	ID string
	// Name is what a person reads, at most MaxDisplayBytes, and Description says in one sentence what it is, at most
	// MaxSettingHelpBytes.
	Name, Description string
	// Icon is the name of a glyph or of a brand mark of the host, at most MaxIconBytes of letters, digits and
	// "-_.:", and empty when it names none. It is never a URL or a picture.
	Icon string
	// Kinds are what it gives.
	Kinds []Kind
	// Fields are the fields of the form that it has.
	Fields []SourceField
	// CredentialSlots are the credential slots of the form that it may use, and none means every one.
	CredentialSlots []string
	// SignInRequired says that a datasource of it that is saved names a credential slot.
	SignInRequired bool
	// TriesSignIn says that a test of values that are not saved may use a sign-in. The host then sends a new id that no
	// saved datasource has, the type and the credential slot with the values (Datasource.WithSignIn), and opens a lease
	// of that id and slot for the one test. No secret is in any message.
	//
	// Only a built-in of the host sets it, which has the host's port for the lease of one datasource. No SDK call gives
	// a plugin process such a lease: a plugin leaves it false, and a host ignores it from one. A type that sets it has
	// exactly one field of SettingURL, which is where the sign-in goes.
	TriesSignIn bool
}

// SourceField is a field of the form as one product has it.
type SourceField struct {
	// Name is the name of a field of the form.
	Name string
	// Required says that a datasource of the product has a value of it. The Required of the field of the form is for a
	// host that knows no types.
	Required bool
	// Help is what the product says of the field in place of its help, and empty to keep that. Example shows the form
	// of a value and is never filled in. Each is at most MaxSettingHelpBytes.
	Help, Example string
}

// CheckStep is a step of a test, in the order that they are taken.
type CheckStep string

const (
	// CheckAnswered is that the server answered.
	CheckAnswered CheckStep = "answered"
	// CheckSignedIn is that the server accepted the sign-in.
	CheckSignedIn CheckStep = "signedIn"
	// CheckHasData is that the source holds data that can be read.
	CheckHasData CheckStep = "hasData"
)

// CheckSteps returns every step, in the order of their wire codes.
func CheckSteps() []CheckStep { return []CheckStep{CheckAnswered, CheckSignedIn, CheckHasData} }

// Code returns the number of the step on the wire, and zero for a word that is no step.
func (s CheckStep) Code() int { return codeOf(s, CheckSteps()) }

// CheckStepFromCode returns the step with the wire code, and the empty text for a number that none has.
func CheckStepFromCode(code int) CheckStep { return wordOf(code, CheckSteps()) }

// CheckResult is what became of a step.
type CheckResult string

const (
	// CheckPassed is a step that passed.
	CheckPassed CheckResult = "passed"
	// CheckFailed is a step that failed. No later step passes.
	CheckFailed CheckResult = "failed"
	// CheckSkipped is a step that was not taken.
	CheckSkipped CheckResult = "skipped"
)

// CheckResults returns every result, in the order of their wire codes.
func CheckResults() []CheckResult { return []CheckResult{CheckPassed, CheckFailed, CheckSkipped} }

// Code returns the number of the result on the wire, and zero for a word that is no result.
func (r CheckResult) Code() int { return codeOf(r, CheckResults()) }

// CheckResultFromCode returns the result with the wire code, and the empty text for a number that none has.
func CheckResultFromCode(code int) CheckResult { return wordOf(code, CheckResults()) }

// CheckReason says why a step of a test came out as it did, where the step and its result do not. It is of any data
// source, and the words are the host's.
type CheckReason string

const (
	// ReasonCertificateUntrusted is a certificate that no authority the computer trusts signed, or that is refused for
	// another reason than the two that follow.
	ReasonCertificateUntrusted CheckReason = "certificateUntrusted"
	// ReasonCertificateWrongName is a certificate for another name than the address.
	ReasonCertificateWrongName CheckReason = "certificateWrongName"
	// ReasonCertificateExpired is a certificate that has expired or is not yet valid.
	ReasonCertificateExpired CheckReason = "certificateExpired"
	// ReasonTooSlow is a server that did not answer in time.
	ReasonTooSlow CheckReason = "tooSlow"
	// ReasonSignInWanted is a server that wants a sign-in, of a test that sent none. A plugin's server says it of the
	// sign-in step of such a test whose issues say that the source refused it.
	ReasonSignInWanted CheckReason = "signInWanted"
	// ReasonServerError is a server that answered with an error.
	ReasonServerError CheckReason = "serverError"
	// ReasonUnexpectedAnswer is an answer of something else than the source, such as a proxy or its sign-in page.
	ReasonUnexpectedAnswer CheckReason = "unexpectedAnswer"
	// ReasonNotOffered is a source that does not offer what is asked of it, as an older version of a server or one without
	// an extension does not.
	ReasonNotOffered CheckReason = "notOffered"
	// ReasonNoPermission is something that may not be read for lack of a permission.
	ReasonNoPermission CheckReason = "noPermission"
	// ReasonAddressNotFound is a name that cannot be resolved.
	ReasonAddressNotFound CheckReason = "addressNotFound"
	// ReasonConnectionRefused is a machine that is there and on which nothing listens.
	ReasonConnectionRefused CheckReason = "connectionRefused"
	// ReasonLimitReached is a quota or a limit of the rate of requests.
	ReasonLimitReached CheckReason = "limitReached"
)

// CheckReasons returns every reason, in the order of their wire codes.
func CheckReasons() []CheckReason {
	return []CheckReason{
		ReasonCertificateUntrusted, ReasonCertificateWrongName, ReasonCertificateExpired, ReasonTooSlow,
		ReasonSignInWanted, ReasonServerError, ReasonUnexpectedAnswer, ReasonNotOffered, ReasonNoPermission,
		ReasonAddressNotFound, ReasonConnectionRefused, ReasonLimitReached,
	}
}

// Code returns the number of the reason on the wire, and zero for a word that is no reason.
func (r CheckReason) Code() int { return codeOf(r, CheckReasons()) }

// CheckReasonFromCode returns the reason with the wire code, and the empty text for a number that none has, which is
// what a reason of a later version is read as.
func CheckReasonFromCode(code int) CheckReason { return wordOf(code, CheckReasons()) }

// TestCheck is one step of a test.
type TestCheck struct {
	Step   CheckStep
	Result CheckResult
	// Milliseconds is how long the step took, at most MaxDeadline.
	Milliseconds int64
	// Reason says why, and is empty where the step and the result say all, or where the reason is one that is not
	// known. No rule holds it to a step or a result, and a word that is none is sent as none.
	Reason CheckReason
}

// TestChoices are the values that a source offers for one field of a type, such as the data sources inside a Grafana.
// The field is one that Form.Offered takes. They are data of the source, which a host shows as text and never as
// markup, only after a test that a person confirmed, and never a message of an error.
type TestChoices struct {
	// Field is the name of the field.
	Field string
	// Choices are at most MaxTestChoices, with values that are not repeated. A plugin's server leaves out what is over
	// and what it cannot keep, and cleans the names.
	Choices []TestChoice
	// More says that there are more than are said.
	More bool
}

// TestChoice is one value of a field and what a person reads for it.
type TestChoice struct {
	// Value is what the field takes, at most MaxSettingChoiceBytes, and Name is at most MaxDisplayBytes.
	Value, Name string
}

// TestSample is one thing that a source says now, as proof that it can be read: a number with a name that the plugin
// gives it, and its recent history. It holds no text of the server.
type TestSample struct {
	// Name is what the number is, at most MaxDisplayBytes, and Unit is a unit of package unit.
	Name, Unit string
	// Value is the newest value, which is finite.
	Value float64
	// Points are the history, oldest first, at most MaxSamplePoints.
	Points []SamplePoint
}

// SamplePoint is a finite value at a time in microseconds since the Unix epoch.
type SamplePoint struct {
	Time  int64
	Value float64
}

// WithSignIn reports whether a test of values that are not saved is one with a sign-in: it holds an id, which the host
// makes anew and no saved datasource has, a type and a credential slot.
func (d Datasource) WithSignIn() bool {
	return !d.ByID() && d.ID != "" && d.Type != "" && d.CredentialSlot != ""
}

func (f *Form) sourceType(id string) *SourceType {
	for i := range f.Types {
		if f.Types[i].ID == id {
			return &f.Types[i]
		}
	}
	return nil
}

const fieldTypes = "types"

func checkSourceTypes(f *Form) *Error {
	if len(f.Types) > MaxSourceTypes {
		return refuseFrame(RuleSetting, "the form has more types than the cap allows")
	}
	for i := range f.Types {
		if err := checkSourceType(f, &f.Types[i]); err != nil {
			return refuse(RuleSetting, fieldTypes, i, err.Detail)
		}
		for j := range i {
			if f.Types[j].ID == f.Types[i].ID {
				return refuse(RuleSetting, fieldTypes, i, "the id of a type is repeated")
			}
		}
	}
	return nil
}

func checkSourceType(f *Form, t *SourceType) *Error {
	// An id that reads as a secret is refused in a datasource, so no datasource could be of such a type.
	if !validSettingName(t.ID) || carriesSecret(t.ID) {
		return refuseFrame(RuleSetting, "the id of a type is not a name")
	}
	if t.Name == "" {
		return refuseFrame(RuleSetting, "a type has no name")
	}
	if err := refuseProviderText(RuleSetting, "", "the name of a type", t.Name, MaxDisplayBytes); err != nil {
		return err
	}
	if err := refuseProviderText(
		RuleSetting, "", "the description of a type", t.Description, MaxSettingHelpBytes,
	); err != nil {
		return err
	}
	if carriesSecret(t.Name) || carriesSecret(t.Description) {
		return refuseFrame(RuleSetting, detailShapedHidden)
	}
	if len(t.Kinds) > MaxSourceTypeKinds {
		return refuseFrame(RuleSetting, "a type gives more kinds than the cap allows")
	}
	for i, kind := range t.Kinds {
		if kind.Code() == 0 || slices.Contains(t.Kinds[:i], kind) {
			return refuseFrame(RuleSetting, "a kind of a type is not a kind, or is repeated")
		}
	}
	if err := checkTypeFields(f, t); err != nil {
		return err
	}
	return checkTypeSignIn(f, t)
}

func checkTypeFields(f *Form, t *SourceType) *Error {
	if len(t.Fields) > MaxSettingFields {
		return refuseFrame(RuleSetting, "a type has more fields than the cap allows")
	}
	for i := range t.Fields {
		field := &t.Fields[i]
		if f.field(field.Name) == nil ||
			slices.ContainsFunc(t.Fields[:i], func(before SourceField) bool { return before.Name == field.Name }) {
			return refuseFrame(RuleSetting, "a field of a type is not a field of the form, or is repeated")
		}
		for _, text := range [...]struct{ what, value string }{
			{"the help of a field of a type", field.Help}, {"the example of a field of a type", field.Example},
		} {
			if err := refuseProviderText(RuleSetting, "", text.what, text.value, MaxSettingHelpBytes); err != nil {
				return err
			}
			if carriesSecret(text.value) {
				return refuseFrame(RuleSetting, detailShapedHidden)
			}
		}
	}
	return nil
}

func checkTypeSignIn(f *Form, t *SourceType) *Error {
	if len(t.CredentialSlots) > MaxCredentialSlots {
		return refuseFrame(RuleSetting, "a type has more credential slots than the cap allows")
	}
	for i, name := range t.CredentialSlots {
		if f.slot(name) < 0 || slices.Contains(t.CredentialSlots[:i], name) {
			return refuseFrame(RuleSetting, "a credential slot of a type is not a slot of the form, or is repeated")
		}
	}
	if (t.SignInRequired || t.TriesSignIn) && len(f.CredentialSlots) == 0 {
		return refuseFrame(RuleSetting, "a type has a sign-in and the form has no credential slot")
	}
	if !t.TriesSignIn {
		return nil
	}
	if f.urls(t) != 1 {
		return refuseFrame(RuleSetting, "a type that tries a sign-in does not have exactly one URL")
	}
	return nil
}

// slot returns the position of the credential slot of the name in the form, and -1 when it has none.
func (f *Form) slot(name string) int {
	return slices.IndexFunc(f.CredentialSlots, func(s CredentialSlot) bool { return s.Name == name })
}

func (t *SourceType) has(field string) bool {
	return slices.ContainsFunc(t.Fields, func(f SourceField) bool { return f.Name == field })
}

// Offered returns the values that a test offers as they are taken for a datasource of the type, and nil when the
// setting is offered none: one that is not a field of the form, that is a URL, which a source never chooses for a
// person, or that is not a field of the type, when one is named. Those that are returned are cleaned, and the field
// takes each. The values that it is given are not changed.
func (f Form) Offered(sourceType string, offered TestChoices) *TestChoices {
	field := f.field(offered.Field)
	if field == nil || field.Type == SettingURL {
		return nil
	}
	if sourceType != "" {
		if of := f.sourceType(sourceType); of == nil || !of.has(offered.Field) {
			return nil
		}
	}
	return offered.cleaned(field)
}

// urls returns how many fields of the type are URLs.
func (f *Form) urls(t *SourceType) int {
	n := 0
	for i := range t.Fields {
		if field := f.field(t.Fields[i].Name); field != nil && field.Type == SettingURL {
			n++
		}
	}
	return n
}

// iconName returns the icon, and the empty text for what is not the name of one, such as a URL: a type with such an
// icon is shown with none, and its form is not refused for it.
func iconName(icon string) string {
	if len(icon) > MaxIconBytes || strings.ContainsFunc(icon, notIconRune) {
		return ""
	}
	return icon
}

func notIconRune(r rune) bool {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		return false
	}
	return !strings.ContainsRune("-_.:", r)
}

// checkTestFindings holds the steps, the offered values and the sample of a test to their rules.
func checkTestFindings(r *TestResult) *Error {
	if err := checkTestSteps(r); err != nil {
		return err
	}
	if r.Choices != nil {
		if err := checkTestChoices(r); err != nil {
			return err
		}
	}
	if r.Sample == nil {
		return nil
	}
	if !r.OK {
		return refuseFrame(RuleSetting, "a test that did not pass has a sample")
	}
	return checkSample(r.Sample)
}

func checkTestSteps(r *TestResult) *Error {
	if len(r.Checks) > MaxTestChecks {
		return refuseFrame(RuleSetting, "the test has more steps than the cap allows")
	}
	failed := false
	for i, check := range r.Checks {
		if err := checkTestStep(r.Checks[:i], check); err != nil {
			return refuse(err.Rule, "checks", i, err.Detail)
		}
		if failed && check.Result == CheckPassed {
			return refuse(RuleSetting, "checks", i, "a step passed after one that failed")
		}
		if check.Result == CheckFailed {
			failed = true
			if r.OK && check.Step != CheckHasData {
				return refuse(RuleSetting, "checks", i, "a test that passed has a step that failed")
			}
		}
	}
	return nil
}

// checkTestStep holds one step to its own rules and to the order of those before it.
func checkTestStep(before []TestCheck, check TestCheck) *Error {
	switch {
	case check.Step.Code() == 0 || check.Result.Code() == 0:
		return refuseFrame(RuleEnum, "a step or its result is not one")
	case len(before) > 0 && check.Step.Code() <= before[len(before)-1].Step.Code():
		return refuseFrame(RuleSetting, "the steps of the test are repeated or out of order")
	case check.Milliseconds < 0 || check.Milliseconds > MaxDeadline.Milliseconds():
		return refuseFrame(RuleDuration, "the time of a step is below zero or above the longest deadline")
	}
	return nil
}

// checkTestChoices holds the values that a test offers to their rules: only a source that was reached and took the
// sign-in offers any.
func checkTestChoices(r *TestResult) *Error {
	if slices.ContainsFunc(r.Checks, func(c TestCheck) bool {
		return c.Result == CheckFailed && c.Step != CheckHasData
	}) {
		return refuseFrame(RuleSetting, "a source that did not answer or refused the sign-in offers values")
	}
	c := r.Choices
	if !validSettingName(c.Field) {
		return refuseFrame(RuleSetting, "the field of the offered values is not the name of a setting")
	}
	if len(c.Choices) > MaxTestChoices {
		return refuseFrame(RuleSetting, "the test offers more values than the cap allows")
	}
	seen := make(map[string]struct{}, len(c.Choices))
	for i, choice := range c.Choices {
		if !offerable(choice.Value) {
			return refuse(RuleSetting, "choices", i, "an offered value is empty, too long, not text or a secret")
		}
		if _, again := seen[choice.Value]; again {
			return refuse(RuleSetting, "choices", i, "an offered value is repeated")
		}
		seen[choice.Value] = struct{}{}
		if choice.Name == "" || carriesSecret(choice.Name) ||
			refuseProviderText(RuleSetting, "", "a name", choice.Name, MaxDisplayBytes) != nil {
			return refuse(RuleSetting, "choices", i, "the name of an offered value is empty, too long, not text or a secret")
		}
	}
	return nil
}

// offerable reports whether a value may be offered: it is one that can be saved, as it is.
func offerable(value string) bool {
	return value != "" && !carriesSecret(value) &&
		refuseProviderText(RuleSetting, "", "a value", value, MaxSettingChoiceBytes) == nil
}

// cleaned returns the offered values as they are sent and read: a repeated value is said once, a value that cannot be
// kept is left out, and the list is cut to its cap; the last two set More. A name is made text of the text rule and
// cut to its cap, and one that is blank or looks like a secret gives way to the value. A nil field refuses no value by
// itself.
func (c TestChoices) cleaned(field *SettingField) *TestChoices {
	out := &TestChoices{Field: c.Field, More: c.More}
	seen := make(map[string]struct{}, min(len(c.Choices), MaxTestChoices))
	for _, choice := range c.Choices {
		if _, again := seen[choice.Value]; again {
			continue
		}
		if !offerable(choice.Value) || field != nil && !field.accepts(choice.Value) {
			out.More = true
			continue
		}
		if len(out.Choices) == MaxTestChoices {
			out.More = true
			break
		}
		seen[choice.Value] = struct{}{}
		out.Choices = append(out.Choices, TestChoice{Value: choice.Value, Name: offeredName(choice)})
	}
	return out
}

// offeredName returns the name of an offered value as text of the text rule within its cap, and the value for one that
// is blank or looks like a secret.
func offeredName(choice TestChoice) string {
	name := choice.Name
	if hasUnsafeRune(name) || !utf8.ValidString(name) {
		name = repairText(name)
	}
	if len(name) > MaxDisplayBytes {
		cut := MaxDisplayBytes
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = name[:cut]
	}
	if strings.TrimSpace(name) == "" || carriesSecret(name) {
		return choice.Value
	}
	return name
}

func checkSample(s *TestSample) *Error {
	if s.Name == "" {
		return refuseFrame(RuleSetting, "the sample has no name")
	}
	if err := refuseProviderText(RuleSetting, "", "the name of the sample", s.Name, MaxDisplayBytes); err != nil {
		return err
	}
	if carriesSecret(s.Name) {
		return refuseFrame(RuleSetting, detailShapedHidden)
	}
	if !unit.Valid(unit.ID(s.Unit)) {
		return refuseFrame(RuleUnit, "the unit of the sample is not a unit")
	}
	if !finite(s.Value) {
		return refuseFrame(RuleNumber, "the value of the sample is not finite")
	}
	if len(s.Points) > MaxSamplePoints {
		return refuseFrame(RuleRows, "the sample has more points than the cap allows")
	}
	for i, point := range s.Points {
		if !safeInt(point.Time) || i > 0 && point.Time <= s.Points[i-1].Time {
			return refuse(RuleTimeOrder, "points", i, "the times of the sample are out of range or do not ascend")
		}
		if !finite(point.Value) {
			return refuse(RuleNumber, "points", i, "a point of the sample is not finite")
		}
	}
	return nil
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// known returns the answer without each optional part that breaks a rule that a later version may loosen, so that
// what a later plugin says never takes the whole answer with it: a type of a form or what is optional of one, the type
// of a datasource, and the steps, the sample and the offered values of a test, which it also cleans. What a count or a
// length of the wire refuses is refused before this (AdmitWire). The answer that it is given is not changed.
func (r ConfigureResponse) known() ConfigureResponse {
	switch {
	case r.Settings != nil && len(r.Settings.Types) > 0:
		form := *r.Settings
		form.Types = readTypes(r.Settings)
		r.Settings = &form
	case r.Saved != nil:
		saved := *r.Saved
		saved.Type = readTypeID(saved.Type)
		r.Saved = &saved
	case r.List != nil:
		list := slices.Clone(r.List.Datasources)
		for i := range list {
			list[i].Type = readTypeID(list[i].Type)
		}
		r.List = &DatasourceList{Datasources: list}
	case r.Test != nil:
		r.Test = readTest(*r.Test)
	}
	return r
}

// readTypeID returns the type of a datasource, and none for what is not the id of one.
func readTypeID(id string) string {
	if id != "" && (!validSettingName(id) || carriesSecret(id)) {
		return ""
	}
	return id
}

func readTest(test TestResult) *TestResult {
	test.Checks = slices.DeleteFunc(slices.Clone(test.Checks), func(c TestCheck) bool {
		return c.Step == "" || c.Result == ""
	})
	// The offered values are held to the steps as they were said, before steps that break a rule are left out.
	if test.Choices != nil {
		test.Choices = test.Choices.cleaned(nil)
		if checkTestChoices(&test) != nil {
			test.Choices = nil
		}
	}
	if checkTestSteps(&test) != nil {
		test.Checks = nil
	}
	if test.Sample != nil && (!test.OK || checkSample(test.Sample) != nil) {
		test.Sample = nil
	}
	return &test
}

// readTypes returns the types of the form that can be read, at most MaxSourceTypes and each id once.
func readTypes(f *Form) []SourceType {
	var out []SourceType
	for _, t := range f.Types {
		read, ok := readType(f, t)
		if ok && len(out) < MaxSourceTypes &&
			!slices.ContainsFunc(out, func(before SourceType) bool { return before.ID == read.ID }) {
			out = append(out, read)
		}
	}
	return out
}

// readType returns the type without what is optional of it and breaks a rule, and false for one that cannot be read.
// A type of which no credential slot is left is such a one, since with none it would say that it uses every slot, and
// so is one that needs a sign-in from a form with no slot, which would otherwise be read as needing none.
func readType(f *Form, t SourceType) (SourceType, bool) {
	if !readableHelp(t.Description) {
		t.Description = ""
	}
	var kinds []Kind
	for _, kind := range t.Kinds {
		if kind.Code() != 0 && !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	var slots []string
	for _, name := range t.CredentialSlots {
		if f.slot(name) >= 0 && !slices.Contains(slots, name) {
			slots = append(slots, name)
		}
	}
	if len(slots) == 0 && (len(t.CredentialSlots) > 0 || t.SignInRequired && len(f.CredentialSlots) == 0) {
		return t, false
	}
	t.Kinds, t.Fields, t.CredentialSlots = kinds, readFields(f, t.Fields), slots
	t.TriesSignIn = t.TriesSignIn && len(f.CredentialSlots) > 0 && f.urls(&t) == 1
	return t, checkSourceType(f, &t) == nil
}

// readFields returns the fields of a type that are fields of the form, each once, without a help or an example that
// breaks a rule.
func readFields(f *Form, fields []SourceField) []SourceField {
	var out []SourceField
	for _, field := range fields {
		if f.field(field.Name) == nil ||
			slices.ContainsFunc(out, func(before SourceField) bool { return before.Name == field.Name }) {
			continue
		}
		if !readableHelp(field.Help) {
			field.Help = ""
		}
		if !readableHelp(field.Example) {
			field.Example = ""
		}
		out = append(out, field)
	}
	return out
}

// readableHelp reports whether an optional text of a type, a description, a help or an example, may be read.
func readableHelp(text string) bool {
	return !carriesSecret(text) && refuseProviderText(RuleSetting, "", "a text", text, MaxSettingHelpBytes) == nil
}
