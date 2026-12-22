package signals

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Configurer is the optional half of a Provider that has settings of its own: the datasources of a connection. A
// provider that does not implement it is never called for them, and the server answers Unimplemented for it.
//
// No type of it holds a secret. A datasource that needs a credential says the credential slot of the plugin that it
// needs (Form.CredentialSlots); the host binds a credential of its store to that slot of the connection, through the
// credential service, and the provider reads it with credential.SourceFor in the client that it makes for the
// connection. A setting holds what a person may read back: a URL with no user, no query and no fragment, a name, a
// number, a switch or one of a list.
//
// Configure does not end or change a live session: a session keeps the settings that it was opened with until it
// closes, and a query or a session that starts after a Save or a Delete has returned uses what is saved. A host that
// wants a change applied to a session closes it and opens it again. A session whose credential the host revokes ends
// as it does today.
type Configurer interface {
	// Configure does the one operation of the request, which is valid (ConfigureRequest.Validate), and answers it in
	// the member of the response that has its name. The values of a datasource that is saved or tested are the ones
	// that Form.Check accepts, when the call comes through pkg/signals/plugin.
	Configure(ctx context.Context, request ConfigureRequest) (ConfigureResponse, error)
}

// SettingType is what the value of a setting is. No type is a secret.
type SettingType string

const (
	// SettingText is one line of text.
	SettingText SettingType = "text"
	// SettingURL is an absolute http or https URL with no user, no query and no fragment, which could hold a secret.
	SettingURL SettingType = "url"
	// SettingInteger is a whole number in decimal within MaxSafeInt.
	SettingInteger SettingType = "integer"
	// SettingBoolean is the word true or false.
	SettingBoolean SettingType = "boolean"
	// SettingChoice is one of the Choices of its field.
	SettingChoice SettingType = "choice"
)

// SettingTypes returns every type, in the order of their wire codes.
func SettingTypes() []SettingType {
	return []SettingType{SettingText, SettingURL, SettingInteger, SettingBoolean, SettingChoice}
}

// Code returns the number of the type on the wire, and zero for a word that is no type.
func (t SettingType) Code() int { return codeOf(t, SettingTypes()) }

// SettingTypeFromCode returns the type with the wire code, and the empty text for a code that none has.
func SettingTypeFromCode(code int) SettingType { return wordOf(code, SettingTypes()) }

// SettingField is one setting that a datasource takes.
type SettingField struct {
	// Name is the name of the setting: a lowercase letter and then lowercase letters, digits and underscores, at most
	// MaxSettingNameBytes. A name whose last word says that its value is a secret (password, secret, token, key,
	// credential) is refused: a secret is a credential slot, and never a setting.
	Name string
	// Display is what a person reads, at most MaxDisplayBytes, and Help says more, at most MaxSettingHelpBytes.
	Display, Help string
	// Type is what the value is.
	Type SettingType
	// Required says that a datasource that is saved or tested holds a value of it.
	Required bool
	// Choices are the values of a field of SettingChoice, at most MaxSettingChoices, and only of it.
	Choices []string
}

// Form is the settings that a datasource of a connection takes.
type Form struct {
	// Fields are the settings, at most MaxSettingFields, with names that are not repeated.
	Fields []SettingField
	// CredentialSlots are the names of the credential slots of the plugin that a datasource needs bound, at most
	// MaxCredentialSlots.
	CredentialSlots []string
}

// SettingValue is the value of one setting. A value of the empty text is one that is not set.
type SettingValue struct {
	Name, Value string
}

// Datasource is a datasource of a connection and the values of its settings.
type Datasource struct {
	// ID names the datasource in its connection, at most MaxDatasourceIDBytes. It is the DatasourceUID of the source
	// of what is read from it. A datasource that is saved with no id is new, and the provider makes its id.
	ID string
	// Name is what a person reads, at most MaxDisplayBytes.
	Name string
	// Values are the values of the settings, at most MaxSettingFields, with names that are not repeated.
	Values []SettingValue
}

// ByID reports whether the datasource holds an id and nothing else, which in a test names the saved one.
func (d Datasource) ByID() bool { return d.ID != "" && d.Name == "" && len(d.Values) == 0 }

