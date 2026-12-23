package contractgen_test

import (
	"context"
	"encoding/json"
	"net"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/activity"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
)

// memberNames is every member name in a JSON document, at any depth, in order and once each.
func memberNames(t *testing.T, document []byte) []string {
	t.Helper()
	var value any
	require.NoError(t, json.Unmarshal(document, &value))
	seen := map[string]bool{}
	var walk func(any)
	walk = func(node any) {
		switch n := node.(type) {
		case map[string]any:
			for name, child := range n {
				seen[name] = true
				walk(child)
			}
		case []any:
			for _, child := range n {
				walk(child)
			}
		}
	}
	walk(value)
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// memberOf is the member name of a prop item: the name after the last dot of the part before the first colon.
func memberOf(key string) string {
	head, _, _ := strings.Cut(strings.TrimPrefix(key, "prop:"), ":")
	return head[strings.LastIndex(head, ".")+1:]
}

// unkeyed is the member names that no item has.
func unkeyed(items, names []string) []string {
	have := map[string]bool{}
	for _, item := range items {
		have[memberOf(item)] = true
	}
	var missing []string
	for _, name := range names {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

// answering is a Reporter that answers every report with one full record.
type answering struct {
	activity.Reporter
	record activity.Record
}

func (a answering) BeginTask(context.Context, activity.BeginTaskRequest) (activity.Record, error) {
	return a.record, nil
}

func (a answering) ReportTask(context.Context, activity.ReportTaskRequest) (activity.Record, error) {
	return a.record, nil
}

func (a answering) FinishTask(context.Context, activity.FinishTaskRequest) (activity.Record, error) {
	return a.record, nil
}

func (a answering) PublishMessage(context.Context, activity.Spec) (activity.Record, error) {
	return a.record, nil
}

func (a answering) UpsertAlert(context.Context, activity.AlertRequest) (activity.Record, error) {
	return a.record, nil
}

func (a answering) ResolveAlert(context.Context, activity.ResolveAlertRequest) (activity.Record, error) {
	return a.record, nil
}

// The real client writes each request, the real server decodes it and writes the reply: every member that is on the
// wire, in a request of each operation and in the reply, has a key in the field it travels in, each request is the
// shape of one of the types the table lists, and the reply has none of what it leaves out. A member added to a request
// type, or a type the transport sends that the table does not list, shows here; so does a reply that gains a member
// the index does not say.
func TestActivityWireMembersAllHaveKeys(t *testing.T) {
	data := resourcev2.Value{Kind: "string", String: "rolled out"}
	record := activity.Record{
		ID: "task-1", Revision: 9, Source: activity.Source{PluginID: "p", ConnectionID: "c"}, Kind: "task",
		Severity: "success", CreatedAt: "2026-12-09T10:00:00Z", UpdatedAt: "2026-12-09T10:00:05Z",
		ObservedAt: "2026-12-09T10:00:04Z", FinishedAt: "2026-12-09T10:00:05Z", ParentID: "parent",
		Presentation: resourcev2.ActivityPresentation{Title: "Restart"},
		Task: &activity.Task{
			State: "unknown", Cancellation: "stop", CancelEffect: "detach", UnknownReason: "observation-lost",
		},
		Alert: &activity.Alert{Key: "k", State: "open", Occurrences: 2},
		Action: &activity.ActionPin{
			ID: "restart", Label: "Restart", Streaming: true, Effect: sdkaction.EffectWrite, Scope: "instance",
			Digest: strings.Repeat("a", 64),
		},
		Data: &data, Visibility: activity.Visibility{Read: true},
	}
	var payloads, replies [][]byte
	capture := func(ctx context.Context, request any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		response, err := handler(ctx, request)
		report, isRequest := request.(*pb.ReportRequest)
		reply, isReply := response.(*pb.ReportResponse)
		if isRequest && isReply && err == nil {
			payloads = append(payloads, report.GetPayload())
			replies = append(replies, reply.GetRecord())
		}
		return response, err
	}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(grpc.UnaryInterceptor(capture))
	activity.RegisterServer(server, answering{record: record})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///activity",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	binding := &activity.Binding{}
	require.NoError(t, binding.Bind(conn))
	t.Cleanup(func() { _ = binding.Close() })

	ctx := t.Context()
	spec := activity.Spec{
		Presentation: resourcev2.ActivityPresentation{Title: "Restart"}, Severity: "info", ParentID: "parent",
	}
	timestamp := "2026-12-09T10:00:00Z"
	for _, call := range []func() error{
		func() error {
			_, callErr := binding.BeginTask(ctx,
				activity.BeginTaskRequest{Spec: spec, Cancellation: "stop", OnCancel: func() {}})
			return callErr
		},
		func() error { _, callErr := binding.PublishMessage(ctx, spec); return callErr },
		func() error {
			_, callErr := binding.ReportTask(ctx, activity.ReportTaskRequest{
				ID: "task-1", Presentation: spec.Presentation, State: "running", ObservedAt: timestamp, Data: &data,
			})
			return callErr
		},
		func() error {
			_, callErr := binding.FinishTask(ctx, activity.FinishTaskRequest{
				ID: "task-1", State: "succeeded", Presentation: &spec.Presentation, Data: &data,
			})
			return callErr
		},
		func() error {
			_, callErr := binding.UpsertAlert(ctx, activity.AlertRequest{Spec: spec, Key: "k", ObservedAt: timestamp})
			return callErr
		},
		func() error {
			_, callErr := binding.ResolveAlert(ctx, activity.ResolveAlertRequest{Key: "k", ObservedAt: timestamp})
			return callErr
		},
	} {
		require.NoError(t, call())
	}
	require.Len(t, payloads, 6, "each operation went over the wire")

	requestItems, err := contractgen.JSONFieldItems("omniview.activity.v1.ReportRequest.payload")
	require.NoError(t, err)
	roots := fieldRoots(t, "omniview.activity.v1.ReportRequest.payload")
	for _, payload := range payloads {
		require.Empty(t, unkeyed(requestItems, memberNames(t, payload)), "a request member has no key: %s", payload)
		require.True(t, slices.ContainsFunc(roots, func(root reflect.Type) bool {
			shape, ok := jsonshape.ShapeOf(root)
			return ok && jsonshape.Conforms(shape, payload) == nil
		}), "no mapped type is what this request is: %s", payload)
	}

	replyItems, err := contractgen.JSONFieldItems("omniview.activity.v1.ReportResponse.record")
	require.NoError(t, err)
	for _, reply := range replies {
		require.Empty(t, unkeyed(replyItems, memberNames(t, reply)), "a reply member has no key: %s", reply)
		var top map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(reply, &top))
		for _, left := range []string{"finishedAt", "action", "data"} {
			require.NotContains(t, top, left, "the reply leaves it out")
		}
		require.NotContains(t, string(top["task"]), "cancelEffect", "the reply leaves it out")
	}
	for _, left := range []string{"finishedAt", "action", "data"} {
		require.NotContains(t, replyItems, "prop:activity.replyRecord."+left+":string")
		require.False(t, slices.ContainsFunc(replyItems, func(item string) bool {
			return strings.HasPrefix(item, "prop:activity.replyRecord."+left+":")
		}), "the reply's items do not have %s", left)
	}
	require.False(t, slices.ContainsFunc(replyItems, func(item string) bool {
		return strings.HasPrefix(item, "prop:activity.replyTask.cancelEffect:")
	}), "the reply's task has no cancelEffect")
	require.Contains(t, replyItems, "prop:activity.replyRecord.task:activity.replyTask:optional")
}

// fieldRoots are the Go types a field of the table holds.
func fieldRoots(t *testing.T, field string) []reflect.Type {
	t.Helper()
	for _, entry := range contractgen.JSONFields() {
		if entry.Field == field {
			roots, err := entry.FieldRoots()
			require.NoError(t, err)
			return roots
		}
	}
	require.FailNow(t, "no field "+field)
	return nil
}

// The check is sharp: a member name with no key is found, and the names of members that are there are not.
func TestUnkeyedFindsAMemberWithNoKey(t *testing.T) {
	items := []string{"prop:a.B.known:string", "prop:a.B.other:string:optional", "prop:a.B.@:string"}
	require.Equal(t, []string{"missing"}, unkeyed(items, []string{"known", "missing", "other"}))
	require.Equal(t, "known", memberOf("prop:a.B.known:string"))
	require.Equal(t, "known", memberOf("prop:pkg/x.T.known:[]y.Z:optional"))
}
