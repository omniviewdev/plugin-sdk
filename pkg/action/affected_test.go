package action_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/stretchr/testify/require"
)

const (
	affectedResourceJSON = `{"type":"pods","scope":[],"id":"pod","incarnation":"uid","disposition":"accepted"}`
	affectedFrameJSON    = `{"sequence":1,"resources":[` + affectedResourceJSON + `],"final":false}`
	affectedFinalJSON    = `{"sequence":1,"resources":[],"final":true}`
	affectedScopeJSON    = `{"dimension":"namespace","value":""},{"dimension":"zone","value":"α"}`
)

func affectedTestFrame() action.AffectedFrame {
	return action.AffectedFrame{
		Sequence: 1,
		Resources: []action.AffectedResource{{
			Type: "pods", ID: "pod", Incarnation: "uid", Disposition: action.DispositionAccepted,
		}},
	}
}

func TestAffectedFrameRoundTrip(t *testing.T) {
	scoped := affectedTestFrame()
	scoped.Resources[0].Scope = []action.AffectedScope{{Dimension: "namespace"}, {Dimension: "zone", Value: "α"}}
	scoped.Resources[0].Disposition = action.DispositionUncertain
	scopedJSON := strings.Replace(affectedFrameJSON, `"scope":[]`, `"scope":[`+affectedScopeJSON+`]`, 1)
	scopedJSON = strings.Replace(scopedJSON, `"accepted"`, `"uncertain"`, 1)

	for _, tc := range []struct {
		name string
		in   action.AffectedFrame
		wire string
	}{
		{"nil scope", affectedTestFrame(), affectedFrameJSON},
		{"canonical scope", scoped, scopedJSON},
		{"nil final resources", action.AffectedFrame{Sequence: 1, Final: true}, affectedFinalJSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.wire, string(raw))
			var decoded action.AffectedFrame
			require.NoError(t, json.Unmarshal(raw, &decoded))
			require.NotNil(t, decoded.Resources)
			for _, resource := range decoded.Resources {
				require.NotNil(t, resource.Scope)
			}
			out, err := json.Marshal(decoded)
			require.NoError(t, err)
			require.Equal(t, raw, out)
		})
	}
}

func TestAffectedFrameRejectsMalformedJSON(t *testing.T) {
	edit := func(old, new string) string { return strings.Replace(affectedFrameJSON, old, new, 1) }
	scope := func(items string) string { return edit(`"scope":[]`, `"scope":[`+items+`]`) }
	for _, tc := range []struct{ name, wire string }{
		{"null frame", `null`},
		{"non-object frame", `[]`},
		{"extra frame member", edit(`"sequence":1`, `"sequence":1,"data":{}`)},
		{"duplicate frame member", edit(`"sequence":1`, `"sequence":1,"\u0073equence":1`)},
		{"missing sequence", edit(`"sequence":1,`, ``)},
		{"null sequence", edit(`"sequence":1`, `"sequence":null`)},
		{"zero sequence", edit(`"sequence":1`, `"sequence":0`)},
		{"non-integer sequence", edit(`"sequence":1`, `"sequence":1.0`)},
		{"overflowing sequence", edit(`"sequence":1`, `"sequence":4294967296`)},
		{"null resources", edit(`[`+affectedResourceJSON+`]`, `null`)},
		{"empty data frame", edit(affectedResourceJSON, ``)},
		{"nonempty final frame", edit(`false`, `true`)},
		{"missing resources", `{"sequence":1,"final":true}`},
		{"missing final", edit(`,"final":false`, ``)},
		{"null final", edit(`false`, `null`)},
		{"null resource", edit(affectedResourceJSON, `null`)},
		{"null scope", edit(`"scope":[]`, `"scope":null`)},
		{"missing scope", edit(`"scope":[],`, ``)},
		{"wrong scope kind", edit(`"scope":[]`, `"scope":{}`)},
		{"null scope entry", scope(`null`)},
		{"null scope dimension", scope(`{"dimension":null,"value":""}`)},
		{"null scope value", scope(`{"dimension":"namespace","value":null}`)},
		{"missing scope value", scope(`{"dimension":"namespace"}`)},
		{"extra scope member", scope(`{"dimension":"namespace","value":"","extra":false}`)},
		{"duplicate scope member", scope(`{"dimension":"namespace","value":"","\u0076alue":""}`)},
		{"empty scope dimension", scope(`{"dimension":"","value":""}`)},
		{"duplicate scope dimensions", scope(`{"dimension":"namespace","value":""},{"dimension":"namespace","value":"other"}`)},
		{"out of order scope", scope(`{"dimension":"zone","value":"east"},{"dimension":"namespace","value":""}`)},
		{"extra provider member", edit(`"type":"pods"`, `"type":"pods","provider":"kube"`)},
		{"wrong member casing", edit(`"id":"pod"`, `"ID":"pod"`)},
		{"duplicate resource member", edit(`"id":"pod"`, `"id":"pod","\u0069d":"pod"`)},
		{"empty type", edit(`"type":"pods"`, `"type":""`)},
		{"null id", edit(`"id":"pod"`, `"id":null`)},
		{"empty incarnation", edit(`"incarnation":"uid"`, `"incarnation":""`)},
		{"unknown disposition", edit(`"accepted"`, `"previewed"`)},
		{"duplicate identity with other disposition", edit(affectedResourceJSON,
			affectedResourceJSON+`,`+strings.Replace(affectedResourceJSON, `"accepted"`, `"uncertain"`, 1))},
		{"invalid UTF-8", edit(`"pod"`, "\"\xff\"")},
		{"unpaired surrogate", edit(`"pod"`, `"\ud800"`)},
		{"trailing document", affectedFrameJSON + ` []`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := affectedTestFrame()
			require.Error(t, json.Unmarshal([]byte(tc.wire), &out))
			require.Equal(t, affectedTestFrame(), out)
		})
	}
}