// ReadSettings asks for the Form of a connection.
type ReadSettings struct{}

// ListDatasources asks for the datasources of a connection.
type ListDatasources struct{}

// DeleteDatasource asks that a datasource of a connection be removed.
type DeleteDatasource struct {
	ID string
}

// DiscoverRequest asks for the values of one label of one metric of a source, with exact matches only.
type DiscoverRequest struct {
	// Datasource is the id of the datasource that is asked, and empty for the connection's own source.
	Datasource string
	// Metric is the name that the source has for the metric, at most MaxMetricNameBytes.
	Metric string
	// Label is the label whose values are asked, at most MaxLabelKeyBytes.
	Label string
	// Matchers are labels that a series has exactly, at most MaxDiscoveryMatchers, with keys that are not repeated.
	Matchers []Label
	// From and To are the span that is looked at, in microseconds since the Unix epoch.
	From, To int64
	// Limit is the most values of the answer, from one to MaxDiscoveryValues.
	Limit int
}

// PreviewRequest asks what a recipe reads for one subject and window.
type PreviewRequest struct {
	// Datasource is the id of the datasource that is asked, and empty for the connection's own source.
	Datasource string
	// Recipe is the recipe.
	Recipe Recipe
	// Subject is the subject, reached through the connection of the request.
	Subject QuerySubject
	// Window is what is read.
	Window ReadWindow
}

// ConfigureRequest is one operation on the settings of a connection: exactly one of its pointers is set.
type ConfigureRequest struct {
	// Connection is the connection whose settings are meant.
	Connection string
	// Deadline is how long the provider has, above zero and at most MaxDeadline.
	Deadline time.Duration

	// Settings asks for the form, and List for the datasources.
	Settings *ReadSettings
	List     *ListDatasources
	// Save makes a datasource, or replaces the one of its id. It has a name.
	Save *Datasource
	// Delete removes a datasource.
	Delete *DeleteDatasource
	// Test tries a datasource: the saved one of the id, when it holds an id and nothing else, and otherwise the values
	// that it holds.
	Test *Datasource
	// Discover reads label values, and Preview reads a recipe.
	Discover *DiscoverRequest
	Preview  *PreviewRequest
}

// DatasourceList is the datasources of a connection, at most MaxDatasources, with ids that are not repeated.
type DatasourceList struct {
	Datasources []Datasource
}

// Deleted says that a datasource is removed.
type Deleted struct{}

// SettingIssueCode is why a test of a datasource did not pass. The words are this package's, and a provider sends no
// text of its own.
type SettingIssueCode string

const (
	// IssueRequired is a setting that has no value.
	IssueRequired SettingIssueCode = "required"
	// IssueInvalid is a value that the source does not take.
	IssueInvalid SettingIssueCode = "invalid"
	// IssueUnreachable is a source that was not reached.
	IssueUnreachable SettingIssueCode = "unreachable"
	// IssueUnauthorized is a source that refused the credential, or wanted one.
	IssueUnauthorized SettingIssueCode = "unauthorized"
	// IssueFailed is every other failure of the test.
	IssueFailed SettingIssueCode = "failed"
)

// SettingIssueCodes returns every code, in the order of their wire codes.
func SettingIssueCodes() []SettingIssueCode {
	return []SettingIssueCode{IssueRequired, IssueInvalid, IssueUnreachable, IssueUnauthorized, IssueFailed}
}

// Code returns the number of the code on the wire, and zero for a word that is no code.
func (c SettingIssueCode) Code() int { return codeOf(c, SettingIssueCodes()) }

// SettingIssueCodeFromCode returns the code with the wire code, and the empty text for a number that none has.
func SettingIssueCodeFromCode(code int) SettingIssueCode { return wordOf(code, SettingIssueCodes()) }

// SettingIssue is one thing that a test found wrong.
type SettingIssue struct {
	// Field is the name of the setting that is wrong, and empty when it is not one setting.
	Field string
	Code  SettingIssueCode
}

// TestResult is what a test of a datasource found. A test that passed has no issue.
type TestResult struct {
	OK     bool
	Issues []SettingIssue
}

// DiscoverResult is the label values that a discovery read: at most the limit of its request.
type DiscoverResult struct {
	Values []string
	// Truncated says that there are more.
	Truncated bool
}

