package plugin

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

type planFixture struct {
	*delegationFixture
	planned chan resourcev2.ActionRequest
	// answer is what the planner returns; a zero one plans one change of the first chosen object.
	answer *resourcev2.ActionPlan
}

// skipsUnchosen is a provider that answers its own plans and checks none of them.
type skipsUnchosen struct{ *resourcev2.Controller[string] }

func (p skipsUnchosen) PlanAction(context.Context, resourcev2.ActionRequest) (resourcev2.ActionPlan, error) {
	return resourcev2.ActionPlan{Skipped: []resourcev2.PlanSkip{{
		Reference: chosenOf("opaque/type", "b"), Reason: "Already so",
	}}}, nil
}

type wrapController = func(*resourcev2.Controller[string]) resourcev2.Provider

func newPlanFixture(t *testing.T, announce bool, wrap ...wrapController) *planFixture {
	t.Helper()
	binder := &delegationBinder{}
	f := &planFixture{
		delegationFixture: &delegationFixture{t: t, binder: binder, own: testGet().Route},
		planned:           make(chan resourcev2.ActionRequest, 4),
	}
	base := &nativeOnlyActionProvider{}
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog:       base.Catalog,
		Registrations: []resourcev2.Registration[string]{{Type: "opaque/type"}},
		ConnectionActions: &resourcev2.ConnectionActionRegistration[string]{
			Actions: []sdkaction.Descriptor{{
				ID: "drain", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite,
				ConnectionOwner: delegationOwner,
				Accepts:         &sdkaction.Accepts{Types: []string{"opaque/type"}, Selection: sdkaction.SelectOne},
			}},
			PlanAction: func(ctx context.Context, _ *string, in resourcev2.ActionRequest) (resourcev2.ActionPlan, error) {
				if readOnly, _ := ctx.Value(planKey{}).(bool); !readOnly || in.DelegationToken != nil {
					t.Error("the planner was not given a plan's binding, or was given the token")
				}
				f.planned <- in
				if f.answer != nil {
					return *f.answer, nil
				}
				return resourcev2.ActionPlan{Targets: []resourcev2.PlanTarget{{
					Reference: in.Chosen[0], Revision: "7",
					Changes: []resourcev2.PlanChange{{
						Path: "/spec/unschedulable", Op: resourcev2.PlanAdd,
						Value: &resourcev2.Value{Kind: "bool", Bool: true},
					}},
				}}}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := controller.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	var provider resourcev2.Provider = controller
	for _, w := range wrap {
		provider = w(controller)
	}
	s := grpc.NewServer()
	register(s, provider, nil, binder)
	f.client = NewClient(pipe(t, s))
	if announce {
		f.client.Announce(resourcev2.FeatureActionPlan)
	}
	f.ctx = acceptedCatalogContext(context.Background(), t, f.client, f.own)
	if _, err = f.client.Features(f.ctx); err != nil {
		t.Fatal(err)
	}
	return f
}

func chosenOf(typ, id string) resourcev2.ResourceReference {
	reference := testGet().Reference
	reference.Address.Type, reference.Address.ID = typ, id
	incarnation := "uid-" + id
	reference.Incarnation = &incarnation
	return reference
}

func (f *planFixture) planRequest(chosen ...resourcev2.ResourceReference) resourcev2.ActionRequest {
	in := f.request("drain", f.own, delegationSecret)
	in.Chosen = chosen
	return in
}

func TestPlannedActionIsPlannedAndNeverRun(t *testing.T) {
	f := newPlanFixture(t, true)
	node := chosenOf("opaque/type", "node-a")
	// The host has no catalog of the plugin for the owner's route, so a plan needs none.
	plan, err := f.client.PlanAction(context.Background(), f.planRequest(node))
	if err != nil {
		t.Fatal(err)
	}
	got := <-f.planned
	if len(got.Chosen) != 1 || got.Chosen[0].Address.ID != "node-a" || *got.Chosen[0].Incarnation != "uid-node-a" {
		t.Fatalf("the planner was given %+v", got.Chosen)
	}
	if len(plan.Targets) != 1 || plan.Targets[0].Revision != "7" || !plan.Targets[0].Changes[0].Value.Bool {
		t.Fatalf("plan = %+v", plan)
	}
	if f.binder.count() != 1 || !f.binder.binds[0].plan {
		t.Fatalf("the plan was bound as %+v", f.binder.binds)
	}
	_, err = f.prepared("drain", f.own, delegationSecret)
	requireRefusal(t, err, "UNSUPPORTED", "")
	if f.binder.count() != 1 {
		t.Fatal("a run of a planned action borrowed the connection")
	}
}

func TestPlanRefusesWhatTheActionDoesNotAccept(t *testing.T) {
	f := newPlanFixture(t, true)
	for name, chosen := range map[string][]resourcev2.ResourceReference{
		"nothing":      nil,
		"another type": {chosenOf("other/type", "a")},
		"two of one":   {chosenOf("opaque/type", "a"), chosenOf("opaque/type", "b")},
	} {
		if _, err := f.client.PlanAction(f.ctx, f.planRequest(chosen...)); err == nil {
			t.Errorf("%s was planned", name)
		}
		// A caller that skips the client's checks is refused by the plugin.
		p := f.rawProto(f.planRequest(chosen...))
		p.Plan = true
		if err := f.raw(p); err == nil {
			t.Errorf("%s was planned for a raw caller", name)
		}
	}
	if len(f.planned) != 0 || f.binder.count() != 0 {
		t.Fatalf("the planner was asked %d times and the binding %d", len(f.planned), f.binder.count())
	}
}

func TestAHostThatDoesNotPlanIsNotOfferedAPlannedAction(t *testing.T) {
	f := newPlanFixture(t, false)
	actions, err := f.client.GetActions(f.ctx, f.own, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 0 {
		t.Fatalf("a host without actionPlan is offered %v", actions)
	}
	full := sdkaction.Descriptor{
		ID: "drain", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite, ConnectionOwner: delegationOwner,
		Accepts: &sdkaction.Accepts{Types: []string{"opaque/type"}, Selection: sdkaction.SelectOne},
	}
	p := f.rawProto(resourcev2.ActionRequest{
		Route: f.own, Action: "drain", Input: resourcev2.Value{Kind: "map"}, ExpectedDescriptor: &full,
		DelegationToken: resourcev2.DelegationToken(delegationSecret),
		Chosen:          []resourcev2.ResourceReference{chosenOf("opaque/type", "a")},
	})
	p.Plan = true
	requireRefusal(t, f.raw(p), "UNSUPPORTED", "")
	if len(f.planned) != 0 || f.binder.count() != 0 {
		t.Fatal("a host without actionPlan reached the planner")
	}
}

func TestAPlanSkipsOnlyWhatWasChosen(t *testing.T) {
	f := newPlanFixture(t, true)
	node := chosenOf("opaque/type", "a")
	f.answer = &resourcev2.ActionPlan{Skipped: []resourcev2.PlanSkip{{Reference: node, Reason: "Already so"}}}
	if _, err := f.client.PlanAction(f.ctx, f.planRequest(node)); err != nil {
		t.Fatal(err)
	}
	f.answer.Skipped[0].Reference = chosenOf("opaque/type", "b")
	_, err := f.client.PlanAction(f.ctx, f.planRequest(node))
	requireRefusal(t, err, "INTERNAL", "")
	replaced := chosenOf("opaque/type", "a")
	other := "uid-later"
	replaced.Incarnation = &other
	f.answer.Skipped[0].Reference = replaced
	_, err = f.client.PlanAction(f.ctx, f.planRequest(node))
	requireRefusal(t, err, "INTERNAL", "")

	// The host's client holds a provider that checks nothing itself.
	direct := newPlanFixture(t, true, func(c *resourcev2.Controller[string]) resourcev2.Provider {
		return skipsUnchosen{c}
	})
	plan, err := direct.client.PlanAction(direct.ctx, direct.planRequest(node))
	if err == nil || len(plan.Skipped) != 0 {
		t.Fatalf("a skip of what nobody chose reached the host: %+v, %v", plan, err)
	}
}

func TestAnInvalidPlanIsNotReturned(t *testing.T) {
	f := newPlanFixture(t, true)
	node := chosenOf("opaque/type", "a")
	f.answer = &resourcev2.ActionPlan{Targets: []resourcev2.PlanTarget{{
		Reference: node, Revision: "1",
		Changes: []resourcev2.PlanChange{
			{Path: "/metadata", Op: resourcev2.PlanRemove},
			{Path: "/metadata/labels", Op: resourcev2.PlanRemove},
		},
	}}}
	plan, err := f.client.PlanAction(f.ctx, f.planRequest(node))
	requireRefusal(t, err, "INTERNAL", "")
	if len(plan.Targets) != 0 {
		t.Fatalf("plan = %+v", plan)
	}
}
