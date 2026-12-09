package resourcev2

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func opsDescriptor(mutate func(*ActionDescriptor)) ActionDescriptor {
	d := ActionDescriptor{ID: "restart", Scope: ActionScopeInstance, Streaming: true}
	if mutate != nil {
		mutate(&d)
	}
	return d
}

func opsAvailability(mutate func(*ActionAvailability)) *ActionAvailability {
	a := &ActionAvailability{
		Representation: "document",
		When:           []ActionCondition{{Field: []string{"spec", "paused"}, Op: "equals", Value: &Value{Kind: "bool", Bool: true}}},
		Reason:         "Not paused.",
	}
	if mutate != nil {
		mutate(a)
	}
	return a
}

func TestActionDescriptorMemberBounds(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	keys := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "k"
		}
		return out
	}
	conditions := func(n int) []ActionCondition {
		out := make([]ActionCondition, n)
		for i := range out {
			out[i] = ActionCondition{Field: []string{"a"}, Op: "present"}
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		mutate func(*ActionDescriptor)
		want   string
	}{
		{"scope instance", func(d *ActionDescriptor) { d.Scope = ActionScopeInstance }, ""},
		{"scope type", func(d *ActionDescriptor) { d.Scope = ActionScopeType }, ""},
		{"scope connection", func(d *ActionDescriptor) { d.Scope = ActionScopeConnection }, ""},
		{"scope plugin", func(d *ActionDescriptor) { d.Scope = ActionScopePlugin }, ""},
		{"scope unknown", func(d *ActionDescriptor) { d.Scope = "global" }, "INVALID_REQUEST"},
		{"scope empty", func(d *ActionDescriptor) { d.Scope = "" }, "INVALID_REQUEST"},
		{"hidden", func(d *ActionDescriptor) { d.Hidden = true }, ""},
		{"group ok", func(d *ActionDescriptor) { d.Group = "rollout-2" }, ""},
		{"group 64", func(d *ActionDescriptor) { d.Group = long(64) }, ""},
		{"group 65", func(d *ActionDescriptor) { d.Group = long(65) }, "INVALID_REQUEST"},
		{"group upper", func(d *ActionDescriptor) { d.Group = "Rollout" }, "INVALID_REQUEST"},
		{"group underscore", func(d *ActionDescriptor) { d.Group = "roll_out" }, "INVALID_REQUEST"},
		{"group space", func(d *ActionDescriptor) { d.Group = "roll out" }, "INVALID_REQUEST"},
		{"order negative", func(d *ActionDescriptor) { d.Order = -3 }, ""},
		{"confirmation minimal", func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Title: "t", Label: "l"}
		}, ""},
		{"confirmation maximal", func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Title: long(120), Message: long(1024), Label: long(40)}
		}, ""},
		{"confirmation title empty", func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Label: "l"}
		}, "INVALID_REQUEST"},
		{"confirmation title 121", func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Title: long(121), Label: "l"}
		}, "INVALID_REQUEST"},
		{"confirmation message 1025", func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Title: "t", Message: long(1025), Label: "l"}
		}, "INVALID_REQUEST"},
		{"confirmation label empty", func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Title: "t"}
		}, "INVALID_REQUEST"},
		{"confirmation label 41", func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Title: "t", Label: long(41)}
		}, "INVALID_REQUEST"},
		{"confirmation bytes not runes", func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Title: strings.Repeat("é", 61), Label: "l"}
		}, "INVALID_REQUEST"},
		{"availability", func(d *ActionDescriptor) { d.Availability = opsAvailability(nil) }, ""},
		{"availability on type scope", func(d *ActionDescriptor) {
			d.Scope = ActionScopeType
			d.Availability = opsAvailability(nil)
		}, "INVALID_REQUEST"},
		{"availability on connection scope", func(d *ActionDescriptor) {
			d.Scope = ActionScopeConnection
			d.Availability = opsAvailability(nil)
		}, "INVALID_REQUEST"},
		{"availability on plugin scope", func(d *ActionDescriptor) {
			d.Scope = ActionScopePlugin
			d.Availability = opsAvailability(nil)
		}, "INVALID_REQUEST"},
		{"availability representation empty", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) { a.Representation = "" })
		}, "INVALID_REQUEST"},
		{"availability reason empty", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) { a.Reason = "" })
		}, "INVALID_REQUEST"},
		{"availability reason 200", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) { a.Reason = long(200) })
		}, ""},
		{"availability reason 201", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) { a.Reason = long(201) })
		}, "INVALID_REQUEST"},
		{"availability no conditions", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) { a.When = nil })
		}, "INVALID_REQUEST"},
		{"availability 8 conditions", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) { a.When = conditions(8) })
		}, ""},
		{"availability 9 conditions", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) { a.When = conditions(9) })
		}, "INVALID_REQUEST"},
		{"condition field empty", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Op: "present"}}
			})
		}, "INVALID_REQUEST"},
		{"condition field 8 keys", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: keys(8), Op: "present"}}
			})
		}, ""},
		{"condition field 9 keys", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: keys(9), Op: "present"}}
			})
		}, "INVALID_REQUEST"},
		{"condition key empty", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a", ""}, Op: "present"}}
			})
		}, "INVALID_REQUEST"},
		{"condition key 128", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{long(128)}, Op: "present"}}
			})
		}, ""},
		{"condition key 129", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{long(129)}, Op: "present"}}
			})
		}, "INVALID_REQUEST"},
		{"condition op unknown", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "contains"}}
			})
		}, "INVALID_REQUEST"},
		{"condition equals without value", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals"}}
			})
		}, "INVALID_REQUEST"},
		{"condition notEquals without value", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "notEquals"}}
			})
		}, "INVALID_REQUEST"},
		{"condition present with value", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "present", Value: &Value{Kind: "null"}}}
			})
		}, "INVALID_REQUEST"},
		{"condition absent with value", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "absent", Value: &Value{Kind: "null"}}}
			})
		}, "INVALID_REQUEST"},
		{"condition value null", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "notEquals", Value: &Value{Kind: "null"}}}
			})
		}, ""},
		{"condition value int64", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals", Value: &Value{Kind: "int64", Int: "3"}}}
			})
		}, ""},
		{"condition value uint64", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals", Value: &Value{Kind: "uint64", Uint: "3"}}}
			})
		}, ""},
		{"condition value double", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals", Value: &Value{Kind: "double", Double: 1.5}}}
			})
		}, ""},
		{"condition value string", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals", Value: &Value{Kind: "string", String: "x"}}}
			})
		}, ""},
		{"condition value list", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals", Value: &Value{Kind: "list"}}}
			})
		}, "INVALID_REQUEST"},
		{"condition value map", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals", Value: &Value{Kind: "map"}}}
			})
		}, "INVALID_REQUEST"},
		{"condition value timestamp", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals", Value: &Value{Kind: "timestamp", Timestamp: "2026-01-01T00:00:00Z"}}}
			})
		}, "INVALID_REQUEST"},
		{"condition value malformed", func(d *ActionDescriptor) {
			d.Availability = opsAvailability(func(a *ActionAvailability) {
				a.When = []ActionCondition{{Field: []string{"a"}, Op: "equals", Value: &Value{Kind: "int64", Int: "x"}}}
			})
		}, "INVALID_REQUEST"},
		{"cancellation stop", func(d *ActionDescriptor) { d.Cancellation = ActionCancellationStop }, ""},
		{"cancellation stop finite", func(d *ActionDescriptor) {
			d.Streaming = false
			d.Cancellation = ActionCancellationStop
		}, ""},
		{"cancellation detach", func(d *ActionDescriptor) { d.Cancellation = ActionCancellationDetach }, ""},
		{"cancellation detach finite", func(d *ActionDescriptor) {
			d.Streaming = false
			d.Cancellation = ActionCancellationDetach
		}, "INVALID_REQUEST"},
		{"cancellation unknown", func(d *ActionDescriptor) { d.Cancellation = "kill" }, "INVALID_REQUEST"},
		{"deadline max", func(d *ActionDescriptor) { d.DeadlineSeconds = MaxActionDeadlineSeconds }, ""},
		{"deadline over max", func(d *ActionDescriptor) { d.DeadlineSeconds = MaxActionDeadlineSeconds + 1 }, "INVALID_REQUEST"},
		{"progress schema streaming", func(d *ActionDescriptor) { d.ProgressSchema = (&Schema{}).Ptr() }, ""},
		{"progress schema finite", func(d *ActionDescriptor) {
			d.Streaming = false
			d.ProgressSchema = (&Schema{}).Ptr()
		}, "INVALID_REQUEST"},
		{"progress schema invalid", func(d *ActionDescriptor) {
			d.ProgressSchema = &Schema{Properties: map[string]SchemaProperty{"a": {Type: "weird"}}}
		}, "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateActionDescriptors([]ActionDescriptor{opsDescriptor(tc.mutate)})
			require.Equal(t, tc.want, ErrorCode(err), "%v", err)
		})
	}
	require.Equal(t, uint32(21600), uint32(MaxActionDeadlineSeconds))
}