// ConfigureResponse is the answer of a ConfigureRequest: exactly one of its pointers is set, the one of the operation.
type ConfigureResponse struct {
	Settings *Form
	List     *DatasourceList
	Saved    *Datasource
	Deleted  *Deleted
	Test     *TestResult
	Discover *DiscoverResult
	// Preview is frames under the caps of a query, at most MaxPreviewFrames of them and with no next cursor.
	Preview *QueryResponse
}

// Validate checks the request against its caps, and returns the first refusal as an *Error, or nil. The rule is
// RuleRequest for the connection, the operation and a discovery, RuleDuration for the deadline, RuleSetting for a
// datasource, and those of a query for a preview. It never holds a text of the request.
func (r ConfigureRequest) Validate() error {
	if err := checkConfigureRequest(&r); err != nil {
		return err
	}
	return nil
}

// The operations of Configure, by which a response is matched to its request.
type configureOp int

const (
	opNone configureOp = iota
	opSettings
	opList
	opSave
	opDelete
	opTest
	opDiscover
	opPreview
)

// onlyOp returns the operation of the one pointer that is set, and opNone when none is, or more than one.
func onlyOp(set [opPreview]bool) configureOp {
	found := opNone
	for i, present := range set {
		if !present {
			continue
		}
		if found != opNone {
			return opNone
		}
		found = configureOp(i + 1)
	}
	return found
}

func (r *ConfigureRequest) op() configureOp {
	return onlyOp([opPreview]bool{
		r.Settings != nil, r.List != nil, r.Save != nil, r.Delete != nil, r.Test != nil, r.Discover != nil, r.Preview != nil,
	})
}

func (r *ConfigureResponse) op() configureOp {
	return onlyOp([opPreview]bool{
		r.Settings != nil, r.List != nil, r.Saved != nil, r.Deleted != nil, r.Test != nil, r.Discover != nil,
		r.Preview != nil,
	})
}

func checkConfigureRequest(r *ConfigureRequest) *Error {
	if err := checkConnection(r.Connection); err != nil {
		return err
	}
	if r.Deadline <= 0 || r.Deadline > MaxDeadline {
		return refuseFrame(RuleDuration, "the deadline is not above zero or is above its cap")
	}
	switch r.op() {
	case opSettings, opList:
		return nil
	case opSave:
		if r.Save.Name == "" {
			return refuseFrame(RuleSetting, "the datasource that is saved has no name")
		}
		return checkDatasource(r.Save)
	case opDelete:
		if r.Delete.ID == "" {
			return refuseFrame(RuleRequest, "the request removes a datasource with no id")
		}
		return refuseProviderText(RuleRequest, "", "the id of the datasource", r.Delete.ID, MaxDatasourceIDBytes)
	case opTest:
		return checkDatasource(r.Test)
	case opDiscover:
		return checkDiscover(r.Discover)
	case opPreview:
		return checkPreview(r.Connection, r.Preview)
	case opNone:
	}
	return refuseFrame(RuleRequest, "the request does not hold exactly one operation")
}

// checkDatasource holds a datasource to its caps, which a form has nothing to say about.
func checkDatasource(d *Datasource) *Error {
	if err := refuseProviderText(RuleSetting, "", "the id of a datasource", d.ID, MaxDatasourceIDBytes); err != nil {
		return err
	}
	if err := refuseProviderText(RuleSetting, "", "the name of a datasource", d.Name, MaxDisplayBytes); err != nil {
		return err
	}
	if len(d.Values) > MaxSettingFields {
		return refuseFrame(RuleSetting, "the datasource has more values than the cap allows")
	}
	for i := range d.Values {
		v := &d.Values[i]
		if !validSettingName(v.Name) {
			return refuse(RuleSetting, fieldValues, i, "the name of a value is not the name of a setting")
		}
		for j := range i {
			if d.Values[j].Name == v.Name {
				return refuse(RuleSetting, fieldValues, i, "a setting has two values")
			}
		}
		if err := refuseProviderText(RuleSetting, fieldValues, "a value", v.Value, MaxSettingValueBytes); err != nil {
			err.Row = i
			return err
		}
	}
	if datasourceBytes(d) > MaxDatasourceBytes {
		return refuseFrame(RuleSetting, "the texts of the datasource hold more bytes than the cap allows")
	}
	return nil
}

