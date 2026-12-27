package resourcev2_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func planned(id string) resourcev2.ResourceReference {
	incarnation := "uid-" + id
	return resourcev2.ResourceReference{
		Address: resourcev2.ResourceAddress{
			Provider: "p", Authority: "a", Type: "t", ID: id, Scope: []resourcev2.ScopeEntry{},
		},
		Incarnation: &incarnation,
	}
}

func text(s string) *resourcev2.Value { return &resourcev2.Value{Kind: "string", String: s} }

func target(id string, changes ...resourcev2.PlanChange) resourcev2.PlanTarget {
	if changes == nil {
		changes = []resourcev2.PlanChange{{Path: "/a", Op: resourcev2.PlanAdd, Value: text("v")}}
	}
	return resourcev2.PlanTarget{Reference: planned(id), Revision: "1", Changes: changes}
}

func TestAPlanSurvivesTheWireAndItsBoundsRefuse(t *testing.T) {
	whole := resourcev2.ActionPlan{
		Targets: []resourcev2.PlanTarget{target("a",
			resourcev2.PlanChange{Path: "/spec/x~1y", Op: resourcev2.PlanReplace, Value: text("v")},
			resourcev2.PlanChange{Path: "/spec/x", Op: resourcev2.PlanRemove},
		)},
		Skipped:  []resourcev2.PlanSkip{{Reference: planned("b"), Reason: "already done"}},
		Warnings: []string{"careful"},
		Blockers: []string{"not now"},
	}
	p, err := resourcev2.ToProtoActionPlan(whole)
	require.NoError(t, err)
	back, err := resourcev2.FromProtoActionPlan(p)
	require.NoError(t, err)
	require.Equal(t, whole, back)

	many := func(n int) []resourcev2.PlanTarget {
		out := make([]resourcev2.PlanTarget, n)
		for i := range out {
			out[i] = target(strconv.Itoa(i))
		}
		return out
	}
	change := func(path string, op resourcev2.PlanOp, value *resourcev2.Value) resourcev2.ActionPlan {
		return resourcev2.ActionPlan{Targets: []resourcev2.PlanTarget{
			target("a", resourcev2.PlanChange{Path: path, Op: op, Value: value}),
		}}
	}
	noIncarnation := target("a")
	noIncarnation.Reference.Incarnation = nil
	noRevision := target("a")
	noRevision.Revision = ""
	big := many(40)
	for i := range big {
		big[i].Changes[0].Value = text(strings.Repeat("x", 900))
	}
	for name, plan := range map[string]resourcev2.ActionPlan{
		"65 targets":      {Targets: many(65)},
		"a target twice":  {Targets: []resourcev2.PlanTarget{target("a"), target("a")}},
		"skipped target":  {Targets: many(1), Skipped: []resourcev2.PlanSkip{{Reference: planned("0"), Reason: "r"}}},
		"no incarnation":  {Targets: []resourcev2.PlanTarget{noIncarnation}},
		"no revision":     {Targets: []resourcev2.PlanTarget{noRevision}},
		"no change":       {Targets: []resourcev2.PlanTarget{target("a", []resourcev2.PlanChange{}...)}},
		"no reason":       {Skipped: []resourcev2.PlanSkip{{Reference: planned("a")}}},
		"add, no value":   change("/a", resourcev2.PlanAdd, nil),
		"remove, a value": change("/a", resourcev2.PlanRemove, text("v")),
		"unknown op":      change("/a", "move", text("v")),
		"root path":       change("", resourcev2.PlanReplace, text("v")),
		"bad escape":      change("/a~2", resourcev2.PlanReplace, text("v")),
		"big value":       change("/a", resourcev2.PlanReplace, text(strings.Repeat("x", 1025))),
		"over 32 KiB":     {Targets: big},
	} {
		if name == "no change" {
			plan.Targets[0].Changes = nil
		}
		_, refused := resourcev2.ToProtoActionPlan(plan)
		require.Error(t, refused, name)
	}
}

func TestARegistrationPlansWhatAcceptsAndNothingElse(t *testing.T) {
	accepts := sdkaction.Descriptor{
		ID: "drain", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite, ConnectionOwner: "owner",
		Accepts: &sdkaction.Accepts{Types: []string{"t"}, Selection: sdkaction.SelectOne},
	}
	plain := accepts
	plain.Accepts = nil
	plan := func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.ActionPlan, error) {
		return resourcev2.ActionPlan{}, nil
	}
	run := func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
		return resourcev2.Value{Kind: "null"}, nil
	}
	controller := func(r resourcev2.ConnectionActionRegistration[string]) error {
		c, err := resourcev2.NewController(resourcev2.Config[string]{
			Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
				return resourcev2.Catalog{}, nil
			},
			Registrations:     []resourcev2.Registration[string]{{Type: "t"}},
			ConnectionActions: &r,
		})
		if err == nil {
			features, featuresErr := c.Features(context.Background())
			require.NoError(t, featuresErr)
			require.Contains(t, features.Traits, resourcev2.FeatureActionPlan)
			require.NoError(t, c.Close())
		}
		return err
	}
	require.NoError(t, controller(resourcev2.ConnectionActionRegistration[string]{
		Actions: []sdkaction.Descriptor{accepts}, PlanAction: plan,
	}))
	require.Error(t, controller(resourcev2.ConnectionActionRegistration[string]{
		Actions: []sdkaction.Descriptor{accepts}, Action: run,
	}), "an action that accepts objects without a planner")
	require.Error(t, controller(resourcev2.ConnectionActionRegistration[string]{
		Actions: []sdkaction.Descriptor{plain}, Action: run, PlanAction: plan,
	}), "a planner that nothing uses")
}

// statesPlanning states the trait and plans nothing.
type statesPlanning struct{ resourcev2.Provider }

func (statesPlanning) Features(context.Context) (resourcev2.FeatureSet, error) {
	return resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.FeatureActionPlan}}, nil
}

func TestAProviderThatCannotPlanDoesNotStateIt(t *testing.T) {
	features, err := resourcev2.DetectFeatures(context.Background(), statesPlanning{})
	require.NoError(t, err)
	require.NotContains(t, features.Traits, resourcev2.FeatureActionPlan)
}

func TestAnActionThatAcceptsObjectsSaysWhatItIs(t *testing.T) {
	base := func() sdkaction.Descriptor {
		return sdkaction.Descriptor{
			ID: "drain", Label: "Drain", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite,
			ConnectionOwner: "owner", Accepts: &sdkaction.Accepts{Types: []string{"t"}, Selection: sdkaction.SelectMany},
		}
	}
	good := base()
	require.NoError(t, sdkaction.Validate(good))
	for name, change := range map[string]func(*sdkaction.Descriptor){
		"no selection": func(d *sdkaction.Descriptor) { d.Accepts.Selection = "" },
		"no owner":     func(d *sdkaction.Descriptor) { d.ConnectionOwner = "" },
		"a read":       func(d *sdkaction.Descriptor) { d.Effect = sdkaction.EffectRead },
		"no types":     func(d *sdkaction.Descriptor) { d.Accepts.Types = nil },
		"a type twice": func(d *sdkaction.Descriptor) { d.Accepts.Types = []string{"t", "t"} },
		"bulk":         func(d *sdkaction.Descriptor) { d.Bulk = true },
	} {
		d := base()
		change(&d)
		require.Error(t, sdkaction.Validate(d), name)
	}
}
