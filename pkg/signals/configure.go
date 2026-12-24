package signals

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/credentialshape"
)

// Configurer is the optional half of a Provider that has settings of its own: the datasources of a connection. A
// provider that does not implement it is never called for them, and the server answers Unimplemented for it.
//
// # Who may call
//
// Save, Test, Preview and Discover are actions that a person confirms. A credential is bound to a slot of a
// connection, and the destination of a datasource is a URL that whoever saves it chooses: a saved URL is where the
// next query sends the credential. A host must never expose these actions to a plugin's pages or to an agent, and it
// shows the person the destination and the slot before it sends a Save.
//
// # Secrets
//
// No type of it holds a secret. A datasource that needs a credential names the credential slot that it uses
// (Datasource.CredentialSlot, one of Form.CredentialSlots); the host binds a credential of its store to that slot of
// the connection, through the credential service, and the provider reads it with credential.SourceFor in the client
// that it makes for the connection. Everything that is saved is echoed by List and is read by the host and by
// whatever it shows, so a name or a value that looks like a credential is refused, and so is a URL with a user, a query
// or a fragment.
//
// A provider keeps these rules, which no type can:
//
//   - It sends what is bound to a slot only for a saved datasource that names the slot.
//   - It pins a slot to the origins that the slot's Origins name, when it knows them: in the CreateClient of the
//     connection, credential.SourceFor with credential.WithTarget of credential.Origin for each, so that the host can
//     compare them with what it authorized.
//   - The destination of a slot that is pinned is a field of SettingURL, which is what is compared with the pins: a
//     form that pins a slot and has no such field is refused.
//   - It follows no redirect to another origin with a credential attached, pinned or not: a CheckRedirect of its HTTP
//     client refuses it. Go's client sends again what a Transport attaches and a client certificate, to wherever it is
//     redirected.
//   - A Test of a datasource that is not ByID is a test of values that are not saved, and it sends no credential,
//     unless it is one with a sign-in (Datasource.WithSignIn), which only a type with TriesSignIn is sent, and only a
//     built-in of the host has such a type. The host has then opened a lease of that id and slot for the one test: the
//     provider sends it to the URL of the values of the test and nowhere else, and keeps neither the values nor a byte
//     of the lease. Such a test may lack required fields other than the URL (Form.CheckSignInTest).
//   - Its Describe does not fail because a datasource is unreachable or misconfigured: it says what it can serve, and
//     a signal of a broken source answers a Query with a status. A person mends a datasource with a Save, which a host
//     reaches through the catalog.
//
// # Datasources
//
// The host makes the id of a datasource, so that a Save that is sent again replaces the datasource of its id and never
// makes a second; a provider that does not hold the id makes the datasource. The removal of an id that the provider
// does not hold succeeds. A provider refuses a Save that would take the connection past MaxDatasources or
// MaxDatasourceListBytes. A provider with no datasource yet answers Describe with a catalog that holds no signal, and
// not an error: a host learns from the catalog that the plugin serves Configure.
//
// # Sessions
//
// Configure does not end or change a live session: a session keeps the settings that it was opened with until it
// closes, and a query or a session that starts after a Save or a Delete has returned uses what is saved. A host that
// wants a change applied to a session closes it and opens it again. A session whose credential the host revokes ends
// as it does today.
type Configurer interface {
	// Configure does the one operation of the request, which is valid (ConfigureRequest.Validate), and answers it in
	// the member of the response that has its name. Through pkg/signals/plugin, the connection of the request is one
	// that the plugin has started, the values of a datasource that is saved are ones that Form.CheckSave accepts, and a
	// test of values that are not saved holds no id and no slot, unless it is one with a sign-in (Datasource.WithSignIn).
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
	// CredentialSlots are the credential slots of the plugin that a datasource may use, at most MaxCredentialSlots,
	// with names that are not repeated.
	CredentialSlots []CredentialSlot
	// Types are the products that the plugin can add, at most MaxSourceTypes, with ids that are not repeated, each
	// with some of the Fields. None means one form with every field. A host built before types shows every field and
	// sends no type, and is held to every Required field: mark Required only what such a host must fill.
	Types []SourceType
}

