package plugin

import (
	"context"
	"encoding/hex"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// previewTestProvider answers a dry run through PreviewAction. Its write handlers are
// preparedActionProvider's, which count every run in executions: a dry run that
// reaches one is the failure these tests look for.
type previewTestProvider struct {
	preparedActionProvider

	previews atomic.Int32
	preview  previewHandler
}

// previewHandler is the answer a test gives to a dry run.
type previewHandler = func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error)

func (p *previewTestProvider) PreviewAction(
	ctx context.Context, in resourcev2.ActionRequest,
) (sdkaction.Preview, error) {
	p.previews.Add(1)
	return p.preview(ctx, in)
}

func newPreviewProvider(d sdkaction.Descriptor, answer previewHandler) *previewTestProvider {
	return &previewTestProvider{preparedActionProvider: preparedActionProvider{descriptor: d}, preview: answer}
}

// requirePreviews fails unless the provider answered exactly this many previews and never ran an action. A dry run
// that reaches a write handler is the failure these tests look for, so each of them ends by counting.
func requirePreviews(t *testing.T, p *previewTestProvider, previews int32) {
	t.Helper()
	if gotPreviews, gotRuns := p.previews.Load(), p.executions.Load(); gotPreviews != previews || gotRuns != 0 {
		t.Fatalf("the provider saw %d previews and %d runs, want %d and 0", gotPreviews, gotRuns, previews)
	}
}

func previewTestDescriptor(scope sdkaction.Scope) sdkaction.Descriptor {
	d := preparedDescriptor(scope, false)
	d.Effect, d.Preview = sdkaction.EffectWrite, sdkaction.PreviewDryRun
	return d
}

func previewTestAnswer() sdkaction.Preview {
	return sdkaction.Preview{
		Changes:  []sdkaction.Change{{Path: "/revision", Op: sdkaction.ChangeReplace, Before: "1", After: "2"}},
		Warnings: []string{"Takes effect at once."},
		Blockers: []string{},
	}
}

func answersPreview(p sdkaction.Preview) previewHandler {
	return func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) { return p, nil }
}

// rawDryRun sends the request as a dry run on the finite lane, as a caller that skips the client would: with the
// announcement given, and not the client's own.
func rawDryRun(
	ctx context.Context, t *testing.T, c *Client, in resourcev2.ActionRequest, announced string,
) (*resourcepb.Response, error) {
	t.Helper()
	p, err := resourcev2.ToProtoActionRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	p.DryRun = true
	return rawRequest(ctx, t, c, p, announced)
}

// rawRequest sends a wire request on the finite lane with the announcement given.
func rawRequest(
	ctx context.Context, t *testing.T, c *Client, p *resourcepb.ActionInput, announced string,
) (*resourcepb.Response, error) {
	t.Helper()
	var err error
	if announced != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, announced)
	}
	if ctx, err = outgoingSession(ctx); err != nil {
		t.Fatal(err)
	}
	out := &resourcepb.Response{}
	e := &envelope{message: out}
	err = c.conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName,
		&resourcepb.Request{Version: contract.ResourceWire, Operation: &resourcepb.Request_Action{Action: p}}, e,
		grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes))
	if err == nil {
		err = e.err
	}
	return out, domainErrorOrNil(err)
}

func domainErrorOrNil(err error) error {
	if err == nil {
		return nil
	}
	return domainError(err)
}

func TestPreviewIsOneRPCAndNeverReachesAction(t *testing.T) {
	for _, scope := range []sdkaction.Scope{
		sdkaction.ScopeInstance, sdkaction.ScopeType, sdkaction.ScopeConnection, sdkaction.ScopePlugin,
	} {
		t.Run(string(scope), func(t *testing.T) { previewIsOneRPC(t, scope) })
	}
}

func previewIsOneRPC(t *testing.T, scope sdkaction.Scope) {
	p := newPreviewProvider(previewTestDescriptor(scope), answersPreview(previewTestAnswer()))
	var calls preparedRPCs
	s := calls.server()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	base, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
	defer cancel()
	ctx, in, typ := discoverPreparedAction(t, base, c, p.descriptor)
	in.OperationID = ""
	discovery := preparedCalls{unary: 2, features: 1}
	if scope != sdkaction.ScopePlugin {
		discovery.unary++ // The catalog is observed only for routed scopes.
	}
	calls.assertCalls(t, discovery)

	got, err := c.PreviewActionPrepared(ctx, in, typ)
	if err != nil || !reflect.DeepEqual(got, previewTestAnswer()) {
		t.Fatalf("preview = %+v, %v, want %+v", got, err, previewTestAnswer())
	}
	calls.assertCalls(t, preparedCalls{unary: 1, finite: 1})
	requirePreviews(t, p, 1)

	// The cold call discovers first, then sends one dry run.
	in.ExpectedDescriptor = nil
	if got, err = c.PreviewAction(ctx, in); err != nil || !reflect.DeepEqual(got, previewTestAnswer()) {
		t.Fatalf("cold preview = %+v, %v", got, err)
	}
	requirePreviews(t, p, 2)
}