func TestActionCatalogAuthoringRules(t *testing.T) {
	dangerous := opsDescriptor(func(d *ActionDescriptor) { d.Dangerous = true })
	// Shape passes; authoring fails: a stored or v0.34 descriptor stays readable.
	require.NoError(t, ValidateActionDescriptors([]ActionDescriptor{dangerous}))
	require.Equal(t, "INVALID_REQUEST", ErrorCode(ValidateActionCatalog([]ActionDescriptor{dangerous})))

	confirmed := dangerous
	confirmed.Confirmation = &ActionConfirmation{Title: "Restart {name}?", Label: "Restart"}
	require.NoError(t, ValidateActionCatalog([]ActionDescriptor{confirmed}))

	hidden := dangerous
	hidden.Hidden = true
	require.NoError(t, ValidateActionCatalog([]ActionDescriptor{hidden}))

	// Unique ids are an authoring rule.
	plain := opsDescriptor(nil)
	require.NoError(t, ValidateActionDescriptors([]ActionDescriptor{plain, plain}))
	require.Equal(t, "INVALID_REQUEST", ErrorCode(ValidateActionCatalog([]ActionDescriptor{plain, plain})))
	require.NoError(t, ValidateActionCatalog(nil))
	require.NoError(t, ValidateActionCatalog([]ActionDescriptor{}))

	// A catalog still fails on shape.
	bad := opsDescriptor(func(d *ActionDescriptor) { d.Scope = "global" })
	require.Equal(t, "INVALID_REQUEST", ErrorCode(ValidateActionCatalog([]ActionDescriptor{bad})))

	// {name} belongs to the confirmation of an instance descriptor only.
	for _, scope := range []ActionScope{ActionScopeType, ActionScopeConnection, ActionScopePlugin} {
		for _, field := range []string{"title", "message"} {
			d := opsDescriptor(func(d *ActionDescriptor) {
				d.Scope = scope
				d.Confirmation = &ActionConfirmation{Title: "Go", Message: "", Label: "Go"}
				if field == "title" {
					d.Confirmation.Title = "Go {name}"
				} else {
					d.Confirmation.Message = "Go {name}"
				}
			})
			require.NoError(t, ValidateActionDescriptors([]ActionDescriptor{d}), "%s/%s", scope, field)
			require.Equal(t, "INVALID_REQUEST", ErrorCode(ValidateActionCatalog([]ActionDescriptor{d})), "%s/%s", scope, field)
		}
		d := opsDescriptor(func(d *ActionDescriptor) {
			d.Scope = scope
			d.Confirmation = &ActionConfirmation{Title: "Go", Label: "Go"}
		})
		require.NoError(t, ValidateActionCatalog([]ActionDescriptor{d}), string(scope))
	}
	for _, field := range []string{"title", "message"} {
		d := opsDescriptor(func(d *ActionDescriptor) {
			d.Confirmation = &ActionConfirmation{Title: "Go", Message: "", Label: "Go"}
			if field == "title" {
				d.Confirmation.Title = "Go {name}"
			} else {
				d.Confirmation.Message = "Go {name}"
			}
		})
		require.NoError(t, ValidateActionCatalog([]ActionDescriptor{d}), field)
	}
	// The label is not a template.
	label := opsDescriptor(func(d *ActionDescriptor) {
		d.Scope = ActionScopePlugin
		d.Confirmation = &ActionConfirmation{Title: "Go", Label: "Go {name}"}
	})
	require.NoError(t, ValidateActionCatalog([]ActionDescriptor{label}))
}