func TestAffectedFrameByteLimit(t *testing.T) {
	frame := affectedTestFrame()
	maxIDBytes := action.MaxAffectedFrameBytes - len(affectedFrameJSON) + len(frame.Resources[0].ID)
	frame.Resources[0].ID = strings.Repeat("<", maxIDBytes/6) + strings.Repeat("x", maxIDBytes%6)
	raw, err := json.Marshal(frame)
	require.NoError(t, err)
	require.Len(t, raw, action.MaxAffectedFrameBytes)
	var decoded action.AffectedFrame
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, frame.Resources[0].ID, decoded.Resources[0].ID)

	frame.Resources[0].ID += "x"
	var seq action.AffectedSequence
	require.ErrorIs(t, seq.Accept(&frame), action.ErrLimit)
	_, err = json.Marshal(frame)
	require.ErrorIs(t, err, action.ErrLimit)

	// Insignificant interior whitespace still consumes the raw byte budget.
	require.ErrorIs(t, json.Unmarshal(append([]byte("{ "), raw[1:]...), &decoded), action.ErrLimit)
	// A shorter input is invalid if the canonical encoding exceeds the budget.
	short := strings.Replace(affectedFrameJSON, `"pod"`, `"`+frame.Resources[0].ID+`"`, 1)
	require.Less(t, len(short), action.MaxAffectedFrameBytes)
	require.ErrorIs(t, json.Unmarshal([]byte(short), &decoded), action.ErrLimit)
}

func TestAffectedFrameResourceLimit(t *testing.T) {
	frame := affectedTestFrame()
	base := frame.Resources[0]
	base.Scope = []action.AffectedScope{}
	frame.Resources = make([]action.AffectedResource, action.MaxAffectedResources)
	for i := range frame.Resources {
		frame.Resources[i] = base
		frame.Resources[i].ID = strconv.Itoa(i)
	}
	raw, err := json.Marshal(frame)
	require.NoError(t, err)
	var decoded action.AffectedFrame
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, frame, decoded)

	frame.Resources = append(frame.Resources, base)
	type plainFrame action.AffectedFrame
	raw, err = json.Marshal(plainFrame(frame))
	require.NoError(t, err)
	require.ErrorIs(t, json.Unmarshal(raw, &decoded), action.ErrLimit)
	var seq action.AffectedSequence
	require.ErrorIs(t, seq.Accept(&frame), action.ErrLimit)
}

