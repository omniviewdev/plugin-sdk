package action_test

import (
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/stretchr/testify/require"
)

func validDescriptor() action.Descriptor {
	return action.Descriptor{ID: "restart", Label: "Restart", Scope: action.ScopeInstance, Effect: action.EffectWrite, Streaming: true}
}

func confirmationFixture() *action.Confirmation {
	return &action.Confirmation{Title: "Proceed?", Message: "This changes the target.", Label: "Proceed"}
}

func availabilityFixture() *action.Availability {
	return &action.Availability{
		Representation: "document",
		When:           []action.Condition{{Field: []string{"spec", "paused"}, Op: action.ConditionEquals, Value: &action.Scalar{Kind: "bool"}}},
		Reason:         "Target is paused.",
	}
}

func TestValidateDescriptor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*action.Descriptor)
		valid  bool
	}{
		{"empty ID", func(d *action.Descriptor) { d.ID = "" }, false},
		{"invalid ID", func(d *action.Descriptor) { d.ID = "\xff" }, false},
		{"invalid label", func(d *action.Descriptor) { d.Label = "\xff" }, false},
		{"invalid description", func(d *action.Descriptor) { d.Description = "\xff" }, false},
		{"invalid icon", func(d *action.Descriptor) { d.Icon = "\xff" }, false},
		{"empty scope", func(d *action.Descriptor) { d.Scope = "" }, false},
		{"unknown scope", func(d *action.Descriptor) { d.Scope = "global" }, false},
		{"type scope", func(d *action.Descriptor) { d.Scope = action.ScopeType }, true},
		{"connection scope", func(d *action.Descriptor) { d.Scope = action.ScopeConnection }, true},
		{"plugin scope", func(d *action.Descriptor) { d.Scope = action.ScopePlugin }, true},
		{"missing effect", func(d *action.Descriptor) { d.Effect = "" }, false},
		{"unknown effect", func(d *action.Descriptor) { d.Effect = "unsafe" }, false},
		{"read", func(d *action.Descriptor) { d.Effect = action.EffectRead }, true},
		{"local presentation", func(d *action.Descriptor) { d.Effect, d.Streaming = action.EffectOpenUI, false }, true},
		{"streaming local presentation", func(d *action.Descriptor) { d.Effect = action.EffectOpenUI }, false},
		{"cancellable local presentation", func(d *action.Descriptor) {
			d.Effect, d.Streaming, d.Cancellation = action.EffectOpenUI, false, action.CancellationStop
		}, false},
		{"unconfirmed destructive", func(d *action.Descriptor) { d.Effect = action.EffectDestructive }, false},
		{"unconfirmed hidden destructive", func(d *action.Descriptor) { d.Effect, d.Hidden = action.EffectDestructive, true }, false},
		{"unconfirmed idempotent destructive", func(d *action.Descriptor) { d.Effect, d.Idempotent = action.EffectDestructive, true }, false},
		{"confirmed idempotent destructive", func(d *action.Descriptor) {
			d.Effect, d.Idempotent, d.Confirmation = action.EffectDestructive, true, confirmationFixture()
		}, true},
		{"hidden", func(d *action.Descriptor) { d.Hidden = true }, true},
		{"bulk instance", func(d *action.Descriptor) { d.Bulk = true }, true},
		{"bulk type", func(d *action.Descriptor) { d.Bulk, d.Scope = true, action.ScopeType }, false},
		{"bulk connection", func(d *action.Descriptor) { d.Bulk, d.Scope = true, action.ScopeConnection }, false},
		{"bulk plugin", func(d *action.Descriptor) { d.Bulk, d.Scope = true, action.ScopePlugin }, false},
		{"connection owner", func(d *action.Descriptor) { d.Scope, d.ConnectionOwner = action.ScopeConnection, "owner" }, true},
		{"connection owner on plugin", func(d *action.Descriptor) { d.Scope, d.ConnectionOwner = action.ScopePlugin, "owner" }, false},
		{"invalid connection owner", func(d *action.Descriptor) { d.Scope, d.ConnectionOwner = action.ScopeConnection, "\xff" }, false},
		{"group", func(d *action.Descriptor) { d.Group = "rollout-2" }, true},
		{"64-byte group", func(d *action.Descriptor) { d.Group = strings.Repeat("a", 64) }, true},
		{"65-byte group", func(d *action.Descriptor) { d.Group = strings.Repeat("a", 65) }, false},
		{"uppercase group", func(d *action.Descriptor) { d.Group = "Rollout" }, false},
		{"underscore group", func(d *action.Descriptor) { d.Group = "roll_out" }, false},
		{"group with space", func(d *action.Descriptor) { d.Group = "roll out" }, false},
		{"negative order", func(d *action.Descriptor) { d.Order = -3 }, true},
		{"default deadline", func(d *action.Descriptor) { d.DeadlineSeconds = 0 }, true},
		{"maximum deadline", func(d *action.Descriptor) { d.DeadlineSeconds = 21600 }, true},
		{"excess deadline", func(d *action.Descriptor) { d.DeadlineSeconds = 21601 }, false},
		{"stop streaming", func(d *action.Descriptor) { d.Cancellation = action.CancellationStop }, true},
		{"stop finite", func(d *action.Descriptor) { d.Streaming, d.Cancellation = false, action.CancellationStop }, true},
		{"detach streaming", func(d *action.Descriptor) { d.Cancellation = action.CancellationDetach }, true},
		{"detach finite", func(d *action.Descriptor) { d.Streaming, d.Cancellation = false, action.CancellationDetach }, false},
		{"unknown cancellation", func(d *action.Descriptor) { d.Cancellation = "kill" }, false},
		{"progress schema streaming", func(d *action.Descriptor) { d.ProgressSchema = action.Schema{}.Ptr() }, true},
		{"progress schema finite", func(d *action.Descriptor) { d.Streaming, d.ProgressSchema = false, action.Schema{}.Ptr() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := validDescriptor()
			tc.mutate(&d)
			if tc.valid {
				require.NoError(t, action.Validate(d))
			} else {
				require.Error(t, action.Validate(d))
			}
		})
	}
	require.Equal(t, 21600, action.MaxDeadlineSeconds)

	invalidSchema := &action.Schema{Properties: map[string]action.SchemaProperty{"x": {Type: "unsupported"}}}
	for _, set := range []func(*action.Descriptor){
		func(d *action.Descriptor) { d.ParamsSchema = invalidSchema },
		func(d *action.Descriptor) { d.OutputSchema = invalidSchema },
		func(d *action.Descriptor) { d.ProgressSchema = invalidSchema },
	} {
		d := validDescriptor()
		set(&d)
		require.Error(t, action.Validate(d))
	}
}

func TestValidateConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*action.Confirmation)
		valid  bool
	}{
		{"maximum bytes", func(c *action.Confirmation) {
			c.Title, c.Message, c.Label = strings.Repeat("é", 60), strings.Repeat("x", 1024), strings.Repeat("x", 40)
		}, true},
		{"title empty", func(c *action.Confirmation) { c.Title = "" }, false},
		{"title 121 bytes", func(c *action.Confirmation) { c.Title = strings.Repeat("x", 121) }, false},
		{"title limit counts bytes not runes", func(c *action.Confirmation) { c.Title = strings.Repeat("é", 61) }, false},
		{"message 1025 bytes", func(c *action.Confirmation) { c.Message = strings.Repeat("x", 1025) }, false},
		{"message invalid UTF-8", func(c *action.Confirmation) { c.Message = "\xff" }, false},
		{"label empty", func(c *action.Confirmation) { c.Label = "" }, false},
		{"label 41 bytes", func(c *action.Confirmation) { c.Label = strings.Repeat("x", 41) }, false},
		{"instance name", func(c *action.Confirmation) { c.Title, c.Message = "Restart {name}?", "Pods of {name} restart." }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := validDescriptor()
			d.Confirmation = confirmationFixture()
			tc.mutate(d.Confirmation)
			if tc.valid {
				require.NoError(t, action.Validate(d))
			} else {
				require.Error(t, action.Validate(d))
			}
		})
	}

	d := validDescriptor()
	d.Confirmation = &action.Confirmation{Title: "Restart?", Label: "Restart"}
	require.NoError(t, action.Validate(d), "a write may omit the confirmation message")
	d.Effect = action.EffectDestructive
	require.Error(t, action.Validate(d), "destructive confirmation requires a message")
	d.Confirmation.Message = "  \t"
	require.Error(t, action.Validate(d), "blank text is not a destructive confirmation message")
	d.Confirmation.Message, d.Confirmation.Title = "Evicts pods.", "  \t"
	require.Error(t, action.Validate(d), "blank text is not a destructive confirmation title")
	d.Confirmation.Title, d.Confirmation.Label = "Restart?", "  \t"
	require.Error(t, action.Validate(d), "blank text is not a destructive confirmation label")

	for _, scope := range []action.Scope{action.ScopeType, action.ScopeConnection, action.ScopePlugin} {
		t.Run(string(scope), func(t *testing.T) {
			d.Scope, d.Confirmation = scope, confirmationFixture()
			d.Confirmation.Label = "Go {name}"
			require.NoError(t, action.Validate(d), "label is not a template")
			d.Confirmation.Title = "Go {name}?"
			require.Error(t, action.Validate(d), "no instance name for title")
			d.Confirmation.Title, d.Confirmation.Message = "Go?", "Changes {name}."
			require.Error(t, action.Validate(d), "no instance name for message")
		})
	}
}