func TestMergeScopedActionDescriptorsValidatesCatalog(t *testing.T) {
	dangerous := opsDescriptor(func(d *ActionDescriptor) { d.Dangerous = true })
	_, err := mergeScopedActionDescriptors([]Registration[string]{{Actions: []ActionDescriptor{dangerous}}})
	require.Equal(t, "INVALID_REQUEST", ErrorCode(err))
	plain := opsDescriptor(nil)
	_, err = mergeScopedActionDescriptors([]Registration[string]{{Actions: []ActionDescriptor{plain, plain}}})
	require.Equal(t, "INVALID_REQUEST", ErrorCode(err))
	// The same id in two registrations stays the scoped merge, not a duplicate.
	out, err := mergeScopedActionDescriptors([]Registration[string]{
		{Actions: []ActionDescriptor{plain}}, {Actions: []ActionDescriptor{plain}},
	})
	require.NoError(t, err)
	require.Len(t, out, 1)
}

// v0.34 wrote these members only.
const v034DescriptorJSON = `{"id":"restart","label":"Restart","description":"d","icon":"i","scope":"instance","streaming":true,` +
	`"paramsSchema":{"type":"object"},"outputSchema":{"type":"object"},"dangerous":true}`

func TestOldDescriptorJSONStillDecodesAndMarshalsIdentically(t *testing.T) {
	var d ActionDescriptor
	require.NoError(t, json.Unmarshal([]byte(v034DescriptorJSON), &d))
	require.True(t, d.Dangerous)
	require.Nil(t, d.Confirmation)
	require.Nil(t, d.Availability)
	require.Nil(t, d.ProgressSchema)
	out, err := json.Marshal(d)
	require.NoError(t, err)
	require.JSONEq(t, v034DescriptorJSON, string(out))
	for _, member := range []string{"hidden", "group", "order", "confirmation", "availability", "cancellation", "deadlineSeconds", "progressSchema"} {
		require.NotContains(t, string(out), `"`+member+`"`)
	}
}

