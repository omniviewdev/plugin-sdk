package eval

import (
	"encoding/json"
	"strconv"
	"time"

	"cel.dev/cel-go/common/types"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The object types of the values of the bindings, which only the checker knows: at run time they are plain maps.
const (
	relatedNodeType    = "omniview.check.RelatedNode"
	historyChangeType  = "omniview.check.HistoryChange"
	historyVersionType = "omniview.check.HistoryVersion"
	metricValueType    = "omniview.check.MetricValue"
	eventValueType     = "omniview.check.EventValue"
	findingValueType   = "omniview.check.FindingValue"
)

// The kinds of a resource value and the names of members that are written more than once.
const (
	kindList       = "list"
	kindMap        = "map"
	kindDouble     = "double"
	memberValue    = "value"
	memberSeverity = "severity"
)

// bindingStructs returns the members of the object types of the bindings, with their CEL types.
func bindingStructs() map[string]map[string]*types.Type {
	text, at, dyn := types.StringType, types.TimestampType, types.DynType
	return map[string]map[string]*types.Type{
		relatedNodeType: {
			"type": text, "name": text, "relation": text, "direction": text,
			factsField: types.NewMapType(text, dyn),
		},
		historyChangeType:  {"at": at, "before": dyn, "after": dyn},
		historyVersionType: {"at": at, memberValue: dyn},
		metricValueType:    {memberValue: types.DoubleType, "at": at, "unit": text},
		eventValueType:     {"at": at, "reason": text, memberSeverity: text, "message": text, "count": types.IntType},
		findingValueType:   {"fingerprint": text, "check": text, "class": text, memberSeverity: text, "part": text},
	}
}

// bindingType is the type of the variable of a binding for the checker.
func bindingType(declaration check.Binding) *types.Type {
	list := func(element string) *types.Type { return types.NewListType(types.NewObjectType(element)) }
	switch {
	case declaration.Related != nil:
		return list(relatedNodeType)
	case declaration.History != nil:
		switch declaration.History.Kind {
		case check.HistoryChanges:
			return list(historyChangeType)
		case check.HistoryVersions:
			return list(historyVersionType)
		case check.HistoryCount:
		}
		return types.IntType
	case declaration.Metric != nil:
		return types.NewObjectType(metricValueType)
	case declaration.Events != nil:
		return list(eventValueType)
	case declaration.Findings != nil:
		return list(findingValueType)
	}
	return types.DynType
}

// The values are built as resource values, so that the rule of the protocol (resourcev2.ValidateValue) holds
// them to their limits. A count that the pack or this package caps is asked before anything is built from it.

func overBudget() failure { return failure{reason: check.ReasonOverBudget, detail: ""} }

func invalidBinding() failure { return failure{reason: check.ReasonInvalid, detail: ""} }

func missingBinding() failure { return failure{reason: check.ReasonMissing, detail: ""} }

// refusedValue is the failure of a refusal of package resourcev2.
func refusedValue(err error) failure {
	if resourcev2.ErrorCode(err) == "RESOURCE_LIMIT" {
		return overBudget()
	}
	return invalidBinding()
}

func textValue(s string) resourcev2.Value { return resourcev2.Value{Kind: "string", String: s} }

func intValue(n int) resourcev2.Value { return resourcev2.Value{Kind: "int64", Int: strconv.Itoa(n)} }

func timeValue(t time.Time) resourcev2.Value {
	return resourcev2.Value{Kind: "timestamp", Timestamp: t.UTC().Format(time.RFC3339Nano)}
}

func mapValue(members map[string]resourcev2.Value) resourcev2.Value {
	return resourcev2.Value{Kind: kindMap, Map: members}
}

// listValue builds a list of the items, which the caller has capped.
func listValue[T any](items []T, convert func(*T) (resourcev2.Value, failure)) (resourcev2.Value, failure) {
	out := make([]resourcev2.Value, len(items))
	for i := range items {
		value, fail := convert(&items[i])
		if fail.failed() {
			return resourcev2.Value{}, fail
		}
		out[i] = value
	}
	return resourcev2.Value{Kind: kindList, List: out}, noFailure()
}

// convertBinding returns the value that a reader gave for a binding, in the shape of its kind.
func convertBinding(declaration check.Binding, given *BindingValue) (resourcev2.Value, failure) {
	switch {
	case declaration.Related != nil:
		return relatedValue(declaration.Related, given.Related)
	case declaration.History != nil:
		return historyValue(declaration.History.Kind, given)
	case declaration.Metric != nil:
		if given.Metric == nil {
			return resourcev2.Value{}, missingBinding()
		}
		m := given.Metric
		return mapValue(map[string]resourcev2.Value{
			memberValue: {Kind: kindDouble, Double: m.Value}, "at": timeValue(m.At), "unit": textValue(m.Unit),
		}), noFailure()
	case declaration.Events != nil:
		if len(given.Events) > MaxEvents {
			return resourcev2.Value{}, overBudget()
		}
		return listValue(given.Events, eventValue)
	case declaration.Findings != nil:
		// A finding is a map and its five members.
		if len(given.Findings) > resourcev2.MaxValueNodes/6 {
			return resourcev2.Value{}, overBudget()
		}
		return listValue(given.Findings, findingValue)
	}
	return detectorValue(given.Detector)
}

func relatedValue(declared *check.Related, nodes []check.RelatedNode) (resourcev2.Value, failure) {
	limit := declared.Max
	if limit == 0 {
		limit = check.MaxRelatedNodes
	}
	if len(nodes) > limit {
		return resourcev2.Value{}, overBudget()
	}
	// The members of the facts have no cap of their own, so they are counted before they are built.
	left := resourcev2.MaxValueNodes
	for i := range nodes {
		left -= len(nodes[i].Facts)
		for _, fact := range nodes[i].Facts {
			left -= len(fact.Strings) + len(fact.StringMap)
		}
		if left < 0 {
			return resourcev2.Value{}, overBudget()
		}
	}
	return listValue(nodes, func(n *check.RelatedNode) (resourcev2.Value, failure) {
		facts := make(map[string]resourcev2.Value, len(n.Facts))
		for name, fact := range n.Facts {
			// A value that has no kind, or two, is not a fact.
			if value, ok := factAsValue(fact); ok {
				facts[name] = value
			}
		}
		return mapValue(map[string]resourcev2.Value{
			"type": textValue(n.Type), "name": textValue(n.Name), "relation": textValue(n.Relation),
			"direction": textValue(string(n.Direction)), factsField: mapValue(facts),
		}), noFailure()
	})
}

func factAsValue(fact resourcev2.FactValue) (resourcev2.Value, bool) {
	switch fact.Kind() {
	case resourcev2.FactKindString:
		return textValue(*fact.String), true
	case resourcev2.FactKindStrings:
		out := make([]resourcev2.Value, len(fact.Strings))
		for i, s := range fact.Strings {
			out[i] = textValue(s)
		}
		return resourcev2.Value{Kind: kindList, List: out}, true
	case resourcev2.FactKindStringMap:
		out := make(map[string]resourcev2.Value, len(fact.StringMap))
		for k, s := range fact.StringMap {
			out[k] = textValue(s)
		}
		return mapValue(out), true
	case resourcev2.FactKindBool:
		return resourcev2.Value{Kind: "bool", Bool: *fact.Bool}, true
	case resourcev2.FactKindNumber:
		return resourcev2.Value{Kind: kindDouble, Double: *fact.Number}, true
	}
	return resourcev2.Value{}, false
}

func historyValue(kind check.HistoryKind, given *BindingValue) (resourcev2.Value, failure) {
	switch kind {
	case check.HistoryCount:
		switch {
		case given.Count < 0:
			return resourcev2.Value{}, invalidBinding()
		case given.Count > MaxHistoryItems:
			return resourcev2.Value{}, overBudget()
		}
		return intValue(given.Count), noFailure()
	case check.HistoryChanges:
		if len(given.Changes) > MaxHistoryItems {
			return resourcev2.Value{}, overBudget()
		}
		size := 0
		for i := range given.Changes {
			size += len(given.Changes[i].Before) + len(given.Changes[i].After)
		}
		if size > resourcev2.MaxDocumentBytes {
			return resourcev2.Value{}, overBudget()
		}
		return listValue(given.Changes, changeValue)
	case check.HistoryVersions:
	}
	if len(given.Versions) > MaxHistoryItems {
		return resourcev2.Value{}, overBudget()
	}
	size := 0
	for i := range given.Versions {
		size += len(given.Versions[i].Value)
	}
	if size > resourcev2.MaxDocumentBytes {
		return resourcev2.Value{}, overBudget()
	}
	return listValue(given.Versions, versionValue)
}

// jsonValue reads one JSON value of a history, null when the field was absent.
func jsonValue(raw json.RawMessage) (resourcev2.Value, failure) {
	if len(raw) == 0 {
		return resourcev2.Value{Kind: "null"}, noFailure()
	}
	// The reader of package resourcev2 takes an object at the root.
	wrapped := make([]byte, 0, len(raw)+len(`{"v":}`))
	wrapped = append(append(append(wrapped, `{"v":`...), raw...), '}')
	object, err := resourcev2.JSONToValue(wrapped)
	if err != nil {
		return resourcev2.Value{}, refusedValue(err)
	}
	value, ok := object.Map["v"]
	if !ok || len(object.Map) != 1 {
		return resourcev2.Value{}, invalidBinding()
	}
	return value, noFailure()
}

func changeValue(c *check.HistoryChange) (resourcev2.Value, failure) {
	before, fail := jsonValue(c.Before)
	if fail.failed() {
		return resourcev2.Value{}, fail
	}
	after, fail := jsonValue(c.After)
	if fail.failed() {
		return resourcev2.Value{}, fail
	}
	return mapValue(map[string]resourcev2.Value{"at": timeValue(c.At), "before": before, "after": after}),
		noFailure()
}

func versionValue(v *check.HistoryVersion) (resourcev2.Value, failure) {
	value, fail := jsonValue(v.Value)
	if fail.failed() {
		return resourcev2.Value{}, fail
	}
	return mapValue(map[string]resourcev2.Value{"at": timeValue(v.At), memberValue: value}), noFailure()
}

func eventValue(e *check.EventValue) (resourcev2.Value, failure) {
	return mapValue(map[string]resourcev2.Value{
		"at": timeValue(e.At), "reason": textValue(e.Reason), memberSeverity: textValue(string(e.Severity)),
		"message": textValue(e.Message), "count": intValue(e.Count),
	}), noFailure()
}

func findingValue(f *check.FindingValue) (resourcev2.Value, failure) {
	return mapValue(map[string]resourcev2.Value{
		"fingerprint": textValue(f.Fingerprint), "check": textValue(f.Check), "class": textValue(f.Class),
		memberSeverity: textValue(string(f.Severity)), "part": textValue(f.Part),
	}), noFailure()
}

// detectorValue admits a bool, a number, a string or a map of these.
func detectorValue(given *resourcev2.Value) (resourcev2.Value, failure) {
	scalar := func(kind string) bool {
		switch kind {
		case "bool", "int64", "uint64", kindDouble, "string":
			return true
		}
		return false
	}
	switch {
	case given == nil:
		return resourcev2.Value{}, missingBinding()
	case len(given.Map) > resourcev2.MaxValueNodes:
		return resourcev2.Value{}, overBudget()
	case given.Kind == kindMap:
		for _, member := range given.Map {
			if !scalar(member.Kind) {
				return resourcev2.Value{}, invalidBinding()
			}
		}
	case !scalar(given.Kind):
		return resourcev2.Value{}, invalidBinding()
	}
	return *given, noFailure()
}