// A dry run reaches the provider's PreviewAction and nothing else: the write handlers of preparedActionProvider count
// their runs, and the count stays zero however many dry runs are sent.
func TestPreviewNeverCallsAnyOtherProviderMethod(t *testing.T) {
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), answersPreview(sdkaction.Preview{}))
	c := NewClient(pipe(t, serverOf(p)))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID = ""
	for range 3 {
		if _, err := c.PreviewActionPrepared(ctx, in, typ); err != nil {
			t.Fatal(err)
		}
	}
	requirePreviews(t, p, 3)
}

func serverOf(p resourcev2.Provider) *grpc.Server {
	s := grpc.NewServer()
	RegisterServer(s, p)
	return s
}

func TestPreviewWithoutTheTraitSendsNothing(t *testing.T) {
	// A provider with no PreviewAction does not state the trait, so the client has nothing to send a dry run to.
	p := &preparedActionProvider{descriptor: previewTestDescriptor(sdkaction.ScopeInstance)}
	var calls preparedRPCs
	s := calls.server()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID = ""
	calls.assertCalls(t, preparedCalls{unary: 3, features: 1})

	for name, preview := range map[string]func() error{
		"prepared": func() error { _, err := c.PreviewActionPrepared(ctx, in, typ); return err },
		"cold":     func() error { _, err := c.PreviewAction(ctx, in); return err },
	} {
		if err := preview(); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
			t.Fatalf("%s: got %v, want UNSUPPORTED", name, err)
		}
	}
	calls.assertCalls(t, preparedCalls{})
	if p.executions.Load() != 0 {
		t.Fatalf("the provider ran %d times", p.executions.Load())
	}
}

func TestPreviewOfAnActionThatDeclaresNoneSendsNothing(t *testing.T) {
	d := previewTestDescriptor(sdkaction.ScopeInstance)
	d.Preview = ""
	p := newPreviewProvider(d, answersPreview(sdkaction.Preview{}))
	var calls preparedRPCs
	s := calls.server()
	RegisterServer(s, p)
	c := NewClient(pipe(t, s))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, d)
	in.OperationID = ""
	calls.assertCalls(t, preparedCalls{unary: 3, features: 1})

	// The client refuses before any call.
	if _, err := c.PreviewActionPrepared(ctx, in, typ); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("got %v, want UNSUPPORTED", err)
	}
	calls.assertCalls(t, preparedCalls{})

	// A caller that skips the client is refused by the server, and the provider receives nothing.
	_, err := rawDryRun(ctx, t, c, in, thisSDKAnnounces)
	if resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("raw dry run: got %v, want UNSUPPORTED", err)
	}
	calls.assertCalls(t, preparedCalls{unary: 1, finite: 1})
	requirePreviews(t, p, 0)
}

// A dry run from a caller that did not announce actionPreview is refused: the trait was never stated to it.
func TestADryRunNeedsTheAnnouncement(t *testing.T) {
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), answersPreview(sdkaction.Preview{}))
	c := NewClient(pipe(t, serverOf(p)))
	ctx, in, _ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID = ""
	for _, announced := range []string{"", "preparedActions,actionCancellation,actionReceipts", "actionPreviewV2"} {
		if _, err := rawDryRun(ctx, t, c, in, announced); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
			t.Fatalf("announced %q: got %v, want UNSUPPORTED", announced, err)
		}
	}
	requirePreviews(t, p, 0)
	out, err := rawDryRun(ctx, t, c, in, "actionPreview")
	if err != nil || len(out.GetPreviewJson()) == 0 {
		t.Fatalf("a host that announced it: %v, %v", out, err)
	}
}

func TestADryRunCarriesNoOperationID(t *testing.T) {
	p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), answersPreview(sdkaction.Preview{}))
	c := NewClient(pipe(t, serverOf(p)))
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
	in.OperationID = "preview-run"
	if _, err := c.PreviewActionPrepared(ctx, in, typ); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("client: got %v, want INVALID_REQUEST", err)
	}
	if _, err := rawDryRun(ctx, t, c, in, thisSDKAnnounces); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("server: got %v, want INVALID_REQUEST", err)
	}
	requirePreviews(t, p, 0)
}

