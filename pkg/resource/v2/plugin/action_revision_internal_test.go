package plugin

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// revisionProvider is a preview provider that pins its writes: it states the trait.
type revisionProvider struct{ *previewTestProvider }

func (p revisionProvider) Features(ctx context.Context) (resourcev2.FeatureSet, error) {
	features, err := resourcev2.DetectFeatures(ctx, p.previewTestProvider)
	features.Traits = append(features.Traits, resourcev2.FeatureActionRevision)
	return features, err
}

func pinnedAnswer() sdkaction.Preview {
	answer := previewTestAnswer()
	answer.Revision = "41"
	return answer
}

func revisionSeen(seen *[]string) previewHandler {
	return func(_ context.Context, in resourcev2.ActionRequest) (sdkaction.Preview, error) {
		if in.ExpectedRevision != nil {
			*seen = append(*seen, *in.ExpectedRevision)
		}
		return pinnedAnswer(), nil
	}
}

// A host that announced the trait is given the revision, and sends it with the dry run and with the run.
func TestAPinnedPreviewAndRun(t *testing.T) {
	var seen []string
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), revisionSeen(&seen))
	c := NewClient(pipe(t, serverOf(revisionProvider{p})))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID = ""
	features, err := c.Features(ctx)
	if err != nil || !features.Has(resourcev2.FeatureActionRevision) {
		t.Fatalf("the client was told %v, %v", features.Traits, err)
	}
	got, err := c.PreviewActionPrepared(ctx, in, typ)
	if err != nil || got.Revision != "41" {
		t.Fatalf("preview = %+v, %v", got, err)
	}
	in.ExpectedRevision = &got.Revision
	if _, err = c.PreviewActionPrepared(ctx, in, typ); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "41" {
		t.Fatalf("the dry run was given %q", seen)
	}
	if _, err = c.ActionPrepared(ctx, in, typ); err != nil || p.executions.Load() != 1 {
		t.Fatalf("run: %v, %d runs", err, p.executions.Load())
	}
}

// A host that predates the revision refuses a member it does not know, so it is sent none.
func TestAHostThatDidNotAnnounceIsGivenNoRevision(t *testing.T) {
	var seen []string
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), revisionSeen(&seen))
	c := NewClient(pipe(t, serverOf(revisionProvider{p})))
	ctx, in, _ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID, in.ExpectedDescriptor = "", nil
	for announced, holds := range map[string]bool{"actionPreview": false, "actionPreview,actionRevision": true} {
		out, err := rawDryRun(ctx, t, c, in, announced)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(out.GetPreviewJson()), "revision\":"); got != holds {
			t.Fatalf("announced %q: answered %s", announced, out.GetPreviewJson())
		}
	}
}

// A plugin that does not state the trait would write whatever the object is at, so it is asked nothing.
func TestARevisionIsNeverSentToAPluginThatDoesNotPin(t *testing.T) {
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), answersPreview(previewTestAnswer()))
	var calls preparedRPCs
	s := calls.server()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID, in.ExpectedRevision = "", new("41")
	calls.assertCalls(t, preparedCalls{unary: 3, features: 1})
	cold := in
	cold.ExpectedDescriptor = nil
	for name, send := range map[string]func() error{
		"prepared run":     func() error { _, err := c.ActionPrepared(ctx, in, typ); return err },
		"prepared preview": func() error { _, err := c.PreviewActionPrepared(ctx, in, typ); return err },
		"cold run":         func() error { _, err := c.Action(ctx, cold); return err },
		"cold preview":     func() error { _, err := c.PreviewAction(ctx, cold); return err },
	} {
		if err := send(); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
			t.Fatalf("%s: got %v, want UNSUPPORTED", name, err)
		}
	}
	calls.assertCalls(t, preparedCalls{})
	requirePreviews(t, p, 0)

	// A caller that skips the client is refused by the plugin's own side.
	if _, err := rawDryRun(ctx, t, c, in, "actionPreview,actionRevision"); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("raw: got %v, want UNSUPPORTED", err)
	}
	requirePreviews(t, p, 0)
}

// versionedProvider writes its object only at the revision that a run names.
type versionedProvider struct {
	revisionProvider
	at *atomic.Pointer[string]
}

func (p versionedProvider) Action(ctx context.Context, in resourcev2.ActionRequest) (resourcev2.Value, error) {
	if in.ExpectedRevision != nil && *in.ExpectedRevision != *p.at.Load() {
		return resourcev2.Value{}, resourcev2.NewError("CONFLICT", "The object changed.")
	}
	return p.revisionProvider.Action(ctx, in)
}

func TestAConflictOfAPinnedRunIsAKnownOutcome(t *testing.T) {
	at := &atomic.Pointer[string]{}
	at.Store(new("41"))
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance),
		func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) {
			answer := previewTestAnswer()
			answer.Revision = *at.Load()
			return answer, nil
		})
	c := NewClient(pipe(t, serverOf(versionedProvider{revisionProvider{p}, at})))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID = ""
	preview, err := c.PreviewActionPrepared(ctx, in, typ)
	if err != nil {
		t.Fatal(err)
	}
	// Someone else writes the object between the question and the run.
	at.Store(new("42"))
	in.ExpectedRevision = &preview.Revision
	_, err = c.ActionPrepared(ctx, in, typ)
	if resourcev2.ErrorCode(err) != "CONFLICT" || actionoutcome.IsUnknown(err) || p.executions.Load() != 0 {
		t.Fatalf("got %v, %d runs", err, p.executions.Load())
	}
	in.ExpectedRevision = new("42")
	if _, err = c.ActionPrepared(ctx, in, typ); err != nil || p.executions.Load() != 1 {
		t.Fatalf("run at the current revision: %v, %d runs", err, p.executions.Load())
	}
}

// A provider that does not state the trait cannot be held to a revision, so its preview names none.
func TestAPreviewOfAPluginThatDoesNotPinNamesNoRevision(t *testing.T) {
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), answersPreview(pinnedAnswer()))
	c := NewClient(pipe(t, serverOf(p)))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID = ""
	got, err := c.PreviewActionPrepared(ctx, in, typ)
	if err != nil || got.Revision != "" {
		t.Fatalf("preview = %+v, %v", got, err)
	}
}

// The revision is bounded before the request that holds it is decoded.
func TestAnOversizedRevisionIsRefusedAtTheWire(t *testing.T) {
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), answersPreview(pinnedAnswer()))
	c := NewClient(pipe(t, serverOf(revisionProvider{p})))
	ctx, in, _ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID, in.ExpectedDescriptor = "", nil
	wire, err := resourcev2.ToProtoActionRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	wire.ExpectedRevision = new(strings.Repeat("r", 1<<20))
	wire.DryRun = true
	_, err = rawRequest(ctx, t, c, wire, "actionPreview,actionRevision")
	if resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("got %v, want RESOURCE_LIMIT", err)
	}
}