func TestAffectedFrameRejectsExcessBeforeDecodingContents(t *testing.T) {
	var resourceList strings.Builder
	for i := range action.MaxAffectedResources {
		resourceList.WriteString(strings.Replace(affectedResourceJSON, `"pod"`, strconv.Quote(strconv.Itoa(i)), 1))
		resourceList.WriteByte(',')
	}
	// The next element has the wrong shape. Count it without decoding it.
	invalidList := strings.Repeat(`[`, 8) + `0` + strings.Repeat(`]`, 8)
	resources := strings.Replace(affectedFrameJSON, affectedResourceJSON, resourceList.String()+invalidList, 1)

	// This scope value fits the raw input budget but expands beyond it when
	// encoded. Reject it before inspecting the next malformed entry.
	scopeList := `[{"dimension":"namespace","value":"` +
		strings.Repeat("<", action.MaxAffectedFrameBytes/6) + `"},null]`
	scope := strings.Replace(affectedFrameJSON, `"scope":[]`, `"scope":`+scopeList, 1)

	var decoded action.AffectedFrame
	require.ErrorContains(t, json.Unmarshal([]byte(resources), &decoded), "resource count")
	require.ErrorIs(t, json.Unmarshal([]byte(scope), &decoded), action.ErrLimit)

	// A nested array is not a scope value. Reject its kind without traversing it.
	wrongKind := strings.Replace(affectedFrameJSON, `"scope":[]`,
		`"scope":[{"dimension":"namespace","value":`+invalidList+`}]`, 1)
	err := json.Unmarshal([]byte(wrongKind), &decoded)
	require.Error(t, err)
	require.NotErrorIs(t, err, action.ErrLimit)
}

func TestAffectedFrameScopeUsesByteBudget(t *testing.T) {
	frame := affectedTestFrame()
	scope := make([]action.AffectedScope, action.MaxAffectedResources+1)
	for i := range scope {
		scope[i].Dimension = strconv.Itoa(1000 + i)
	}
	frame.Resources[0].Scope = scope
	raw, err := json.Marshal(frame)
	require.NoError(t, err)
	var decoded action.AffectedFrame
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, frame, decoded)
}

func TestAffectedFrameIdentity(t *testing.T) {
	frame := affectedTestFrame()
	base := frame.Resources[0]
	otherScope, otherType, otherID, otherIncarnation := base, base, base, base
	otherScope.Scope = []action.AffectedScope{{Dimension: "namespace", Value: "elsewhere"}}
	otherType.Type = "jobs"
	otherID.ID = "other"
	otherIncarnation.Incarnation = "new-uid"
	frame.Resources = append(frame.Resources, otherScope, otherType, otherID, otherIncarnation)
	raw, err := json.Marshal(frame)
	require.NoError(t, err)
	var decoded action.AffectedFrame
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, frame.Resources[1], decoded.Resources[1])

	base.Scope = []action.AffectedScope{}
	base.Disposition = action.DispositionUncertain
	frame.Resources = append(frame.Resources, base)
	_, err = json.Marshal(frame)
	require.Error(t, err)
}

func TestAffectedSequence(t *testing.T) {
	var seq action.AffectedSequence
	require.False(t, seq.Complete())
	require.Error(t, seq.Accept(nil))
	require.Error(t, seq.Accept(&action.AffectedFrame{Sequence: 2, Final: true}))
	data := affectedTestFrame()
	require.NoError(t, seq.Accept(&data))
	require.False(t, seq.Complete())
	require.Error(t, seq.Accept(&data))
	require.Error(t, seq.Accept(&action.AffectedFrame{Sequence: 3, Final: true}))
	data.Sequence = 2
	data.Resources[0].Scope = []action.AffectedScope{{Dimension: "zone"}, {Dimension: "namespace"}}
	require.Error(t, seq.Accept(&data))
	data.Resources[0].Scope = nil
	data.Resources[0].Incarnation = "\xff"
	require.Error(t, seq.Accept(&data))
	data.Resources[0].Incarnation = "uid"
	require.NoError(t, seq.Accept(&data))
	require.False(t, seq.Complete())
	require.NoError(t, seq.Accept(&action.AffectedFrame{Sequence: 3, Final: true}))
	require.True(t, seq.Complete())
	data.Sequence = 4
	require.Error(t, seq.Accept(&data))
	require.Error(t, seq.Accept(&action.AffectedFrame{Sequence: 4, Final: true}))
	require.True(t, seq.Complete())

	var empty action.AffectedSequence
	require.NoError(t, empty.Accept(&action.AffectedFrame{Sequence: 1, Final: true}))
	require.True(t, empty.Complete())
}