// datasourceBytes is what the texts of a datasource come to, as admission adds them up.
func datasourceBytes(d *Datasource) int {
	size := len(d.ID) + len(d.Name)
	for i := range d.Values {
		size += len(d.Values[i].Name) + len(d.Values[i].Value)
	}
	return size
}

const (
	fieldValues = "values"
	fieldFields = "fields"
)

func validSettingName(name string) bool {
	return len(name) <= MaxSettingNameBytes && !strings.Contains(name, ".") && validSignalID(name)
}

// secretName reports whether the last word of the name of a setting says that its value is a secret.
func secretName(name string) bool {
	switch name[strings.LastIndexByte(name, '_')+1:] {
	case "password", "passwd", "passphrase", "secret", "token", "key", "apikey", "credential", "credentials":
		return true
	}
	return false
}

func checkDiscover(d *DiscoverRequest) *Error {
	for _, text := range [...]struct {
		what, value string
		limit       int
		required    bool
	}{
		{"the id of the datasource", d.Datasource, MaxDatasourceIDBytes, false},
		{"the name of the metric", d.Metric, MaxMetricNameBytes, true},
		{"the name of the label", d.Label, MaxLabelKeyBytes, true},
	} {
		if text.required && text.value == "" {
			return refuseFrame(RuleRequest, text.what+" is empty")
		}
		if err := refuseProviderText(RuleRequest, "", text.what, text.value, text.limit); err != nil {
			return err
		}
	}
	if err := checkMatchers(d.Matchers); err != nil {
		return err
	}
	if !safeInt(d.From) || !safeInt(d.To) || d.From > d.To {
		return refuseFrame(RuleRequest, "the span of the discovery is beyond the range that a window holds or ends first")
	}
	if d.Limit < 1 || d.Limit > MaxDiscoveryValues {
		return refuseFrame(RuleRequest, "the limit of the discovery is below one or above its cap")
	}
	return nil
}

func checkMatchers(matchers []Label) *Error {
	if len(matchers) > MaxDiscoveryMatchers {
		return refuseFrame(RuleRequest, "the discovery has more matchers than the cap allows")
	}
	for i := range matchers {
		m := &matchers[i]
		if m.Key == "" {
			return refuseFrame(RuleRequest, "a matcher has no key")
		}
		if err := refuseProviderText(RuleRequest, "", "the key of a matcher", m.Key, MaxLabelKeyBytes); err != nil {
			return err
		}
		if err := refuseProviderText(RuleRequest, "", "the value of a matcher", m.Value, MaxLabelValueBytes); err != nil {
			return err
		}
		for j := range i {
			if matchers[j].Key == m.Key {
				return refuseFrame(RuleRequest, "a label has two matchers")
			}
		}
	}
	return nil
}

func checkPreview(connection string, p *PreviewRequest) *Error {
	if err := refuseProviderText(
		RuleRequest, "", "the id of the datasource", p.Datasource, MaxDatasourceIDBytes,
	); err != nil {
		return err
	}
	if err := checkRecipe(&p.Recipe); err != nil {
		return err
	}
	if _, err := checkQuerySubject(connection, &p.Subject); err != nil {
		return err
	}
	return checkReadWindow(&p.Window)
}

// Validate checks the form, and returns the first refusal as an *Error of the rule RuleSetting, or nil.
func (f Form) Validate() error {
	if err := checkForm(&f); err != nil {
		return err
	}
	return nil
}

func checkForm(f *Form) *Error {
	if len(f.Fields) > MaxSettingFields {
		return refuseFrame(RuleSetting, "the form has more fields than the cap allows")
	}
	for i := range f.Fields {
		if err := checkSettingField(&f.Fields[i]); err != nil {
			return refuse(RuleSetting, fieldFields, i, err.Detail)
		}
		for j := range i {
			if f.Fields[j].Name == f.Fields[i].Name {
				return refuse(RuleSetting, fieldFields, i, "the name of a setting is repeated")
			}
		}
	}
	return checkChoiceList(f.CredentialSlots, "credential slot", MaxCredentialSlots, MaxNameBytes)
}