// The host fills {name} with what the person chose: one object by its name, more by their number.
func TestAPlannedActionNamesWhatWasChosen(t *testing.T) {
	d := action.Descriptor{
		ID: "protect", Label: "Protect", Description: "Protects.",
		Scope: action.ScopeConnection, Effect: action.EffectWrite, ConnectionOwner: "kubernetes",
		Confirmation: &action.Confirmation{Title: "Protect {name}?", Message: "{name} stays.", Label: "Protect"},
	}
	require.ErrorContains(t, action.Validate(d), "names a target", "an action on a connection has no object to name")
	d.Accepts = &action.Accepts{Types: []string{"core/Node"}, Selection: action.SelectOne}
	require.NoError(t, action.Validate(d))
}

func TestValidateAvailability(t *testing.T) {
	for _, scope := range []action.Scope{action.ScopeType, action.ScopeConnection, action.ScopePlugin} {
		d := validDescriptor()
		d.Scope, d.Availability = scope, availabilityFixture()
		require.Error(t, action.Validate(d), string(scope))
	}
	for _, tc := range []struct {
		name   string
		mutate func(*action.Availability)
		valid  bool
	}{
		{"missing representation", func(a *action.Availability) { a.Representation = "" }, false},
		{"invalid representation", func(a *action.Availability) { a.Representation = "\xff" }, false},
		{"missing reason", func(a *action.Availability) { a.Reason = "" }, false},
		{"200-byte reason", func(a *action.Availability) { a.Reason = strings.Repeat("é", 100) }, true},
		{"201-byte reason", func(a *action.Availability) { a.Reason = strings.Repeat("x", 201) }, false},
		{"invalid reason", func(a *action.Availability) { a.Reason = "\xff" }, false},
		{"no conditions", func(a *action.Availability) { a.When = nil }, false},
		{"eight conditions", func(a *action.Availability) {
			condition := a.When[0]
			for range 7 {
				a.When = append(a.When, condition)
			}
		}, true},
		{"nine conditions", func(a *action.Availability) {
			condition := a.When[0]
			for range 8 {
				a.When = append(a.When, condition)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := validDescriptor()
			d.Availability = availabilityFixture()
			tc.mutate(d.Availability)
			if tc.valid {
				require.NoError(t, action.Validate(d))
			} else {
				require.Error(t, action.Validate(d))
			}
		})
	}
}

func TestValidateCondition(t *testing.T) {
	for _, path := range []struct {
		name  string
		field []string
		valid bool
	}{
		{"eight keys", []string{"1", "2", "3", "4", "5", "6", "7", "8"}, true},
		{"nine keys", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}, false},
		{"empty field", nil, false},
		{"empty key", []string{"spec", ""}, false},
		{"128-byte key", []string{strings.Repeat("é", 64)}, true},
		{"129-byte key", []string{strings.Repeat("a", 129)}, false},
		{"invalid UTF-8 key", []string{"\xff"}, false},
	} {
		t.Run(path.name, func(t *testing.T) {
			d := validDescriptor()
			d.Availability = availabilityFixture()
			d.Availability.When[0].Field = path.field
			if path.valid {
				require.NoError(t, action.Validate(d))
			} else {
				require.Error(t, action.Validate(d))
			}
		})
	}
	for _, tc := range []struct {
		name, op string
		value    *action.Scalar
		valid    bool
	}{
		{"equals bool", action.ConditionEquals, &action.Scalar{Kind: "bool", Bool: true}, true},
		{"not equals null", action.ConditionNotEquals, &action.Scalar{Kind: "null"}, true},
		{"equals string", action.ConditionEquals, &action.Scalar{Kind: "string", String: "x"}, true},
		{"equals int64", action.ConditionEquals, &action.Scalar{Kind: "int64", Int: "-9007199254740993"}, true},
		{"equals uint64", action.ConditionEquals, &action.Scalar{Kind: "uint64", Uint: "18446744073709551615"}, true},
		{"equals double", action.ConditionEquals, &action.Scalar{Kind: "double", Double: 1.5}, true},
		{"equals malformed scalar", action.ConditionEquals, &action.Scalar{Kind: "int64", Int: "x"}, false},
		{"equals timestamp", action.ConditionEquals, &action.Scalar{Kind: "timestamp", Timestamp: "2026-01-01T00:00:00Z"}, false},
		{"equals list", action.ConditionEquals, &action.Scalar{Kind: "list"}, false},
		{"equals map", action.ConditionEquals, &action.Scalar{Kind: "map"}, false},
		{"equals without value", action.ConditionEquals, nil, false},
		{"not equals without value", action.ConditionNotEquals, nil, false},
		{"present", action.ConditionPresent, nil, true},
		{"absent", action.ConditionAbsent, nil, true},
		{"present with value", action.ConditionPresent, &action.Scalar{Kind: "null"}, false},
		{"absent with value", action.ConditionAbsent, &action.Scalar{Kind: "null"}, false},
		{"unknown operator", "contains", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := validDescriptor()
			d.Availability = availabilityFixture()
			d.Availability.When[0].Op, d.Availability.When[0].Value = tc.op, tc.value
			if tc.valid {
				require.NoError(t, action.Validate(d))
			} else {
				require.Error(t, action.Validate(d))
			}
		})
	}
}