// CredentialSlot is a slot that the plugin declared to the credential service, and the origins that it pins the slot
// to: the only places that the provider sends what is bound to it.
type CredentialSlot struct {
	// Name is the name of the slot.
	Name string
	// Origins are scheme://host[:port], at most MaxSlotOrigins. A provider that pins a slot reports each of them to
	// the credential service in the CreateClient of the connection (credential.WithTarget with credential.Origin), and
	// its plugin's server refuses a datasource of the slot whose URL is of another origin. None says that the
	// provider pins the slot to none, and the destination is then the person's choice alone.
	Origins []string
}

// SettingValue is the value of one setting. A value of the empty text is one that is not set.
type SettingValue struct {
	Name, Value string
}

// Datasource is a datasource of a connection and the values of its settings.
type Datasource struct {
	// ID names the datasource in its connection, at most MaxDatasourceIDBytes. It is the DatasourceUID of the source
	// of what is read from it. The host makes it, and a datasource that is saved always has one. The provider keys its
	// datasources by the connection and the id together: an id is unique only within its connection.
	ID string
	// Name is what a person reads, at most MaxDisplayBytes.
	Name string
	// Values are the values of the settings, at most MaxSettingFields, with names that are not repeated.
	Values []SettingValue
	// CredentialSlot is the slot of Form.CredentialSlots that the datasource uses, and empty when it needs no
	// credential. A provider sends what is bound to a slot only for a datasource that names it.
	CredentialSlot string
	// Type is the SourceType.ID of the datasource, and empty for one of a form with no types, or one that was saved
	// by a host that knows none. A provider works out the type of such a datasource from its values.
	Type string
}