func checkSettingField(f *SettingField) *Error {
	if !validSettingName(f.Name) {
		return refuseFrame(RuleSetting, "the name of a setting is not a name")
	}
	if secretName(f.Name) {
		return refuseFrame(RuleSetting, "a setting is named as a secret, which is a credential slot and not a setting")
	}
	if err := refuseProviderText(RuleSetting, "", "the display name", f.Display, MaxDisplayBytes); err != nil {
		return err
	}
	if err := refuseProviderText(RuleSetting, "", "the help", f.Help, MaxSettingHelpBytes); err != nil {
		return err
	}
	switch {
	case f.Type.Code() == 0:
		return refuseFrame(RuleSetting, "the type of a setting is not a type")
	case f.Type != SettingChoice && len(f.Choices) > 0:
		return refuseFrame(RuleSetting, "a setting that is no choice offers choices")
	case f.Type == SettingChoice && len(f.Choices) == 0:
		return refuseFrame(RuleSetting, "a setting that is a choice offers none")
	}
	return checkChoiceList(f.Choices, "choice", MaxSettingChoices, MaxSettingChoiceBytes)
}

// checkChoiceList holds a list of names, the choices of a setting or the slots of a form, to its caps: none is empty
// and none is repeated.
func checkChoiceList(list []string, what string, most, limit int) *Error {
	if len(list) > most {
		return refuseFrame(RuleSetting, "there are more of the "+what+"s than the cap allows")
	}
	for i, text := range list {
		if text == "" {
			return refuseFrame(RuleSetting, "a "+what+" is empty")
		}
		if err := refuseProviderText(RuleSetting, "", "a "+what, text, limit); err != nil {
			return err
		}
		if slices.Contains(list[:i], text) {
			return refuseFrame(RuleSetting, "a "+what+" is repeated")
		}
	}
	return nil
}

func (f *Form) field(name string) *SettingField {
	for i := range f.Fields {
		if f.Fields[i].Name == name {
			return &f.Fields[i]
		}
	}
	return nil
}

// Check holds the values of a datasource that is saved or tested to the form, which is valid: a value names a field of
// the form and is of its type, and every required field has one. The refusal is an *Error of the rule RuleSetting that
// holds the position of the value or of the field and never a text of either.
func (f Form) Check(d Datasource) error {
	if err := f.check(&d); err != nil {
		return err
	}
	return nil
}

func (f *Form) check(d *Datasource) *Error {
	if err := checkDatasource(d); err != nil {
		return err
	}
	for i := range d.Values {
		field := f.field(d.Values[i].Name)
		if field == nil {
			return refuse(RuleSetting, fieldValues, i, "a value is of a setting that the form does not have")
		}
		if d.Values[i].Value != "" && !field.accepts(d.Values[i].Value) {
			return refuse(RuleSetting, fieldValues, i, "a value is not of the type of its setting")
		}
	}
	for i := range f.Fields {
		if !f.Fields[i].Required {
			continue
		}
		name := f.Fields[i].Name
		if !slices.ContainsFunc(d.Values, func(v SettingValue) bool { return v.Name == name && v.Value != "" }) {
			return refuse(RuleSetting, fieldFields, i, "a required setting has no value")
		}
	}
	return nil
}

// accepts reports whether a value is of the type of the field.
func (f *SettingField) accepts(value string) bool {
	switch f.Type {
	case SettingText:
		return true
	case SettingURL:
		return validSettingURL(value)
	case SettingInteger:
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && safeInt(n)
	case SettingBoolean:
		return value == strconv.FormatBool(true) || value == strconv.FormatBool(false)
	case SettingChoice:
		return slices.Contains(f.Choices, value)
	}
	return false
}

// validSettingURL reports whether s is an absolute http or https URL that has no place where a secret is put: no user,
// no query and no fragment.
func validSettingURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && !strings.Contains(s, "#")
}