// rawDryRunStream opens the stream lane with a request that carries dry_run, as a caller that skips the client would,
// and returns how the stream ended.
func rawDryRunStream(ctx context.Context, t *testing.T, c *Client, in resourcev2.ActionRequest) error {
	t.Helper()
	input, err := resourcev2.ToProtoActionRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	input.DryRun = true
	ctx, err = outgoingSession(metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, thisSDKAnnounces))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := c.conn.NewStream(ctx, &resourcepb.ResourceAncillary_ServiceDesc.Streams[1],
		resourcepb.ResourceAncillary_StreamAction_FullMethodName,
		grpc.MaxCallRecvMsgSize(MaxWireBytes), grpc.MaxCallSendMsgSize(MaxWireBytes))
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SendMsg(&resourcepb.ActionStreamRequest{Version: contract.ResourceWire, Action: input}); err != nil {
		t.Fatal(err)
	}
	if err = stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	for err == nil {
		err = stream.RecvMsg(&envelope{message: &resourcepb.ActionStreamEvent{}})
	}
	return domainError(err)
}

// A stream that carried dry_run would run the action. The stream lane refuses it before the provider.
func TestAStreamCannotBeADryRun(t *testing.T) {
	d := preparedDescriptor(sdkaction.ScopeInstance, true)
	p := newPreviewProvider(d, answersPreview(sdkaction.Preview{}))
	c := NewClient(pipe(t, serverOf(p)))
	ctx, in, _ := discoverPreparedAction(t, t.Context(), c, d)
	in.OperationID = ""
	if err := rawDryRunStream(ctx, t, c, in); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("the stream ended with %v, want INVALID_REQUEST", err)
	}
	requirePreviews(t, p, 0)
}

func TestPreviewFailuresAreNeverUnknownOutcomes(t *testing.T) {
	tooMany := sdkaction.Preview{Changes: make([]sdkaction.Change, sdkaction.MaxPreviewChanges+1)}
	for i := range tooMany.Changes {
		tooMany.Changes[i] = sdkaction.Change{Path: "/a", Op: sdkaction.ChangeReplace}
	}
	badPath := sdkaction.Preview{Changes: []sdkaction.Change{{Path: "spec", Op: sdkaction.ChangeAdd}}}
	unreachable := func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) {
		return sdkaction.Preview{}, resourcev2.NewError("UNAVAILABLE", "The backend is unreachable.")
	}
	for _, tc := range []struct {
		name   string
		answer previewHandler
		code   string
	}{
		{"provider error", unreachable, "UNAVAILABLE"},
		{"preview over its bounds", answersPreview(tooMany), "INTERNAL"},
		{"preview with a bad path", answersPreview(badPath), "INTERNAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPreviewProvider(previewTestDescriptor(sdkaction.ScopeInstance), tc.answer)
			c := NewClient(pipe(t, serverOf(p)))
			ctx, in, typ := discoverPreparedAction(t, t.Context(), c, p.descriptor)
			in.OperationID = ""
			got, err := c.PreviewActionPrepared(ctx, in, typ)
			if resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
			if actionoutcome.IsUnknown(err) {
				t.Fatalf("a preview wrote nothing, but its failure is an unknown outcome: %v", err)
			}
			if !reflect.DeepEqual(got, sdkaction.Preview{}) {
				t.Fatalf("a failed preview returned %+v", got)
			}
		})
	}
}

// previewDocument is a preview document with the given changes and warnings, as a hostile plugin could send it.
func previewDocument(changes, warnings string) []byte {
	return []byte(`{"changes":[` + changes + `],"warnings":[` + warnings + `],"blockers":[]}`)
}

// A hostile plugin cannot hand the host a preview that breaks its bounds: the wire refuses it before it is decoded.
func TestPreviewJSONIsAdmittedAtTheWire(t *testing.T) {
	response := (&resourcepb.Response{}).ProtoReflect().Descriptor()
	frame := func(raw []byte) []byte {
		version := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), uint64(contract.ResourceWire))
		return protowire.AppendBytes(protowire.AppendTag(version, 8, protowire.BytesType), raw)
	}
	valid, err := previewTestAnswer().MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateWire(frame(valid), response); err != nil {
		t.Fatal(err)
	}
	manyChanges := strings.TrimSuffix(strings.Repeat(`{"path":"/a","op":"add"},`, 65), ",")
	overBudget := `"` + strings.Repeat("w", 33<<10) + `"`
	for name, tc := range map[string]struct {
		raw  []byte
		code string
	}{
		"empty":            {nil, "INVALID_REQUEST"},
		"null":             {[]byte(`null`), "INVALID_REQUEST"},
		"not an object":    {[]byte(`[]`), "INVALID_REQUEST"},
		"missing list":     {[]byte(`{"changes":[],"warnings":[]}`), "INVALID_REQUEST"},
		"unknown member":   {[]byte(`{"changes":[],"warnings":[],"blockers":[],"x":1}`), "INVALID_REQUEST"},
		"bad change":       {previewDocument(`{"path":"a","op":"add"}`, ""), "INVALID_REQUEST"},
		"over the budget":  {previewDocument("", overBudget), "RESOURCE_LIMIT"},
		"too many changes": {previewDocument(manyChanges, ""), "RESOURCE_LIMIT"},
	} {
		if got := resourcev2.ErrorCode(ValidateWire(frame(tc.raw), response)); got != tc.code {
			t.Errorf("%s: got %s, want %s", name, got, tc.code)
		}
	}
}