// ByID reports whether the datasource holds an id and nothing else, which in a test names the saved one.
func (d Datasource) ByID() bool {
	return d.ID != "" && d.Name == "" && len(d.Values) == 0 && d.CredentialSlot == "" && d.Type == ""
}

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
	// Save makes a datasource, or replaces the one of its id. It has an id, which the host made, and a name.
	Save *Datasource
	// Delete removes a datasource.
	Delete *DeleteDatasource
	// Test tries a datasource: the saved one of the id, with its credential, when it holds an id and nothing else
	// (ByID), and otherwise the values that it holds, with no credential unless it is one with a sign-in (WithSignIn).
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
// The test of values that are not saved and have no sign-in sends no credential, so it says only that a setting is
// invalid or that the source is unreachable: the plugin's server turns a required setting into an invalid one, a
// failure into an unreachable source, and drops the refusal of a credential that was not sent.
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
	// Checks are the steps of the test, in the order of CheckSteps, each at most once. None says nothing of them, as a
	// plugin built before the member does.
	Checks []TestCheck
	// Sample is one thing that the source says now, for a test that passed, and nil when the test read none.
	Sample *TestSample
	// Choices are what the source offers for one field, and nil when it offers nothing. A test that did not pass may
	// offer them, as one that lacks the very field does. A test with no sign-in may too, of a source that wants none:
	// they are then what an address that may be inside a network says, so a host shows them only after a test that a
	// person confirmed.
	Choices *TestChoices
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
	// DroppedValues counts the values of Saved or List that were left out because the form no longer declares their
	// names (Form.Conform).
	DroppedValues int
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
		return checkSaved(r.Save)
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
	if carriesSecret(d.Name) {
		return refuseFrame(RuleSetting, detailShapedHidden)
	}
	if err := refuseProviderText(
		RuleSetting, "", "the credential slot of a datasource", d.CredentialSlot, MaxNameBytes,
	); err != nil {
		return err
	}
	if d.Type != "" && !validSettingName(d.Type) {
		return refuseFrame(RuleSetting, "the type of a datasource is not the id of a type")
	}
	if carriesSecret(d.Type) {
		return refuseFrame(RuleSetting, detailShapedHidden)
	}
	if len(d.Values) > MaxSettingFields {
		return refuseFrame(RuleSetting, "the datasource has more values than the cap allows")
	}
	for i := range d.Values {
		v := &d.Values[i]
		if !validSettingName(v.Name) {
			return refuse(RuleSetting, fieldValues, i, "the name of a value is not the name of a setting")
		}
		if credentialshape.NamesCredential(v.Name) {
			return refuse(RuleSetting, fieldValues, i, detailNamedHidden)
		}
		if carriesSecret(v.Value) {
			return refuse(RuleSetting, fieldValues, i, detailShapedHidden)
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
	size := len(d.ID) + len(d.Name) + len(d.CredentialSlot) + len(d.Type)
	for i := range d.Values {
		size += len(d.Values[i].Name) + len(d.Values[i].Value)
	}
	return size
}

const (
	fieldValues = "values"
	fieldFields = "fields"
	fieldSlots  = "credential_slots"
)

func validSettingName(name string) bool {
	return len(name) <= MaxSettingNameBytes && !strings.Contains(name, ".") && validSignalID(name)
}

const (
	detailNamedHidden  = "a setting is named as a secret, which is a credential slot and not a setting"
	detailShapedHidden = "a text looks like a credential or is a URL that carries more than a place"
)

// carriesSecret reports whether a text that is saved looks like it holds a secret: a shape of a credential, or an http
// or https URL with a user, a query or a fragment, which is where a secret is put in one.
func carriesSecret(text string) bool {
	if credentialshape.Value(text) {
		return true
	}
	if !credentialshape.HasPrefixFold(text, "http://") && !credentialshape.HasPrefixFold(text, "https://") {
		return false
	}
	u, err := url.Parse(text)
	return err == nil && (u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(text, "#"))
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
	names := make([]string, len(f.CredentialSlots))
	for i := range f.CredentialSlots {
		names[i] = f.CredentialSlots[i].Name
	}
	if err := checkChoiceList(names, "credential slot", MaxCredentialSlots, MaxNameBytes); err != nil {
		return err
	}
	for i := range f.CredentialSlots {
		if err := checkChoiceList(f.CredentialSlots[i].Origins, "origin", MaxSlotOrigins, MaxOriginBytes); err != nil {
			return err
		}
	}
	return checkSourceTypes(f)
}

func checkSettingField(f *SettingField) *Error {
	if !validSettingName(f.Name) {
		return refuseFrame(RuleSetting, "the name of a setting is not a name")
	}
	if credentialshape.NamesCredential(f.Name) {
		return refuseFrame(RuleSetting, detailNamedHidden)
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
	if slices.ContainsFunc(f.Choices, carriesSecret) {
		return refuseFrame(RuleSetting, detailShapedHidden)
	}
	return checkChoiceList(f.Choices, "choice", MaxSettingChoices, MaxSettingChoiceBytes)
}

// checkChoiceList holds a list of names, the choices of a setting, the slots of a form or the origins of a slot, to
// its caps: none is empty and none is repeated.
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
// the form and is of its type, and every required field has one. A datasource of a type is held to its type: it has no
// value of another's field and no credential slot of another, and the fields that its type requires, and only those,
// have a value. The refusal is an *Error of the rule RuleSetting that holds the position of the value, of the field or
// of the slot and never a text of any.
func (f Form) Check(d Datasource) error {
	if err := f.check(&d); err != nil {
		return err
	}
	return nil
}

// CheckSave holds a datasource that is saved to the form, which is valid: it passes Check, it names a credential slot
// when its type requires a sign-in, and a typed one whose slot is pinned has a URL, so that there is something to hold
// to the pins. The pins themselves are held by signalsplugin.CheckPins. A datasource with no type is held as before
// types, for a host that knows none: a host that knows them refuses one with no type when the form has types.
func (f Form) CheckSave(d Datasource) error {
	if err := f.check(&d); err != nil {
		return err
	}
	of := f.sourceType(d.Type)
	if of == nil {
		return nil
	}
	if d.CredentialSlot == "" {
		if of.SignInRequired {
			return refuse(RuleSetting, fieldSlots, NoRow, "the type needs a sign-in and no credential slot is named")
		}
		return nil
	}
	hasURL := slices.ContainsFunc(d.Values, func(v SettingValue) bool {
		return v.Value != "" && f.field(v.Name).Type == SettingURL
	})
	if at := f.slot(d.CredentialSlot); len(f.CredentialSlots[at].Origins) > 0 && !hasURL {
		return refuse(RuleSetting, fieldSlots, at, "the credential slot is pinned and no URL has a value")
	}
	return nil
}

// CheckTest holds a datasource that is tested before it is saved to the form, which is valid. One of a type needs only
// its URL, so that a test can be made to find another field out (TestResult.Choices): its values and slot are of the
// type, and the URL of a type that has one, and every URL that its type requires, has a value. One with no type passes
// Check, as before types.
func (f Form) CheckTest(d Datasource) error {
	if err := f.checkTest(&d); err != nil {
		return err
	}
	return nil
}

// CheckSignInTest holds a datasource that is tested with a sign-in before it is saved (Datasource.WithSignIn) to the
// form, which is valid: it passes CheckTest and its type tries a sign-in, so it has the one URL that the sign-in goes
// to. The pins of the slot are held by signalsplugin.CheckPins.
func (f Form) CheckSignInTest(d Datasource) error {
	if !d.WithSignIn() {
		return refuseFrame(RuleSetting, "a test with a sign-in holds no new id, type and credential slot")
	}
	if err := f.checkTest(&d); err != nil {
		return err
	}
	if !f.sourceType(d.Type).TriesSignIn {
		return refuseFrame(RuleSetting, "the type of the datasource tries no sign-in before it is saved")
	}
	return nil
}

func (f *Form) checkTest(d *Datasource) *Error {
	if d.Type == "" {
		return f.check(d)
	}
	if err := f.checkValues(d); err != nil {
		return err
	}
	of := f.sourceType(d.Type)
	urls := f.urls(of)
	for i := range f.Fields {
		name := f.Fields[i].Name
		if f.Fields[i].Type != SettingURL || d.holds(name) {
			continue
		}
		if slices.ContainsFunc(of.Fields, func(s SourceField) bool { return s.Name == name && (s.Required || urls == 1) }) {
			return refuse(RuleSetting, fieldFields, i, "the URL that is tested has no value")
		}
	}
	return nil
}

// holds reports whether the datasource has a value of the setting.
func (d *Datasource) holds(name string) bool {
	return slices.ContainsFunc(d.Values, func(v SettingValue) bool { return v.Name == name && v.Value != "" })
}

func (f *Form) check(d *Datasource) *Error {
	if err := f.checkValues(d); err != nil {
		return err
	}
	of := f.sourceType(d.Type)
	for i := range f.Fields {
		name := f.Fields[i].Name
		required := f.Fields[i].Required
		if of != nil {
			required = slices.ContainsFunc(of.Fields, func(s SourceField) bool { return s.Name == name && s.Required })
		}
		if required && !d.holds(name) {
			return refuse(RuleSetting, fieldFields, i, "a required setting has no value")
		}
	}
	return nil
}

// checkValues holds what a datasource has to the form and to its type, whatever it lacks.
func (f *Form) checkValues(d *Datasource) *Error {
	if err := checkDatasource(d); err != nil {
		return err
	}
	at := f.slot(d.CredentialSlot)
	if d.CredentialSlot != "" && at < 0 {
		return refuseFrame(RuleSetting, "the datasource uses a credential slot that the form does not have")
	}
	var of *SourceType
	if d.Type != "" {
		if of = f.sourceType(d.Type); of == nil {
			return refuseFrame(RuleSetting, "the datasource is of a type that the form does not have")
		}
	}
	if of != nil && d.CredentialSlot != "" && len(of.CredentialSlots) > 0 &&
		!slices.Contains(of.CredentialSlots, d.CredentialSlot) {
		return refuse(RuleSetting, fieldSlots, at, "the credential slot is not one that the type uses")
	}
	for i := range d.Values {
		field := f.field(d.Values[i].Name)
		if field == nil {
			return refuse(RuleSetting, fieldValues, i, "a value is of a setting that the form does not have")
		}
		if of != nil && d.Values[i].Value != "" && !of.has(field.Name) {
			return refuse(RuleSetting, fieldValues, i, "a value is of a setting that the type does not have")
		}
		if d.Values[i].Value != "" && !field.accepts(d.Values[i].Value) {
			return refuse(RuleSetting, fieldValues, i, "a value is not of the type of its setting")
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

// Conform holds what a provider answered to its form. It returns the answer Redacted and without the values of a saved
// or listed datasource that are of no field of the form, counted in DroppedValues, and refuses an issue of a test that
// names no field of the form. It cleans the values that a test offers for a field, leaves out any that the field does
// not take, and all of them for a field that is offered none (Offerable). It does not hold a saved datasource to the
// types and the required fields of the form, which may have changed since it was saved, and it forgets a Type that the
// form no longer has. The answer that it is given is not changed.
func (f Form) Conform(r ConfigureResponse) (ConfigureResponse, error) {
	if r.Test != nil {
		for i, issue := range r.Test.Issues {
			if issue.Field != "" && f.field(issue.Field) == nil {
				return ConfigureResponse{}, refuse(RuleSetting, "issues", i,
					"an issue is of a setting that the form does not have")
			}
		}
	}
	if r.Test != nil && r.Test.Choices != nil {
		test := *r.Test
		if f.Offerable("", test.Choices.Field) {
			test.Choices = test.Choices.cleaned(f.field(test.Choices.Field))
		} else {
			test.Choices = nil
		}
		r.Test = &test
	}
	// What the provider counted is not the count of this answer.
	r.DroppedValues = 0
	out := r.leftOut(func(v SettingValue) bool { return f.field(v.Name) != nil && readable(v) })
	forget := func(d *Datasource) {
		if d.Type != "" && f.sourceType(d.Type) == nil {
			d.Type = ""
		}
	}
	// leftOut made copies of the datasources, which are changed here.
	switch {
	case out.Saved != nil:
		forget(out.Saved)
	case out.List != nil:
		for i := range out.List.Datasources {
			forget(&out.List.Datasources[i])
		}
	}
	return out, nil
}

// Redacted returns the answer as a reader takes it: a value of a saved or listed datasource that looks like a
// credential, or whose name says that it is one, is left out, and a name that looks like one gives way to the id, each
// counted in DroppedValues. Such a text is refused when it is sent, and one that is read, a false positive or one that
// was saved before the rules grew, takes no other datasource with it. It also leaves out each optional part of the
// answer that breaks a rule that a later version may loosen: a type of a form or a part of one, the type of a
// datasource, and the steps, the sample and the offered values of a test. A reader calls Redacted and then Validate.
// The answer that it is given is not changed.
func (r ConfigureResponse) Redacted() ConfigureResponse {
	return r.known().leftOut(readable)
}

// readable reports whether a value of a datasource may be read by a host.
func readable(v SettingValue) bool {
	return !credentialshape.NamesCredential(v.Name) && !carriesSecret(v.Value)
}

// leftOut returns the answer with only the values that keep takes, and no name that looks like a secret.
func (r ConfigureResponse) leftOut(keep func(SettingValue) bool) ConfigureResponse {
	dropped := 0
	refused := func(v SettingValue) bool { return !keep(v) }
	one := func(d Datasource) Datasource {
		if carriesSecret(d.Name) {
			d.Name = d.ID
			dropped++
		}
		if !slices.ContainsFunc(d.Values, refused) {
			return d
		}
		var values []SettingValue
		for _, v := range d.Values {
			if keep(v) {
				values = append(values, v)
			} else {
				dropped++
			}
		}
		d.Values = values
		return d
	}
	switch {
	case r.Saved != nil:
		saved := one(*r.Saved)
		r.Saved = &saved
	case r.List != nil:
		datasources := slices.Clone(r.List.Datasources)
		for i := range datasources {
			datasources[i] = one(datasources[i])
		}
		r.List = &DatasourceList{Datasources: datasources}
	}
	if dropped > 0 {
		r.DroppedValues = min(r.DroppedValues+dropped, MaxDroppedValues)
	}
	return r
}

// Validate checks the response against its caps and against the request that it answers: it holds the result of the
// operation of the request and no other. It returns the first refusal as an *Error, or nil.
func (r ConfigureResponse) Validate(request ConfigureRequest) error {
	op := r.op()
	if op == opNone || op != request.op() {
		return refuseFrame(RuleRequest, "the response does not hold the result of the operation of the request")
	}
	if most := droppedMost(op); r.DroppedValues < 0 || r.DroppedValues > most {
		return refuseFrame(RuleSetting, "the count of dropped values is out of its range")
	}
	var err *Error
	switch op {
	case opSettings:
		err = checkForm(r.Settings)
	case opList:
		err = checkDatasourceList(r.List)
	case opSave:
		err = checkSaved(r.Saved)
		if err == nil && r.Saved.ID != request.Save.ID {
			err = refuseFrame(RuleSetting, "the datasource is saved under another id")
		}
	case opTest:
		err = checkTestResult(r.Test, !request.Test.ByID() && !request.Test.WithSignIn())
	case opDiscover:
		err = checkDiscovered(r.Discover, request.Discover.Limit)
	case opPreview:
		err = checkPreviewed(r.Preview, request.Connection, &request.Preview.Subject)
		if err == nil {
			return r.Preview.Validate()
		}
	case opDelete, opNone:
	}
	if err != nil {
		return err
	}
	return nil
}

// droppedMost is the most values that an answer of the operation counts as dropped.
func droppedMost(op configureOp) int {
	if op == opList || op == opSave {
		return MaxDroppedValues
	}
	return 0
}

// checkPreviewed holds a preview to the caps of its own and to what was asked: the connection, and the one subject.
// The frames themselves are held to the caps of a response by QueryResponse.Validate.
func checkPreviewed(r *QueryResponse, connection string, asked *QuerySubject) *Error {
	if len(r.Frames) > MaxPreviewFrames {
		return refuseFrame(RuleSize, "the preview has more frames than the cap allows")
	}
	if r.NextCursor != "" {
		return refuseFrame(RuleCursor, "a preview has a next cursor")
	}
	want, err := checkQuerySubject(connection, asked)
	if err != nil {
		return err
	}
	for i := range r.Frames {
		meta := &r.Frames[i].Meta
		// A frame that holds no data may say no source.
		if id := meta.Source.ConnectionID; id != connection && (id != "" || meta.Status == StatusOK) {
			return refuse(RuleSource, "frames", i, "a frame of the preview is not of the connection of the request")
		}
		for j := range meta.Subjects {
			entry := meta.Subjects[j]
			key, refused := entryKey(&entry)
			if refused != nil {
				return refused
			}
			entry.AddressKey = key
			if subjectIdentity(&entry) != want {
				return refuse(RuleSubjectEntry, "frames", i, "a frame of the preview is of a subject that was not asked")
			}
		}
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

func checkTestResult(r *TestResult, unsaved bool) *Error {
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
		if unsaved && issue.Code != IssueInvalid && issue.Code != IssueUnreachable {
			return refuse(RuleSetting, "issues", i,
				"a test of values that are not saved says more than that a value is invalid or a source unreachable")
		}
	}
	return checkTestFindings(r)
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