// CheckResponse holds what a provider answered to its form: a datasource of a reply holds values of fields of the form
// only, and an issue of a test names a field of the form. It does not hold a saved datasource to the types and the
// required fields of the form, which may have changed since it was saved.
func (f Form) CheckResponse(r ConfigureResponse) error {
	var saved []Datasource
	switch {
	case r.Saved != nil:
		saved = []Datasource{*r.Saved}
	case r.List != nil:
		saved = r.List.Datasources
	case r.Test != nil:
		for i, issue := range r.Test.Issues {
			if issue.Field != "" && f.field(issue.Field) == nil {
				return refuse(RuleSetting, "issues", i, "an issue is of a setting that the form does not have")
			}
		}
	}
	for i := range saved {
		for _, v := range saved[i].Values {
			if f.field(v.Name) == nil {
				return refuse(RuleSetting, "datasources", i, "a datasource has a value of a setting that the form does not have")
			}
		}
	}
	return nil
}

// Validate checks the response against its caps and against the request that it answers: it holds the result of the
// operation of the request and no other. It returns the first refusal as an *Error, or nil.
func (r ConfigureResponse) Validate(request ConfigureRequest) error {
	op := r.op()
	if op == opNone || op != request.op() {
		return refuseFrame(RuleRequest, "the response does not hold the result of the operation of the request")
	}
	var err *Error
	switch op {
	case opSettings:
		err = checkForm(r.Settings)
	case opList:
		err = checkDatasourceList(r.List)
	case opSave:
		err = checkSaved(r.Saved)
		if err == nil && request.Save.ID != "" && r.Saved.ID != request.Save.ID {
			err = refuseFrame(RuleSetting, "the datasource is saved under another id")
		}
	case opTest:
		err = checkTestResult(r.Test)
	case opDiscover:
		err = checkDiscovered(r.Discover, request.Discover.Limit)
	case opPreview:
		switch {
		case len(r.Preview.Frames) > MaxPreviewFrames:
			err = refuseFrame(RuleSize, "the preview has more frames than the cap allows")
		case r.Preview.NextCursor != "":
			err = refuseFrame(RuleCursor, "a preview has a next cursor")
		default:
			return r.Preview.Validate()
		}
	case opDelete, opNone:
	}
	if err != nil {
		return err
	}
	return nil
}

// checkSaved holds a datasource that a provider holds: it has an id and a name.
func checkSaved(d *Datasource) *Error {
	if d.ID == "" || d.Name == "" {
		return refuseFrame(RuleSetting, "a datasource that is saved has no id or no name")
	}
	return checkDatasource(d)
}

func checkDatasourceList(list *DatasourceList) *Error {
	if len(list.Datasources) > MaxDatasources {
		return refuseFrame(RuleSetting, "there are more datasources than the cap allows")
	}
	size := 0
	seen := make(map[string]struct{}, len(list.Datasources))
	for i := range list.Datasources {
		d := &list.Datasources[i]
		if err := checkSaved(d); err != nil {
			return refuse(err.Rule, "datasources", i, err.Detail)
		}
		if _, again := seen[d.ID]; again {
			return refuse(RuleSetting, "datasources", i, "the id of a datasource is repeated")
		}
		seen[d.ID] = struct{}{}
		if size += datasourceBytes(d); size > MaxDatasourceListBytes {
			return refuseFrame(RuleSetting, "the texts of the datasources hold more bytes than the cap allows")
		}
	}
	return nil
}

func checkTestResult(r *TestResult) *Error {
	if len(r.Issues) > MaxSettingFields {
		return refuseFrame(RuleSetting, "the test has more issues than the cap allows")
	}
	if r.OK && len(r.Issues) > 0 {
		return refuseFrame(RuleSetting, "a test that passed has an issue")
	}
	for i, issue := range r.Issues {
		if issue.Field != "" && !validSettingName(issue.Field) {
			return refuse(RuleSetting, "issues", i, "the field of an issue is not the name of a setting")
		}
		if issue.Code.Code() == 0 {
			return refuse(RuleEnum, "issues", i, "the code of an issue is not a code")
		}
	}
	return nil
}

func checkDiscovered(r *DiscoverResult, limit int) *Error {
	if len(r.Values) > min(limit, MaxDiscoveryValues) {
		return refuseFrame(RuleRows, "the discovery has more values than were asked for")
	}
	for i, value := range r.Values {
		if err := refuseProviderText(RuleStringBytes, fieldValues, "a value", value, MaxLabelValueBytes); err != nil {
			err.Row = i
			return err
		}
	}
	return nil
}