// The dry run on the wire is field 8 of ActionInput, and its answer is field 8 of Response: a golden of the bytes, so
// that a renumbering is a visible change. Both are additive and negotiated by actionPreview, so the resource wire
// keeps its number: a plugin that predates the field refuses it as unknown, and a host that predates the arm never
// asks.
func TestPreviewWireGolden(t *testing.T) {
	marshal := proto.MarshalOptions{Deterministic: true}
	request, err := marshal.Marshal(&resourcepb.Request{
		Version:   contract.ResourceWire,
		Operation: &resourcepb.Request_Action{Action: &resourcepb.ActionInput{Action: "scale", DryRun: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(request); got != "08053a091a057363616c654001" {
		t.Fatalf("dry run request = %s", got)
	}
	response, err := marshal.Marshal(&resourcepb.Response{
		Version: contract.ResourceWire, Result: &resourcepb.Response_PreviewJson{PreviewJson: []byte("{}")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(response); got != "080542027b7d" {
		t.Fatalf("preview response = %s", got)
	}
}

// announcingHost is a host as a plugin hears it: the extension traits it announced, which the plugin answers by
// stating its own.
type announcingHost struct {
	name      string
	announced []string
	asked     bool // Whether the announcement names actionPreview.
}

func announcingHosts() []announcingHost {
	return []announcingHost{
		{"a host that announces nothing", nil, false},
		{"a host that announces an empty list", []string{""}, false},
		{"a host of SDK v0.45", []string{v037Announces + ",preparedActions,actionReceipts"}, false},
		{"a host that announces it", []string{"actionPreview"}, true},
		{"a host that announces it among others", []string{"actionReceipts, actionPreview"}, true},
		{"a host that announces it on a second header", []string{"actionReceipts", "actionPreview"}, true},
		{"this SDK's client", []string{thisSDKAnnounces}, true},
	}
}

// requireTraitsStated fails unless the plugin stated actionPreview to the host exactly when the host asked for it and
// the provider answers a dry run, and what it stated is a list that the host's own validator reads.
func requireTraitsStated(t *testing.T, conn grpc.ClientConnInterface, host announcingHost, previews bool) {
	t.Helper()
	told := rawFeatures(t, conn, host.announced...)
	if got := slices.Contains(told, resourcev2.FeatureActionPreview); got != (host.asked && previews) {
		t.Errorf("%s was told %v: stated = %v", host.name, told, got)
	}
	if err := resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: told}); err != nil {
		t.Errorf("%s was told a list ValidateFeatures refuses: %v", host.name, err)
	}
}

// actionPreview is an extension trait, never part of the frozen baseline: a plugin states it only to a host that
// announced it, and only when its provider answers a dry run.
func TestActionPreviewIsStatedOnlyToAHostThatAnnouncesItForAProviderThatPreviews(t *testing.T) {
	descriptor := previewTestDescriptor(sdkaction.ScopeInstance)
	previewing := newPreviewProvider(descriptor, answersPreview(sdkaction.Preview{}))
	plain := &preparedActionProvider{descriptor: descriptor}
	for _, tc := range []struct {
		name     string
		provider resourcev2.Provider
		previews bool
	}{
		{"a provider that previews", previewing, true},
		{"a provider that does not", plain, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := pipe(t, serverOf(tc.provider))
			for _, host := range announcingHosts() {
				requireTraitsStated(t, conn, host, tc.previews)
			}
			got, err := NewClient(conn).Features(t.Context())
			if err != nil || got.Has(resourcev2.FeatureActionPreview) != tc.previews {
				t.Fatalf("this SDK's client was told %v, %v: want actionPreview = %v", got.Traits, err, tc.previews)
			}
		})
	}
}

func TestTheClientAnnouncesActionPreview(t *testing.T) {
	md, _ := metadata.FromOutgoingContext(announceFeatureExtensions(context.Background()))
	values := md.Get(featureExtensionsMetadata)
	if len(values) != 1 || !slices.Contains(strings.Split(values[0], ","), string(resourcev2.FeatureActionPreview)) {
		t.Fatalf("the client announced %v", values)
	}
	if slices.Contains(baselineFeatures, resourcev2.FeatureActionPreview) {
		t.Fatal("the frozen baseline holds actionPreview: a host that predates it would refuse its plugin")
	}
}
