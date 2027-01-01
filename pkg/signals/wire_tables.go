package signals

import (
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The tables of the signals wire: for each message of proto/v1/signals/signals.proto and of frame.proto, and of the
// messages of the resource identity that a subject is made of, the fields that it has, and the cap of each list, text
// and nested message. They are written by hand, and a test holds each table to the descriptor of its message, so that
// a field that a message gets and its table lacks fails there. A field's number is its position in its message, from
// one, which every message of the wire keeps and the test checks, and a list or a text that has no cap is a table that
// the test refuses. Every cap is a constant of this package.

const (
	signalsPackage  = "omniview.sdk.signals.v1."
	resourcePackage = "omniview.resource.v2."

	// bitSetBytes is the most bytes that the bit set of a column of MaxRows rows takes.
	bitSetBytes = MaxRows/bitsPerByte + 1
)

func varint(name string) wireField { return wireField{name: name, kind: wireVarint} }

// flag is a bool, which takes a byte in the struct of its message.
func flag(name string) wireField { return wireField{name: name, kind: wireVarint, boolean: true} }

// varints is a list of numbers, enums or bools, packed or not.
func varints(name string, most int) wireField {
	return wireField{name: name, kind: wireVarint, repeated: true, max: most}
}

// enumeration is a varint that is read into an int32.
func enumeration(name string) wireField { return varint(name).enum() }

func double(name string) wireField { return wireField{name: name, kind: wireFixed64} }

func doubles(name string, most int) wireField {
	return wireField{name: name, kind: wireFixed64, repeated: true, max: most}
}

func str(name string, limit int) wireField {
	return wireField{name: name, kind: wireText, limit: limit}
}

func strs(name string, most, limit int) wireField {
	return wireField{name: name, kind: wireText, repeated: true, max: most, limit: limit}
}

func nested(name string, m *wireMessage) wireField {
	return wireField{name: name, kind: wireNested, msg: m}
}

// optional says that the field has presence, as an optional field of a proto3 message does.
func (f wireField) optional() wireField { f.presence = true; return f }

// u32 says that a varint is read into a uint32, and enum that it is read into an int32.
func (f wireField) u32() wireField  { f.fit = fitUint32; return f }
func (f wireField) enum() wireField { f.fit = fitInt32; return f }

func nesteds(name string, m *wireMessage, most int) wireField {
	return wireField{name: name, kind: wireNested, repeated: true, max: most, msg: m}
}

// bounded caps the bytes of a nested message.
func (f wireField) bounded(limit int) wireField { f.limit = limit; return f }

// member makes the field a member of the oneof of its message, which is the only oneof that a message of the wire has.
func (f wireField) member() wireField { f.group = 1; return f }

// pooled counts the list with the other lists of the message that are pooled, which share its cap.
func (f wireField) pooled() wireField { f.pool = 1; return f }

// budgeted adds up the bytes of the texts of the nested message.
func (f wireField) budgeted(bytes int) wireField { f.budget = bytes; return f }

// perElement holds the budget to each element of a list by itself, and not to them together.
func (f wireField) perElement() wireField { f.each = true; return f }

// The bytes that the fields of a generated message take in its struct, which are lower bounds: a bool or a number of
// 64 bits is counted as one byte, and padding is not counted. A test holds the cost of every message to the size of its
// generated type.
const (
	pointerBytes   = 8
	sliceBytes     = 24
	textBytes      = 16
	uint32Bytes    = 4
	boolBytes      = 1
	interfaceBytes = 16
)

// structWidth is the bytes that the field takes in the struct of its message.
func (f *wireField) structWidth() int {
	if f.repeated {
		return sliceBytes
	}
	if f.presence {
		return pointerBytes
	}
	if f.kind == wireText {
		return textBytes
	}
	if f.kind == wireNested {
		return pointerBytes
	}
	if f.kind == wireFixed64 {
		return fixed64Width
	}
	if f.boolean {
		return boolBytes
	}
	if f.fit != fitAny {
		return uint32Bytes
	}
	return fixed64Width
}

// slot is what an element of a list of this message costs beyond the message: the pointer in the list of the decoder's
// struct, and the value in the list of the type that the conversion makes, which holds what the message holds and not
// its header.
func (m *wireMessage) slot() int { return pointerBytes + m.cost - messageHeaderBytes }

// element is the cost of a message that is an element of a list.
func (m *wireMessage) element() int { return m.cost + m.slot() }

// message makes the table of a message, and numbers its fields in the order that they are given.
func message(name string, fields ...wireField) *wireMessage {
	cost := messageHeaderBytes
	oneof := false
	for i := range fields {
		fields[i].num = i + 1
		if fields[i].group != 0 {
			// The members of a oneof share one interface in the struct, and the member that is set is another allocation.
			if !oneof {
				cost += interfaceBytes
			}
			oneof = true
			continue
		}
		cost += fields[i].structWidth()
	}
	return &wireMessage{name: name, fields: fields, cost: cost}
}

// commonTables are the messages that the others are made of: the identity of a subject, and the frame.
type commonTables struct {
	sourceLabel, label, source, evaluatorSource, window, subject, frame *wireMessage
	route, scopeEntry, reference, address, part                         *wireMessage
	subjectEntry, sourceEntry, columns, grid                            *wireMessage
}

// buildCommonTables makes the tables of the frame, which is read leniently wherever it is, and of what is in it.
func buildCommonTables() commonTables {
	// A label of a field and a label of a log source are one message with two sets of caps, so each has its table.
	label := message(signalsPackage+"Label", str("key", MaxLabelKeyBytes), str("value", MaxLabelValueBytes))
	sourceLabel := message(signalsPackage+"Label",
		str("key", MaxSourceLabelKeyBytes), str("value", MaxSourceLabelValueBytes))
	source := message(signalsPackage+"Source",
		str("plugin_id", MaxIDBytes), str("connection_id", MaxIDBytes), str("provider_id", MaxIDBytes),
		str("datasource_uid", MaxIDBytes), str("datasource_kind", MaxIDBytes), flag("native"))
	// An evaluator's datasource is named by a query, so its cap is that of the query.
	evaluatorSource := message(signalsPackage+"Source",
		str("plugin_id", MaxIDBytes), str("connection_id", MaxIDBytes), str("provider_id", MaxIDBytes),
		str("datasource_uid", MaxDatasourceIDBytes), str("datasource_kind", MaxIDBytes), flag("native"))
	window := message(signalsPackage+"Window", varint("from"), varint("to"), varint("step"))
	part := message(signalsPackage+"Part",
		str("kind", resourcev2.MaxPartTextBytes), str("name", resourcev2.MaxPartTextBytes))
	route := message(resourcePackage+"AccessRoute", str("connection", MaxSubjectEntryBytes))
	scopeEntry := message(resourcePackage+"ScopeEntry",
		str("dimension", MaxSubjectEntryBytes), str("value", MaxSubjectEntryBytes))
	address := message(resourcePackage+"ResourceAddress",
		str("provider", MaxSubjectEntryBytes), str("authority", MaxSubjectEntryBytes), str("type", MaxSubjectEntryBytes),
		nesteds("scope", scopeEntry, MaxSubjectScope), str("id", MaxSubjectEntryBytes))
	reference := message(resourcePackage+"ResourceReference",
		nested("address", address), str("incarnation", MaxSubjectEntryBytes).optional())
	subject := message(signalsPackage+"Subject",
		nested("route", route), nested("reference", reference), nested("part", part))
	subjectEntry := message(signalsPackage+"SubjectEntry",
		varint("n").u32(), str("plugin_id", MaxIDBytes),
		nested("subject", subject).bounded(maxSubjectWireBytes).budgeted(MaxSubjectEntryBytes),
		str("address_key", maxAddressKeyWireBytes))
	sourceEntry := message(signalsPackage+"SourceEntry",
		varint("n").u32(), str("id", MaxSourceIDBytes), varint("subject").u32(),
		nesteds("labels", sourceLabel, MaxLabels), flag("times_are_source"))
	grid := message(signalsPackage+"Grid", varint("from"), varint("step"))
	columns := message(signalsPackage+"Field",
		str("name", MaxNameBytes), str("display", MaxDisplayBytes), enumeration("type"), str("unit", MaxNameBytes),
		nesteds("labels", label, MaxLabels), str("valid", bitSetBytes), varints("times", MaxRows),
		nested("grid", grid), doubles("numbers", MaxRows), varints("ints", MaxRows),
		str("blob", MaxResponseBytes), varints("offsets", MaxRows+1).u32(), str("bits", bitSetBytes),
		varints("codes", MaxRows).u32(), varints("refs", MaxRows).u32())
	frame := message(signalsPackage+"Frame",
		enumeration("kind"), varint("version_major").u32(), varint("version_minor").u32(), nested("source", source),
		nesteds("subjects", subjectEntry, MaxTableEntries), nesteds("sources", sourceEntry, MaxTableEntries),
		nested("window", window), varint("observed_at").optional(), enumeration("status"),
		str("message", MaxMessageBytes), enumeration("identity_scope"),
		varints("truncated_causes", len(Causes())).enum(), varint("seq").optional(),
		varint("rows").u32(), nesteds("fields", columns, maxFields))
	return commonTables{
		sourceLabel: sourceLabel, label: label, source: source, evaluatorSource: evaluatorSource,
		window: window, subject: subject, frame: frame,
		route: route, scopeEntry: scopeEntry, reference: reference, address: address, part: part,
		subjectEntry: subjectEntry, sourceEntry: sourceEntry, columns: columns, grid: grid,
	}
}

// providerTables are the messages of Describe and Query.
type providerTables struct {
	describe, catalog, query, response, querySubject, recipe, read, filter, selection *wireMessage
}

func buildProviderTables(c commonTables) providerTables {
	target := message(signalsPackage+"Target", str("provider", MaxNameBytes), str("type", MaxNameBytes))
	applies := message(signalsPackage+"Applies", flag("connection"), nesteds("targets", target, MaxTargets))
	param := message(signalsPackage+"RecipeParam", str("name", MaxNameBytes), str("value", MaxLabelValueBytes))
	recipe := message(signalsPackage+"Recipe",
		str("id", MaxNameBytes), str("evaluator", MaxIDBytes), str("expression", MaxRecipeExpressionBytes),
		nesteds("params", param, MaxRecipeParams), str("unit", MaxNameBytes))
	descriptor := message(signalsPackage+"SignalDescriptor",
		str("id", MaxNameBytes), enumeration("kind"), str("unit", MaxNameBytes), str("display", MaxDisplayBytes),
		nested("applies", applies), nested("source", c.source), varint("min_interval_ns"), flag("range_reuse"),
		flag("range_to_current"), flag("stream"), nested("recipe", recipe),
		nesteds("dimensions", message(signalsPackage+"SignalDimension",
			str("key", MaxSourceLabelKeyBytes), str("label", MaxDisplayBytes)), MaxFacets),
		nesteds("options", message(signalsPackage+"SignalLogOption",
			enumeration("kind"), str("label", MaxDisplayBytes)), len(LogOptionKinds())),
		flag("selects_rows"))
	evaluator := message(signalsPackage+"Evaluator",
		str("name", MaxIDBytes), nested("source", c.evaluatorSource), flag("range_reuse"), flag("range_to_current"))
	querySubject := message(signalsPackage+"QuerySubject",
		str("plugin_id", MaxIDBytes),
		nested("subject", c.subject).bounded(maxSubjectWireBytes).budgeted(MaxSubjectEntryBytes))
	current := message(signalsPackage+"CurrentRead", varint("at"), varint("max_sample_age_ns"))
	filter := message(signalsPackage+"DimensionFilter",
		str("key", MaxSourceLabelKeyBytes), strs("values", MaxFilterValues, MaxSourceLabelValueBytes), flag("not"))
	rule := message(signalsPackage+"SourceRule",
		flag("defaults_only"), str("text", MaxSelectionTextBytes), nesteds("where", filter, MaxRuleFilters))
	selection := message(signalsPackage+"Selection",
		nesteds("rules", rule, MaxSelectionRules), strs("include", MaxSelectionRefs, MaxSourceIDBytes).pooled(),
		strs("exclude", MaxSelectionRefs, MaxSourceIDBytes).pooled(), varint("limit"))
	rows := message(signalsPackage+"RowsRead",
		varint("since"), varint("until"), varint("limit"), str("cursor", MaxCursorBytes), enumeration("order"),
		nested("selection", selection).budgeted(MaxSelectionBytes))
	read := message(signalsPackage+"ReadWindow",
		nested("current", current).member(), nested("range", c.window).member(), nested("rows", rows).member())
	return providerTables{
		describe: message(signalsPackage+"DescribeRequest", str("connection", MaxIDBytes)),
		catalog: message(signalsPackage+"Catalog",
			nesteds("descriptors", descriptor, MaxDescriptors), str("epoch", MaxNameBytes), flag("configure"),
			nesteds("evaluators", evaluator, MaxDatasources)),
		query: message(signalsPackage+"QueryRequest",
			str("connection", MaxIDBytes), nesteds("subjects", querySubject, MaxSubjects),
			strs("signals", MaxSignals, MaxNameBytes), nested("window", read),
			nesteds("recipes", recipe, MaxRecipes).budgeted(MaxRecipesBytes), varint("deadline_ns"),
			str("datasource", MaxDatasourceIDBytes)),
		response: message(signalsPackage+"QueryResponse",
			nesteds("frames", c.frame, MaxResponseFrames), str("next_cursor", MaxCursorBytes)),
		querySubject: querySubject, recipe: recipe, read: read, filter: filter, selection: selection,
	}
}

// sessionTables are the messages of a session's selection, catalog and reports.
type sessionTables struct {
	openRequest, selectionResult, sourcesRequest, facetValuesRequest *wireMessage
	sourcePage, facetValuePage, event, failure                       *wireMessage
}

func buildSessionTables(c commonTables, p providerTables) sessionTables {
	info := message(signalsPackage+"SourceInfo",
		str("id", MaxSourceIDBytes), str("kind", MaxSourceKindBytes), str("label", MaxSourceLabelBytes),
		nesteds("labels", c.sourceLabel, MaxLabels), flag("default"), enumeration("state"),
		enumeration("waiting_reason"),
		str("failure_code", MaxNameBytes), str("failure_message", MaxMessageBytes),
		str("ended_message", MaxMessageBytes), flag("selected"), flag("pinned"))
	summary := message(signalsPackage+"Summary",
		varint("total").optional(), varint("selected").optional(), varint("waiting").optional(),
		varint("pending").optional(), varint("failed").optional(),
		varint("streaming"), str("failure_class", MaxNameBytes), varint("limit"), varint("ceiling"),
		varint("revision"), flag("catalog_stopped"), varint("dropped").optional())
	facetValue := message(signalsPackage+"FacetValue",
		str("value", MaxSourceLabelValueBytes), varint("count").optional())
	facet := message(signalsPackage+"Facet",
		str("key", MaxSourceLabelKeyBytes), nesteds("values", facetValue, MaxFacetValues), flag("more"))
	retirement := message(signalsPackage+"Retirement",
		varints("subjects", MaxTableEntries).u32(), varints("sources", MaxTableEntries).u32())
	return sessionTables{
		openRequest: message(signalsPackage+"OpenRequest",
			str("connection", MaxIDBytes), nested("origin", p.querySubject), strs("signals", maxOpenSignals, MaxNameBytes),
			nested("selection", p.selection).budgeted(MaxSelectionBytes), varint("since"), varint("tail"),
			flag("follow"), flag("previous")),
		selectionResult: message(signalsPackage+"SelectionResult", varint("revision"), varint("limit")),
		sourcesRequest: message(signalsPackage+"SourcesRequest",
			str("text", MaxSelectionTextBytes), nesteds("where", p.filter, MaxRuleFilters),
			varints("states", len(SourceStates())).enum(), str("cursor", MaxPageCursorBytes), varint("limit")),
		facetValuesRequest: message(signalsPackage+"FacetValuesRequest",
			str("key", MaxSourceLabelKeyBytes), str("text", MaxSelectionTextBytes),
			str("cursor", MaxPageCursorBytes), varint("limit")),
		sourcePage: message(signalsPackage+"SourcePage",
			nesteds("sources", info, MaxPageSize), str("next", MaxPageCursorBytes), varint("revision"),
			varint("total").optional(), varint("matching").optional(), nesteds("facets", facet, MaxFacets)),
		facetValuePage: message(signalsPackage+"FacetValuePage",
			nesteds("values", facetValue, MaxPageSize), str("next", MaxPageCursorBytes)),
		event: message(signalsPackage+"SessionEvent",
			enumeration("kind"), nested("source", info), str("source_id", MaxSourceIDBytes),
			nested("summary", summary), enumeration("cause"), str("message", MaxMessageBytes),
			nested("retired", retirement)),
		failure: message(signalsPackage+"Failure", enumeration("code")),
	}
}

// buildStreamTables makes the two messages of the stream, which the transport reads.
func buildStreamTables(c commonTables, p providerTables, s sessionTables) (*wireMessage, *wireMessage) {
	update := message(signalsPackage+"UpdateInput",
		varint("call"), nested("selection", p.selection).budgeted(MaxSelectionBytes))
	listSources := message(signalsPackage+"ListSourcesInput", varint("call"), nested("request", s.sourcesRequest))
	listFacets := message(signalsPackage+"ListFacetValuesInput",
		varint("call"), nested("request", s.facetValuesRequest))
	input := message(signalsPackage+"OpenInput",
		varint("session"), nested("open", s.openRequest).member(),
		nested("ack", message(signalsPackage+"Ack", varint("seq"))).member(),
		nested("update", update).member(), nested("list_sources", listSources).member(),
		nested("list_facet_values", listFacets).member(),
		nested("close", message(signalsPackage+"Close")).member())

	applied := message(signalsPackage+"UpdateOutput",
		varint("call"), nested("applied", s.selectionResult).member(), nested("failed", s.failure).member())
	sources := message(signalsPackage+"ListSourcesOutput",
		varint("call"), nested("page", s.sourcePage).member(), nested("failed", s.failure).member())
	facets := message(signalsPackage+"ListFacetValuesOutput",
		varint("call"), nested("page", s.facetValuePage).member(), nested("failed", s.failure).member())
	output := message(signalsPackage+"OpenOutput",
		varint("session"), nested("opened", message(signalsPackage+"Opened")).member(),
		nested("refused", s.failure).member(), nested("frame", c.frame).member(), nested("event", s.event).member(),
		nested("update", applied).member(), nested("list_sources", sources).member(),
		nested("list_facet_values", facets).member())
	return input, output
}

// readHeadroom is how many times the count that is sent of them the types of a form, the values that a test offers,
// the points of a sample and the read kinds of found sources may be in a message that is read, so that a later version
// that raises one of those counts is not refused: the reader cuts the list, or leaves the sample out. Found sources are
// sent up to as many times the count that a host shows (MaxFoundSourcesSent), which every release reads.
const readHeadroom = 4

// buildConfigureTables makes the request and the response of Configure.
func buildConfigureTables(c commonTables, p providerTables) (*wireMessage, *wireMessage) {
	value := message(signalsPackage+"SettingValue",
		str("name", MaxSettingNameBytes), str("value", MaxSettingValueBytes))
	datasource := message(signalsPackage+"Datasource",
		str("id", MaxDatasourceIDBytes), str("name", MaxDisplayBytes), nesteds("values", value, MaxSettingFields),
		str("credential_slot", MaxNameBytes), str("type", MaxSettingNameBytes))
	discover := message(signalsPackage+"DiscoverRequest",
		str("datasource", MaxDatasourceIDBytes), str("metric", MaxMetricNameBytes), str("label", MaxLabelKeyBytes),
		nesteds("matchers", c.label, MaxDiscoveryMatchers), varint("from"), varint("to"), varint("limit"))
	preview := message(signalsPackage+"PreviewRequest",
		str("datasource", MaxDatasourceIDBytes), nested("recipe", p.recipe), nested("subject", p.querySubject),
		nested("window", p.read))
	request := message(signalsPackage+"ConfigureRequest",
		str("connection", MaxIDBytes), varint("deadline_ns"),
		nested("settings", message(signalsPackage+"ReadSettings")).member(),
		nested("list", message(signalsPackage+"ListDatasources")).member(),
		nested("save", datasource).budgeted(MaxDatasourceBytes).member(),
		nested("delete", message(signalsPackage+"DeleteDatasource", str("id", MaxDatasourceIDBytes))).member(),
		nested("test", datasource).budgeted(MaxDatasourceBytes).member(),
		nested("discover", discover).member(), nested("preview", preview).member())

	field := message(signalsPackage+"SettingField",
		str("name", MaxSettingNameBytes), str("display", MaxDisplayBytes), str("help", MaxSettingHelpBytes),
		enumeration("type"), flag("required"), strs("choices", MaxSettingChoices, MaxSettingChoiceBytes))
	slot := message(signalsPackage+"CredentialSlot",
		str("name", MaxNameBytes), strs("origins", MaxSlotOrigins, MaxOriginBytes))
	sourceField := message(signalsPackage+"SourceField",
		str("name", MaxSettingNameBytes), flag("required"), str("help", MaxSettingHelpBytes),
		str("example", MaxSettingHelpBytes))
	sourceType := message(signalsPackage+"SourceType",
		str("id", MaxSettingNameBytes), str("name", MaxDisplayBytes), str("description", MaxSettingHelpBytes),
		str("icon", MaxIconBytes), varints("kinds", MaxSourceTypeKinds).enum(),
		nesteds("fields", sourceField, MaxSettingFields), flag("tries_sign_in"),
		strs("credential_slots", MaxCredentialSlots, MaxNameBytes), flag("sign_in_required"))
	form := message(signalsPackage+"SettingsForm",
		nesteds("fields", field, MaxSettingFields), nesteds("credential_slots", slot, MaxCredentialSlots),
		nesteds("types", sourceType, readHeadroom*MaxSourceTypes))
	list := message(signalsPackage+"DatasourceList",
		nesteds("datasources", datasource, MaxDatasources).budgeted(MaxDatasourceBytes).perElement())
	// A preview is a response of a query with a cap of its own on the frames.
	previewed := message(signalsPackage+"QueryResponse",
		nesteds("frames", c.frame, MaxPreviewFrames), str("next_cursor", MaxCursorBytes))
	issue := message(signalsPackage+"SettingIssue", str("field", MaxSettingNameBytes), enumeration("code"))
	check := message(signalsPackage+"TestCheck",
		enumeration("step"), enumeration("result"), varint("milliseconds"), enumeration("reason"))
	point := message(signalsPackage+"SamplePoint", varint("time"), double("value"))
	sample := message(signalsPackage+"TestSample",
		str("name", MaxDisplayBytes), str("unit", MaxNameBytes), double("value"),
		nesteds("points", point, readHeadroom*MaxSamplePoints))
	test := message(signalsPackage+"TestResult", flag("ok"), nesteds("issues", issue, MaxSettingFields),
		nesteds("checks", check, MaxTestChecks), nested("sample", sample),
		nested("choices", message(signalsPackage+"TestChoices",
			str("field", MaxSettingNameBytes),
			nesteds("choices", message(signalsPackage+"TestChoice",
				str("value", MaxSettingChoiceBytes), str("name", MaxDisplayBytes)), readHeadroom*MaxTestChoices),
			flag("more"))))
	discovered := message(signalsPackage+"DiscoverResult",
		strs("values", MaxDiscoveryValues, MaxLabelValueBytes), flag("truncated"))
	response := message(signalsPackage+"ConfigureResponse",
		nested("settings", form).member(), nested("list", list).budgeted(MaxDatasourceListBytes).member(),
		nested("saved", datasource).budgeted(MaxDatasourceBytes).member(),
		nested("deleted", message(signalsPackage+"Deleted")).member(), nested("test", test).member(),
		nested("discover", discovered).member(), nested("preview", previewed).member(),
		varint("dropped_values").u32())
	return request, response
}

// wireShape is the messages that the cost of a response is counted from, which Validate counts as admission does.
type wireShape struct {
	common   commonTables
	response *wireMessage
}

// buildWireTables makes the messages that are read on their own, by their full names, and the shape that a response is
// counted by. What the host sends is read strictly and what a plugin sends leniently, and a catalog has a budget for
// its
// texts, which Catalog.Size counts.
func buildWireTables() (map[string]wireRoot, wireShape) {
	c := buildCommonTables()
	p := buildProviderTables(c)
	s := buildSessionTables(c, p)
	input, output := buildStreamTables(c, p, s)
	configure, configured := buildConfigureTables(c, p)
	find := message(signalsPackage+"FindSourcesRequest", str("connection", MaxIDBytes), varint("deadline_ns"))
	found := message(signalsPackage+"FindSourcesResponse",
		nesteds("sources", message(signalsPackage+"FoundSource",
			str("type", MaxSettingNameBytes), str("name", MaxDisplayBytes), str("where", MaxFoundWhereBytes),
			// A host drops a fact that is over its cap and keeps the source, so a fact of any length is read: the cap of
			// the message bounds it.
			str("address", MaxSettingValueBytes), str("id", MaxWireMessageBytes), enumeration("reach"),
			str("object_kind", MaxWireMessageBytes)), MaxFoundSourcesSent),
		flag("more"), strs("read_kinds", readHeadroom*MaxFoundKinds, MaxSettingNameBytes))
	return map[string]wireRoot{
		signalsPackage + "FindSourcesRequest":  {msg: find, strict: true},
		signalsPackage + "FindSourcesResponse": {msg: found},
		signalsPackage + "ConfigureRequest":    {msg: configure, strict: true},
		signalsPackage + "ConfigureResponse":   {msg: configured},
		signalsPackage + "DescribeRequest":     {msg: p.describe, strict: true},
		signalsPackage + "QueryRequest":        {msg: p.query, strict: true},
		signalsPackage + "OpenInput":           {msg: input, strict: true},
		signalsPackage + "Catalog":             {msg: p.catalog, budget: MaxCatalogBytes},
		signalsPackage + "QueryResponse":       {msg: p.response},
		signalsPackage + "OpenOutput":          {msg: output},
		signalsPackage + "Frame":               {msg: c.frame},
	}, wireShape{common: c, response: p.response}
}

// wireRoots and wireShapes are the tables, built once.
//
//nolint:gochecknoglobals // Immutable tables, built once rather than for every message that is admitted.
var wireRoots, wireShapes = buildWireTables()

// wireMessages returns every message that a root reaches, once each.
func wireMessages() []*wireMessage {
	var out []*wireMessage
	seen := make(map[*wireMessage]bool)
	var walk func(m *wireMessage)
	walk = func(m *wireMessage) {
		if seen[m] {
			return
		}
		seen[m] = true
		out = append(out, m)
		for i := range m.fields {
			if m.fields[i].msg != nil {
				walk(m.fields[i].msg)
			}
		}
	}
	for _, root := range wireRoots {
		walk(root.msg)
	}
	return out
}