func TestActionDescriptorNewMembersRoundTrip(t *testing.T) {
	d := ActionDescriptor{
		ID: "restart", Label: "Restart", Scope: ActionScopeInstance, Streaming: true, Dangerous: true,
		Hidden: false, Group: "rollout", Order: 2,
		Confirmation: &ActionConfirmation{Title: "Restart {name}?", Message: "Pods restart.", Label: "Restart"},
		Availability: opsAvailability(func(a *ActionAvailability) {
			a.When = append(a.When,
				ActionCondition{Field: []string{"status", "replicas"}, Op: "notEquals", Value: &Value{Kind: "int64", Int: "0"}},
				ActionCondition{Field: []string{"metadata", "deletionTimestamp"}, Op: "absent"})
		}),
		Cancellation:    ActionCancellationDetach,
		DeadlineSeconds: 3600,
		ProgressSchema:  &Schema{Properties: map[string]SchemaProperty{"ready": {Type: SchemaInteger}}},
	}
	data, err := json.Marshal(d)
	require.NoError(t, err)
	var back ActionDescriptor
	require.NoError(t, json.Unmarshal(data, &back))
	require.Equal(t, d, back)
	again, err := json.Marshal(back)
	require.NoError(t, err)
	require.Equal(t, string(data), string(again))
	for _, member := range []string{`"group":"rollout"`, `"order":2`, `"cancellation":"detach"`, `"deadlineSeconds":3600`} {
		require.Contains(t, string(data), member)
	}
}

