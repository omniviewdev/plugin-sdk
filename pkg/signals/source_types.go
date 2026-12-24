package signals

import (
	"math"
	"slices"
	"strings"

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
	// Fields are the names of the fields of the form that it has.
	Fields []string
	// TriesSignIn says that a test of values that are not saved may use a sign-in. The host then sends the id that it
	// made, the type and the credential slot with the values (Datasource.WithSignIn), and opens a lease of that id and
	// slot for the one test. No secret is in any message.
	TriesSignIn bool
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

// TestCheck is one step of a test.
type TestCheck struct {
	Step   CheckStep
	Result CheckResult
	// Milliseconds is how long the step took, at most MaxDeadline.
	Milliseconds int64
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

// WithSignIn reports whether a test of values that are not saved is one with a sign-in: it holds an id that the host
// made, a type and a credential slot.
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
	if !validSettingName(t.ID) {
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
	if len(t.Icon) > MaxIconBytes || strings.ContainsFunc(t.Icon, notIconRune) {
		return refuseFrame(RuleSetting, "the icon of a type is not the name of an icon")
	}
	if len(t.Kinds) > MaxSourceTypeKinds {
		return refuseFrame(RuleSetting, "a type gives more kinds than the cap allows")
	}
	for i, kind := range t.Kinds {
		if kind.Code() == 0 || slices.Contains(t.Kinds[:i], kind) {
			return refuseFrame(RuleSetting, "a kind of a type is not a kind, or is repeated")
		}
	}
	if len(t.Fields) > MaxSettingFields {
		return refuseFrame(RuleSetting, "a type has more fields than the cap allows")
	}
	for i, name := range t.Fields {
		if f.field(name) == nil || slices.Contains(t.Fields[:i], name) {
			return refuseFrame(RuleSetting, "a field of a type is not a field of the form, or is repeated")
		}
	}
	if t.TriesSignIn && len(f.CredentialSlots) == 0 {
		return refuseFrame(RuleSetting, "a type tries a sign-in and the form has no credential slot")
	}
	return nil
}

func notIconRune(r rune) bool {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		return false
	}
	return !strings.ContainsRune("-_.:", r)
}

// checkTestFindings holds the steps and the sample of a test to their rules.
func checkTestFindings(r *TestResult) *Error {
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
	if r.Sample == nil {
		return nil
	}
	if !r.OK {
		return refuseFrame(RuleSetting, "a test that did not pass has a sample")
	}
	return checkSample(r.Sample)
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

// known returns the answer without what a later version added to a closed list: a kind of a type, a step or a result
// of a test, and a sample of a unit. A reader leaves those out, so that one addition does not take the whole answer
// with it. The answer that it is given is not changed.
func (r ConfigureResponse) known() ConfigureResponse {
	switch {
	case r.Settings != nil && len(r.Settings.Types) > 0:
		form := *r.Settings
		form.Types = slices.Clone(form.Types)
		for i := range form.Types {
			t := &form.Types[i]
			if slices.Contains(t.Kinds, "") {
				t.Kinds = slices.DeleteFunc(slices.Clone(t.Kinds), func(k Kind) bool { return k == "" })
			}
		}
		r.Settings = &form
	case r.Test != nil:
		test := *r.Test
		test.Checks = slices.DeleteFunc(slices.Clone(test.Checks), func(c TestCheck) bool {
			return c.Step == "" || c.Result == ""
		})
		if test.Sample != nil && !unit.Valid(unit.ID(test.Sample.Unit)) {
			test.Sample = nil
		}
		r.Test = &test
	}
	return r
}