func TestValidateKeybinding(t *testing.T) {
	for _, chord := range []string{"", "Mod+Shift+G", "Control+Alt+Shift+F12", "Alt+Meta+R", "F24", "Mod+Shift+K",
		"Control+Alt+H", "Control+Alt+Shift+V", "Mod+Shift+B"} {
		d := validDescriptor()
		d.Keybinding = chord
		require.NoError(t, action.Validate(d), chord)
	}
	for _, chord := range []string{"Mod", "mod+G", "Mod+g", "Mod+G ", "Mod++G", "+G", "Mod+", "Mod+GG", "Mod+G+H",
		"Shift+Mod+G", "Mod+Shift+Shift+G", "Mod+Control+G", "Mod+Meta+G", "F0", "F25", "Mod+😭"} {
		d := validDescriptor()
		d.Keybinding = chord
		require.ErrorContains(t, action.Validate(d), "canonical chord", chord)
	}
	for _, chord := range []string{"Mod+K", "Control+K", "Meta+K", "Mod+W", "Mod+Shift+W", "Mod+Shift+T", "Mod+Shift+E", "Mod+Shift+F",
		"Mod+B", "Control+B", "Meta+B",
		"Mod+J", "Mod+Shift+J", "Mod+9", "Mod+,", "Mod+Plus", "Control+Tab", "Control+Alt+ArrowLeft", "Alt+Meta+ArrowUp", "Escape",
		"F6", "Shift+F6", "Backspace", "Mod+Alt+H", "Alt+Meta+H", "Mod+Alt+Shift+V", "Alt+Shift+Meta+V",
		"Mod+Alt+Shift+.", "Alt+Shift+Meta+.", "Mod+Alt+Shift+,", "Alt+Shift+Meta+,"} {
		d := validDescriptor()
		d.Keybinding = chord
		require.ErrorContains(t, action.Validate(d), "reserved", chord)
	}
}

func TestValidateCatalog(t *testing.T) {
	d := validDescriptor()
	require.NoError(t, action.ValidateCatalog(nil))
	require.NoError(t, action.ValidateCatalog([]action.Descriptor{d}))
	require.Error(t, action.ValidateCatalog([]action.Descriptor{d, d}), "duplicate ID")
	bad := d
	bad.ID, bad.Effect = "other", ""
	require.Error(t, action.ValidateCatalog([]action.Descriptor{d, bad}), "invalid last descriptor")

	// Each icon fits on its own. HTML escapes make their combined JSON exceed 32 MiB. (A description has its own,
	// far lower limit.)
	d.Icon = strings.Repeat("<", 3<<20)
	other := d
	other.ID = "other"
	require.NoError(t, action.Validate(d))
	require.NoError(t, action.Validate(other))
	require.ErrorIs(t, action.ValidateCatalog([]action.Descriptor{d, other}), action.ErrLimit)
	d.Icon = strings.Repeat("<", (32<<20)/6+1)
	require.ErrorIs(t, action.Validate(d), action.ErrLimit)
}

func TestAgentEligible(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*action.Descriptor)
		want   bool
	}{
		{"default", func(*action.Descriptor) {}, true},
		{"hidden", func(d *action.Descriptor) { d.Hidden = true }, false},
		{"undeclared parameters", func(d *action.Descriptor) { d.ParamsSchema = nil }, false},
		{"local presentation", func(d *action.Descriptor) { d.Effect, d.Streaming = action.EffectOpenUI, false }, false},
		{"unspecified with presentation", func(d *action.Descriptor) { d.Presentation = &action.Presentation{Palette: new(false)} }, true},
		{"explicit exclusion", func(d *action.Descriptor) { d.Presentation = &action.Presentation{Agent: new(false)} }, false},
		{"explicit inclusion", func(d *action.Descriptor) { d.Presentation = &action.Presentation{Agent: new(true)} }, true},
		{"cannot opt hidden action in", func(d *action.Descriptor) {
			d.Hidden, d.Presentation = true, &action.Presentation{Agent: new(true)}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := validDescriptor()
			d.ParamsSchema = action.Schema{AdditionalProperties: new(false)}.Ptr()
			tc.mutate(&d)
			require.NoError(t, action.Validate(d))
			require.Equal(t, tc.want, d.AgentEligible())
		})
	}
}