func TestActionDescriptorDecodeRefusals(t *testing.T) {
	base := func(extra string) string {
		return `{"id":"a","scope":"instance","streaming":true,` + extra + `}`
	}
	for name, body := range map[string]string{
		"null progressSchema":         base(`"progressSchema":null`),
		"null availability":           base(`"availability":null`),
		"null confirmation":           base(`"confirmation":null`),
		"unknown member":              base(`"colour":"red"`),
		"unknown nested confirmation": base(`"confirmation":{"title":"t","label":"l","colour":"red"}`),
		"unknown nested availability": base(`"availability":{"representation":"r","when":[{"field":["a"],"op":"present"}],"reason":"x","colour":"red"}`),
		"unknown nested condition":    base(`"availability":{"representation":"r","when":[{"field":["a"],"op":"present","colour":"red"}],"reason":"x"}`),
		"detach finite":               `{"id":"a","scope":"instance","streaming":false,"cancellation":"detach"}`,
		"deadline too long":           base(`"deadlineSeconds":21601`),
		"negative deadline":           base(`"deadlineSeconds":-1`),
		"duplicate member":            base(`"group":"a","group":"b"`),
	} {
		t.Run(name, func(t *testing.T) {
			var d ActionDescriptor
			require.Error(t, json.Unmarshal([]byte(body), &d))
		})
	}
	var ok ActionDescriptor
	require.NoError(t, json.Unmarshal([]byte(base(`"cancellation":"stop","deadlineSeconds":600`)), &ok))
}

func TestActionDescriptorDigest(t *testing.T) {
	d := opsDescriptor(func(d *ActionDescriptor) {
		d.Dangerous = true
		d.Confirmation = &ActionConfirmation{Title: "t", Label: "l"}
		d.Availability = opsAvailability(nil)
		d.ParamsSchema = &Schema{Properties: map[string]SchemaProperty{"a": {Type: SchemaString}, "b": {Type: SchemaString}}}
	})
	first, err := ActionDescriptorDigest(d)
	require.NoError(t, err)
	require.Regexp(t, `^[0-9a-f]{64}$`, first)

	// Stable across marshal round trips and clones.
	data, err := json.Marshal(d)
	require.NoError(t, err)
	var back ActionDescriptor
	require.NoError(t, json.Unmarshal(data, &back))
	second, err := ActionDescriptorDigest(back)
	require.NoError(t, err)
	require.Equal(t, first, second)
	third, err := ActionDescriptorDigest(cloneActionDescriptor(d))
	require.NoError(t, err)
	require.Equal(t, first, third)

	// Every member moves it.
	seen := map[string]string{first: "base"}
	for name, mutate := range map[string]func(*ActionDescriptor){
		"label":        func(d *ActionDescriptor) { d.Label = "x" },
		"hidden":       func(d *ActionDescriptor) { d.Hidden = true },
		"group":        func(d *ActionDescriptor) { d.Group = "g" },
		"order":        func(d *ActionDescriptor) { d.Order = 1 },
		"confirmation": func(d *ActionDescriptor) { d.Confirmation = &ActionConfirmation{Title: "t2", Label: "l"} },
		"availability": func(d *ActionDescriptor) { d.Availability.Reason = "other" },
		"cancellation": func(d *ActionDescriptor) { d.Cancellation = ActionCancellationStop },
		"deadline":     func(d *ActionDescriptor) { d.DeadlineSeconds = 5 },
		"progress":     func(d *ActionDescriptor) { d.ProgressSchema = (&Schema{}).Ptr() },
	} {
		clone := cloneActionDescriptor(d)
		mutate(&clone)
		digest, err := ActionDescriptorDigest(clone)
		require.NoError(t, err, name)
		if prior, dup := seen[digest]; dup {
			t.Fatalf("%s digest equals %s", name, prior)
		}
		seen[digest] = name
	}

	// Shape is checked first; the catalog rules are not.
	_, err = ActionDescriptorDigest(opsDescriptor(func(d *ActionDescriptor) { d.Scope = "global" }))
	require.Equal(t, "INVALID_REQUEST", ErrorCode(err))
	_, err = ActionDescriptorDigest(opsDescriptor(func(d *ActionDescriptor) { d.Dangerous = true }))
	require.NoError(t, err)
}

