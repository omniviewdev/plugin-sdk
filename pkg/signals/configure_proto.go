package signals

import (
	"time"

	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The conversions of the messages of Configure, under the rules of those of query_proto.go: a ToProto makes the
// message of any value, and a From checks every count against its cap before it allocates, refuses by RuleWire and
// runs no Validate. A word that a newer version adds is kept as no word.

// ToProto returns the message of the request. A request is sent after Validate accepts it, and one that holds more than
// one operation is not one: the message holds one member of a oneof, and ToProto keeps the first.
func (r ConfigureRequest) ToProto() *signalspb.ConfigureRequest {
	out := &signalspb.ConfigureRequest{Connection: r.Connection, DeadlineNs: int64(r.Deadline)}
	switch {
	case r.Settings != nil:
		out.Operation = &signalspb.ConfigureRequest_Settings{Settings: &signalspb.ReadSettings{}}
	case r.List != nil:
		out.Operation = &signalspb.ConfigureRequest_List{List: &signalspb.ListDatasources{}}
	case r.Save != nil:
		out.Operation = &signalspb.ConfigureRequest_Save{Save: datasourceToProto(r.Save)}
	case r.Delete != nil:
		out.Operation = &signalspb.ConfigureRequest_Delete{Delete: &signalspb.DeleteDatasource{Id: r.Delete.ID}}
	case r.Test != nil:
		out.Operation = &signalspb.ConfigureRequest_Test{Test: datasourceToProto(r.Test)}
	case r.Discover != nil:
		d := r.Discover
		out.Operation = &signalspb.ConfigureRequest_Discover{Discover: &signalspb.DiscoverRequest{
			Datasource: d.Datasource, Metric: d.Metric, Label: d.Label, Matchers: labelsToProto(d.Matchers),
			From: d.From, To: d.To, Limit: int64(d.Limit),
		}}
	case r.Preview != nil:
		p := r.Preview
		out.Operation = &signalspb.ConfigureRequest_Preview{Preview: &signalspb.PreviewRequest{
			Datasource: p.Datasource, Recipe: recipeToProto(&p.Recipe), Subject: querySubjectToProto(&p.Subject),
			Window: readWindowToProto(&p.Window),
		}}
	}
	return out
}

// ConfigureRequestFromProto returns the request that a message holds. It is what a host sent.
func ConfigureRequestFromProto(m *signalspb.ConfigureRequest) (ConfigureRequest, error) {
	return lift(configureRequestFromProto(m))
}

func configureRequestFromProto(m *signalspb.ConfigureRequest) (ConfigureRequest, *Error) {
	if m == nil {
		return ConfigureRequest{}, refuseNoMessage("request")
	}
	out := ConfigureRequest{Connection: m.GetConnection(), Deadline: time.Duration(m.GetDeadlineNs())}
	var err *Error
	switch op := m.GetOperation().(type) {
	case *signalspb.ConfigureRequest_Settings:
		out.Settings = &ReadSettings{}
	case *signalspb.ConfigureRequest_List:
		out.List = &ListDatasources{}
	case *signalspb.ConfigureRequest_Save:
		out.Save, err = datasourceFromProto(op.Save)
	case *signalspb.ConfigureRequest_Delete:
		out.Delete = &DeleteDatasource{ID: op.Delete.GetId()}
	case *signalspb.ConfigureRequest_Test:
		out.Test, err = datasourceFromProto(op.Test)
	case *signalspb.ConfigureRequest_Discover:
		out.Discover, err = discoverFromProto(op.Discover)
	case *signalspb.ConfigureRequest_Preview:
		out.Preview, err = previewFromProto(op.Preview)
	}
	if err != nil {
		return ConfigureRequest{}, err
	}
	return out, nil
}

func datasourceToProto(d *Datasource) *signalspb.Datasource {
	out := &signalspb.Datasource{Id: d.ID, Name: d.Name, CredentialSlot: d.CredentialSlot, Type: d.Type}
	if len(d.Values) > 0 {
		out.Values = make([]*signalspb.SettingValue, len(d.Values))
		for i := range d.Values {
			out.Values[i] = &signalspb.SettingValue{Name: d.Values[i].Name, Value: d.Values[i].Value}
		}
	}
	return out
}

func datasourceFromProto(m *signalspb.Datasource) (*Datasource, *Error) {
	if len(m.GetValues()) > MaxSettingFields {
		return nil, refuseCount("values")
	}
	if holdsNil(m.GetValues()) {
		return nil, refuseNilElement()
	}
	out := &Datasource{ID: m.GetId(), Name: m.GetName(), CredentialSlot: m.GetCredentialSlot(), Type: m.GetType()}
	if len(m.GetValues()) > 0 {
		out.Values = make([]SettingValue, len(m.GetValues()))
		for i, v := range m.GetValues() {
			out.Values[i] = SettingValue{Name: v.GetName(), Value: v.GetValue()}
		}
	}
	return out, nil
}

func discoverFromProto(m *signalspb.DiscoverRequest) (*DiscoverRequest, *Error) {
	if len(m.GetMatchers()) > MaxDiscoveryMatchers {
		return nil, refuseCount("matchers")
	}
	if holdsNil(m.GetMatchers()) {
		return nil, refuseNilElement()
	}
	return &DiscoverRequest{
		Datasource: m.GetDatasource(), Metric: m.GetMetric(), Label: m.GetLabel(),
		Matchers: labelsFromProto(m.GetMatchers()), From: m.GetFrom(), To: m.GetTo(), Limit: intOf(m.GetLimit()),
	}, nil
}

func previewFromProto(m *signalspb.PreviewRequest) (*PreviewRequest, *Error) {
	recipe, err := recipeFromProto(m.GetRecipe())
	if err != nil {
		return nil, err
	}
	subject, err := querySubjectFromProto(m.GetSubject())
	if err != nil {
		return nil, err
	}
	window, err := readWindowFromProto(m.GetWindow())
	if err != nil {
		return nil, err
	}
	out := &PreviewRequest{Datasource: m.GetDatasource(), Subject: subject, Window: window}
	if recipe != nil {
		out.Recipe = *recipe
	}
	return out, nil
}

// ToProto returns the message of the response.
func (r ConfigureResponse) ToProto() *signalspb.ConfigureResponse {
	out := &signalspb.ConfigureResponse{DroppedValues: clampU32(int64(r.DroppedValues))}
	switch {
	case r.Settings != nil:
		out.Result = &signalspb.ConfigureResponse_Settings{Settings: formToProto(r.Settings)}
	case r.List != nil:
		list := &signalspb.DatasourceList{}
		if len(r.List.Datasources) > 0 {
			list.Datasources = make([]*signalspb.Datasource, len(r.List.Datasources))
			for i := range r.List.Datasources {
				list.Datasources[i] = datasourceToProto(&r.List.Datasources[i])
			}
		}
		out.Result = &signalspb.ConfigureResponse_List{List: list}
	case r.Saved != nil:
		out.Result = &signalspb.ConfigureResponse_Saved{Saved: datasourceToProto(r.Saved)}
	case r.Deleted != nil:
		out.Result = &signalspb.ConfigureResponse_Deleted{Deleted: &signalspb.Deleted{}}
	case r.Test != nil:
		out.Result = &signalspb.ConfigureResponse_Test{Test: testResultToProto(r.Test)}
	case r.Discover != nil:
		out.Result = &signalspb.ConfigureResponse_Discover{Discover: &signalspb.DiscoverResult{
			Values: r.Discover.Values, Truncated: r.Discover.Truncated,
		}}
	case r.Preview != nil:
		out.Result = &signalspb.ConfigureResponse_Preview{Preview: r.Preview.ToProto()}
	}
	return out
}

func formToProto(f *Form) *signalspb.SettingsForm {
	out := &signalspb.SettingsForm{}
	if len(f.CredentialSlots) > 0 {
		out.CredentialSlots = make([]*signalspb.CredentialSlot, len(f.CredentialSlots))
		for i := range f.CredentialSlots {
			out.CredentialSlots[i] = &signalspb.CredentialSlot{
				Name: f.CredentialSlots[i].Name, Origins: f.CredentialSlots[i].Origins,
			}
		}
	}
	if len(f.Fields) > 0 {
		out.Fields = make([]*signalspb.SettingField, len(f.Fields))
		for i := range f.Fields {
			field := &f.Fields[i]
			out.Fields[i] = &signalspb.SettingField{
				Name: field.Name, Display: field.Display, Help: field.Help,
				Type: wireEnum[signalspb.SettingType](field.Type.Code()), Required: field.Required, Choices: field.Choices,
			}
		}
	}
	if len(f.Types) > 0 {
		out.Types = make([]*signalspb.SourceType, len(f.Types))
		for i := range f.Types {
			out.Types[i] = sourceTypeToProto(&f.Types[i])
		}
	}
	return out
}

func sourceTypeToProto(t *SourceType) *signalspb.SourceType {
	out := &signalspb.SourceType{
		Id: t.ID, Name: t.Name, Description: t.Description, Icon: iconName(t.Icon), TriesSignIn: t.TriesSignIn,
		CredentialSlots: t.CredentialSlots, SignInRequired: t.SignInRequired,
	}
	if len(t.Fields) > 0 {
		out.Fields = make([]*signalspb.SourceField, len(t.Fields))
		for i, f := range t.Fields {
			out.Fields[i] = &signalspb.SourceField{Name: f.Name, Required: f.Required, Help: f.Help, Example: f.Example}
		}
	}
	if len(t.Kinds) > 0 {
		out.Kinds = make([]signalspb.Kind, len(t.Kinds))
		for i, kind := range t.Kinds {
			out.Kinds[i] = wireEnum[signalspb.Kind](kind.Code())
		}
	}
	return out
}

func testResultToProto(r *TestResult) *signalspb.TestResult {
	out := &signalspb.TestResult{Ok: r.OK}
	if len(r.Issues) > 0 {
		out.Issues = make([]*signalspb.SettingIssue, len(r.Issues))
		for i := range r.Issues {
			out.Issues[i] = &signalspb.SettingIssue{
				Field: r.Issues[i].Field, Code: wireEnum[signalspb.SettingIssueCode](r.Issues[i].Code.Code()),
			}
		}
	}
	if len(r.Checks) > 0 {
		out.Checks = make([]*signalspb.TestCheck, len(r.Checks))
		for i, check := range r.Checks {
			out.Checks[i] = &signalspb.TestCheck{
				Step:         wireEnum[signalspb.CheckStep](check.Step.Code()),
				Result:       wireEnum[signalspb.CheckResult](check.Result.Code()),
				Milliseconds: check.Milliseconds,
				Reason:       wireEnum[signalspb.CheckReason](check.Reason.Code()),
			}
		}
	}
	if c := r.Choices; c != nil {
		out.Choices = &signalspb.TestChoices{Field: c.Field, More: c.More}
		if len(c.Choices) > 0 {
			out.Choices.Choices = make([]*signalspb.TestChoice, len(c.Choices))
			for i, choice := range c.Choices {
				out.Choices.Choices[i] = &signalspb.TestChoice{Value: choice.Value, Name: choice.Name}
			}
		}
	}
	if s := r.Sample; s != nil {
		out.Sample = &signalspb.TestSample{Name: s.Name, Unit: s.Unit, Value: s.Value}
		if len(s.Points) > 0 {
			out.Sample.Points = make([]*signalspb.SamplePoint, len(s.Points))
			for i, point := range s.Points {
				out.Sample.Points[i] = &signalspb.SamplePoint{Time: point.Time, Value: point.Value}
			}
		}
	}
	return out
}

// ConfigureResponseFromProto returns the response that a message holds. It is what a plugin sent.
func ConfigureResponseFromProto(m *signalspb.ConfigureResponse) (ConfigureResponse, error) {
	return lift(configureResponseFromProto(m))
}

func configureResponseFromProto(m *signalspb.ConfigureResponse) (ConfigureResponse, *Error) {
	if m == nil {
		return ConfigureResponse{}, refuseNoMessage("response")
	}
	out := ConfigureResponse{DroppedValues: int(m.GetDroppedValues())}
	var err *Error
	switch result := m.GetResult().(type) {
	case *signalspb.ConfigureResponse_Settings:
		out.Settings, err = formFromProto(result.Settings)
	case *signalspb.ConfigureResponse_List:
		out.List, err = datasourceListFromProto(result.List)
	case *signalspb.ConfigureResponse_Saved:
		out.Saved, err = datasourceFromProto(result.Saved)
	case *signalspb.ConfigureResponse_Deleted:
		out.Deleted = &Deleted{}
	case *signalspb.ConfigureResponse_Test:
		out.Test, err = testResultFromProto(result.Test)
	case *signalspb.ConfigureResponse_Discover:
		if len(result.Discover.GetValues()) > MaxDiscoveryValues {
			return ConfigureResponse{}, refuseCount("values")
		}
		out.Discover = &DiscoverResult{
			Values: nilIfNoStrings(result.Discover.GetValues()), Truncated: result.Discover.GetTruncated(),
		}
	case *signalspb.ConfigureResponse_Preview:
		if len(result.Preview.GetFrames()) > MaxPreviewFrames {
			return ConfigureResponse{}, refuseCount("frames")
		}
		var preview QueryResponse
		preview, err = queryResponseFromProto(result.Preview)
		out.Preview = &preview
	}
	if err != nil {
		return ConfigureResponse{}, err
	}
	return out, nil
}

func formFromProto(m *signalspb.SettingsForm) (*Form, *Error) {
	if len(m.GetFields()) > MaxSettingFields {
		return nil, refuseCount("fields")
	}
	if len(m.GetCredentialSlots()) > MaxCredentialSlots {
		return nil, refuseCount("credential slots")
	}
	if len(m.GetTypes()) > readHeadroom*MaxSourceTypes {
		return nil, refuseCount("types")
	}
	if holdsNil(m.GetFields()) || holdsNil(m.GetCredentialSlots()) || holdsNil(m.GetTypes()) {
		return nil, refuseNilElement()
	}
	out := &Form{}
	if len(m.GetTypes()) > 0 {
		out.Types = make([]SourceType, len(m.GetTypes()))
		for i, t := range m.GetTypes() {
			of, err := sourceTypeFromProto(t)
			if err != nil {
				return nil, err
			}
			out.Types[i] = of
		}
	}
	if len(m.GetCredentialSlots()) > 0 {
		out.CredentialSlots = make([]CredentialSlot, len(m.GetCredentialSlots()))
		for i, slot := range m.GetCredentialSlots() {
			if len(slot.GetOrigins()) > MaxSlotOrigins {
				return nil, refuseCount("origins")
			}
			out.CredentialSlots[i] = CredentialSlot{Name: slot.GetName(), Origins: nilIfNoStrings(slot.GetOrigins())}
		}
	}
	if len(m.GetFields()) > 0 {
		out.Fields = make([]SettingField, len(m.GetFields()))
		for i, f := range m.GetFields() {
			if len(f.GetChoices()) > MaxSettingChoices {
				return nil, refuseCount("choices")
			}
			out.Fields[i] = SettingField{
				Name: f.GetName(), Display: f.GetDisplay(), Help: f.GetHelp(),
				Type: SettingTypeFromCode(int(f.GetType())), Required: f.GetRequired(),
				Choices: nilIfNoStrings(f.GetChoices()),
			}
		}
	}
	return out, nil
}

func sourceTypeFromProto(m *signalspb.SourceType) (SourceType, *Error) {
	if len(m.GetKinds()) > MaxSourceTypeKinds {
		return SourceType{}, refuseCount("kinds")
	}
	if len(m.GetFields()) > MaxSettingFields {
		return SourceType{}, refuseCount("fields")
	}
	if len(m.GetCredentialSlots()) > MaxCredentialSlots {
		return SourceType{}, refuseCount("credential slots")
	}
	if holdsNil(m.GetFields()) {
		return SourceType{}, refuseNilElement()
	}
	out := SourceType{
		ID: m.GetId(), Name: m.GetName(), Description: m.GetDescription(), Icon: iconName(m.GetIcon()),
		CredentialSlots: nilIfNoStrings(m.GetCredentialSlots()), SignInRequired: m.GetSignInRequired(),
		TriesSignIn: m.GetTriesSignIn(),
	}
	if len(m.GetFields()) > 0 {
		out.Fields = make([]SourceField, len(m.GetFields()))
		for i, f := range m.GetFields() {
			out.Fields[i] = SourceField{
				Name: f.GetName(), Required: f.GetRequired(), Help: f.GetHelp(), Example: f.GetExample(),
			}
		}
	}
	if len(m.GetKinds()) > 0 {
		out.Kinds = make([]Kind, len(m.GetKinds()))
		for i, kind := range m.GetKinds() {
			out.Kinds[i] = KindFromCode(int(kind))
		}
	}
	return out, nil
}

func datasourceListFromProto(m *signalspb.DatasourceList) (*DatasourceList, *Error) {
	if len(m.GetDatasources()) > MaxDatasources {
		return nil, refuseCount("datasources")
	}
	if holdsNil(m.GetDatasources()) {
		return nil, refuseNilElement()
	}
	out := &DatasourceList{}
	if len(m.GetDatasources()) > 0 {
		out.Datasources = make([]Datasource, len(m.GetDatasources()))
		for i, d := range m.GetDatasources() {
			datasource, err := datasourceFromProto(d)
			if err != nil {
				return nil, err
			}
			out.Datasources[i] = *datasource
		}
	}
	return out, nil
}

func testResultFromProto(m *signalspb.TestResult) (*TestResult, *Error) {
	if len(m.GetIssues()) > MaxSettingFields {
		return nil, refuseCount("issues")
	}
	if len(m.GetChecks()) > MaxTestChecks {
		return nil, refuseCount("checks")
	}
	if len(m.GetSample().GetPoints()) > readHeadroom*MaxSamplePoints {
		return nil, refuseCount("points")
	}
	if holdsNil(m.GetIssues()) || holdsNil(m.GetChecks()) || holdsNil(m.GetSample().GetPoints()) {
		return nil, refuseNilElement()
	}
	out := &TestResult{OK: m.GetOk()}
	if c := m.GetChoices(); c != nil {
		if len(c.GetChoices()) > readHeadroom*MaxTestChoices {
			return nil, refuseCount("choices")
		}
		if holdsNil(c.GetChoices()) {
			return nil, refuseNilElement()
		}
		out.Choices = &TestChoices{Field: c.GetField(), More: c.GetMore()}
		if len(c.GetChoices()) > 0 {
			out.Choices.Choices = make([]TestChoice, len(c.GetChoices()))
			for i, choice := range c.GetChoices() {
				out.Choices.Choices[i] = TestChoice{Value: choice.GetValue(), Name: choice.GetName()}
			}
		}
	}
	if len(m.GetChecks()) > 0 {
		out.Checks = make([]TestCheck, len(m.GetChecks()))
		for i, check := range m.GetChecks() {
			out.Checks[i] = TestCheck{
				Step: CheckStepFromCode(int(check.GetStep())), Result: CheckResultFromCode(int(check.GetResult())),
				Milliseconds: check.GetMilliseconds(), Reason: CheckReasonFromCode(int(check.GetReason())),
			}
		}
	}
	if s := m.GetSample(); s != nil {
		out.Sample = &TestSample{Name: s.GetName(), Unit: s.GetUnit(), Value: s.GetValue()}
		if len(s.GetPoints()) > 0 {
			out.Sample.Points = make([]SamplePoint, len(s.GetPoints()))
			for i, point := range s.GetPoints() {
				out.Sample.Points[i] = SamplePoint{Time: point.GetTime(), Value: point.GetValue()}
			}
		}
	}
	if len(m.GetIssues()) > 0 {
		out.Issues = make([]SettingIssue, len(m.GetIssues()))
		for i, issue := range m.GetIssues() {
			out.Issues[i] = SettingIssue{Field: issue.GetField(), Code: SettingIssueCodeFromCode(int(issue.GetCode()))}
		}
	}
	return out, nil
}