func TestExpectedDescriptorEqualityCoversNewMembers(t *testing.T) {
	descriptor := ActionDescriptor{
		ID: "run", Scope: ActionScopeType, Streaming: true,
		Confirmation: &ActionConfirmation{Title: "t", Label: "l"},
		Cancellation: ActionCancellationStop, DeadlineSeconds: 60, Group: "g",
	}
	request := typeActionRequest()
	request.Action = "run"
	request.Input = Value{Kind: "map"}
	expected := cloneActionDescriptor(descriptor)
	expected.Confirmation = &ActionConfirmation{Title: "t", Label: "l"}
	request.ExpectedDescriptor = &expected
	require.NoError(t, ValidateActionDescriptorRequest(request, descriptor, true))

	for name, mutate := range map[string]func(*ActionDescriptor){
		"hidden":          func(d *ActionDescriptor) { d.Hidden = true },
		"group":           func(d *ActionDescriptor) { d.Group = "h" },
		"order":           func(d *ActionDescriptor) { d.Order = 4 },
		"confirmation":    func(d *ActionDescriptor) { d.Confirmation = &ActionConfirmation{Title: "t", Message: "m", Label: "l"} },
		"no confirmation": func(d *ActionDescriptor) { d.Confirmation = nil },
		"cancellation":    func(d *ActionDescriptor) { d.Cancellation = ActionCancellationDetach },
		"deadline":        func(d *ActionDescriptor) { d.DeadlineSeconds = 61 },
		"progress schema": func(d *ActionDescriptor) { d.ProgressSchema = (&Schema{}).Ptr() },
	} {
		t.Run(name, func(t *testing.T) {
			changed := cloneActionDescriptor(expected)
			mutate(&changed)
			request.ExpectedDescriptor = &changed
			require.Equal(t, "RESET_REQUIRED", ErrorCode(ValidateActionDescriptorRequest(request, descriptor, true)))
		})
	}
}

func TestCloneActionDescriptorDeepCopiesNewMembers(t *testing.T) {
	d := opsDescriptor(func(d *ActionDescriptor) {
		d.Confirmation = &ActionConfirmation{Title: "t", Label: "l"}
		d.Availability = opsAvailability(nil)
		d.ProgressSchema = &Schema{Properties: map[string]SchemaProperty{"a": {Type: SchemaInteger}}, Required: []string{"a"}}
	})
	clone := cloneActionDescriptor(d)
	clone.Confirmation.Title = "changed"
	clone.Availability.Reason = "changed"
	clone.Availability.When[0].Field[0] = "changed"
	clone.Availability.When[0].Op = "present"
	clone.Availability.When[0].Value.Bool = false
	clone.ProgressSchema.Required[0] = "changed"
	clone.ProgressSchema.Properties["b"] = SchemaProperty{Type: SchemaString}
	require.Equal(t, "t", d.Confirmation.Title)
	require.Equal(t, "Not paused.", d.Availability.Reason)
	require.Equal(t, "spec", d.Availability.When[0].Field[0])
	require.Equal(t, "equals", d.Availability.When[0].Op)
	require.True(t, d.Availability.When[0].Value.Bool)
	require.Equal(t, "a", d.ProgressSchema.Required[0])
	require.Len(t, d.ProgressSchema.Properties, 1)
}
