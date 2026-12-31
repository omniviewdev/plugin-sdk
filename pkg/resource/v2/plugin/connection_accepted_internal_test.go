package plugin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// followingConnections is a plugin whose connection reaches at, and that follows it from another system only on a
// person's answer. asked are the answers that its starts got, and whether the host hands them on.
type followingConnections struct {
	was, at string
	asked   []string
}

func (f *followingConnections) serve(t *testing.T) grpc.ClientConnInterface {
	t.Helper()
	moved := func() error { return errors.Join(resourcev2.NewReplaced(f.at), errors.New("cleanup")) }
	controller := connectionsThatCreateAndCheck(t, func(ctx context.Context) error {
		accepted, asks := resourcev2.AcceptedTarget(ctx)
		if !asks {
			accepted = "not handed on"
		}
		f.asked = append(f.asked, accepted)
		if f.at != f.was && accepted != f.at {
			return moved()
		}
		f.was = f.at
		return nil
	}, func(context.Context) error {
		if f.at != f.was {
			return moved()
		}
		return nil
	})
	s := grpc.NewServer()
	RegisterServer(s, controller)
	return pipe(t, s)
}

func startsWith(ctx context.Context, client *Client, accepted string) error {
	_, err := client.StartConnection(resourcev2.WithAcceptedTarget(ctx, accepted), "a")
	return err
}

func TestTheAnswerOfAPersonReachesTheStartWithWhatItWasGivenFor(t *testing.T) {
	plugin := &followingConnections{was: "sha256:one", at: "sha256:one"}
	client := NewClient(plugin.serve(t))
	client.Announce(resourcev2.FeatureConnectionAccepted)
	require.NoError(t, startsWith(t.Context(), client, ""))

	plugin.at = "sha256:two"
	status, err := client.CheckConnection(t.Context(), "a")
	require.Equal(t, "RESET_REQUIRED", resourcev2.ErrorCode(err))
	require.Equal(t, "sha256:two", resourcev2.FoundTarget(err))
	require.NotContains(t, err.Error(), "sha256:two", "no log has it")
	require.Empty(t, status, "the token is in the error, and in nothing that is shown")

	_, err = client.StopConnection(t.Context(), "a")
	require.NoError(t, err)
	_, err = client.StartConnection(t.Context(), "a")
	require.Equal(t, "sha256:two", resourcev2.FoundTarget(err), "a start that nobody answered for says it too")

	plugin.at = "sha256:three"
	require.Equal(t, "sha256:three", resourcev2.FoundTarget(startsWith(t.Context(), client, "sha256:two")))
	require.NoError(t, startsWith(t.Context(), client, "sha256:three"))
	require.Equal(t, []string{"", "", "sha256:two", "sha256:three"}, plugin.asked)
}

// A host from before the trait, or one that does not say that it asks a person, is answered as always.
func TestAHostThatDoesNotAskIsSentNoToken(t *testing.T) {
	plugin := &followingConnections{was: "sha256:one", at: "sha256:two"}
	conn := plugin.serve(t)
	client := NewClient(conn)
	err := startsWith(t.Context(), client, "sha256:two")
	require.Equal(t, "RESET_REQUIRED", resourcev2.ErrorCode(err))
	require.Empty(t, resourcev2.FoundTarget(err))
	features, err := client.Features(t.Context())
	require.NoError(t, err)
	require.NotContains(t, features.Traits, resourcev2.FeatureConnectionAccepted)

	host := rawClient{conn: conn, announced: []string{withDuties}}
	_, err = resourcepb.NewResourceProviderClient(conn).Call(host.context(t), connectionRequest("start", "a"))
	require.Equal(t, "RESET_REQUIRED", resourcev2.ErrorCode(domainError(err)))
	require.NotContains(t, err.Error(), "sha256:two")
	require.Equal(t, []string{"not handed on", "not handed on"}, plugin.asked)
}

// connectionCatcher keeps the answer that a connection request carries, and serves none.
type connectionCatcher struct {
	grpc.ClientConnInterface
	accepted string
}

func (c *connectionCatcher) Invoke(_ context.Context, _ string, args, _ any, _ ...grpc.CallOption) error {
	request, _ := args.(*resourcepb.Request)
	c.accepted = request.GetConnection().GetAccepted()
	return errors.New("not served")
}

// A plugin from before the field refuses a request that holds it.
func TestAPluginThatDoesNotStateItIsSentNoAnswer(t *testing.T) {
	sent := &connectionCatcher{}
	client := NewClient(sent)
	client.Announce(resourcev2.FeatureConnectionAccepted)
	client.features.Store(&resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.FeatureConnections}})
	require.Error(t, startsWith(t.Context(), client, "sha256:two"))
	require.Empty(t, sent.accepted)

	client.features.Store(&resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.FeatureConnectionAccepted}})
	require.Error(t, startsWith(t.Context(), client, "sha256:two"))
	require.Equal(t, "sha256:two", sent.accepted)
	_, err := client.CheckConnection(resourcev2.WithAcceptedTarget(t.Context(), "sha256:two"), "a")
	require.Error(t, err)
	require.Empty(t, sent.accepted, "a check is no start")
}

func TestATokenThatIsNotOneIsNotSaid(t *testing.T) {
	longest := strings.Repeat("a", types.MaxConnectionTargetBytes)
	require.Equal(t, longest, resourcev2.FoundTarget(resourcev2.NewReplaced(longest)))
	// Said as the plain RESET_REQUIRED of a start, nobody would be asked, and the author would see nothing.
	for _, found := range []string{"", longest + "a", "of alice", "a\nb", "ü", "a\x7f"} {
		err := resourcev2.NewReplaced(found)
		require.Equal(t, "INTERNAL", resourcev2.ErrorCode(err))
		require.Empty(t, resourcev2.FoundTarget(err))
	}
	require.Empty(t, resourcev2.FoundTarget(nil))
	require.Empty(t, resourcev2.FoundTarget(resourcev2.NewError("RESET_REQUIRED", "")))
}

// Every trait that a host can announce fits in what a plugin reads of an announcement: a longer one is read as none.
func TestAHostThatAnnouncesEverythingIsRead(t *testing.T) {
	names := make([]string, 0, len(extensionFeatures)+len(dutyFeatures))
	for _, trait := range append(append([]resourcev2.Feature{}, extensionFeatures...), dutyFeatures...) {
		names = append(names, string(trait))
	}
	require.LessOrEqual(t, len(strings.Join(names, ",")), maxFeatureExtensionsBytes)
}

// The account that a status names (Lifecycle.Reached) is that of the client that the start after the answer made, and a
// start that still asks names none.
func TestTheStartAfterTheAnswerSaysTheAccountOfItsClient(t *testing.T) {
	was, at := "one", "one"
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{}, nil
		},
		Lifecycle: &resourcev2.Lifecycle[string]{
			LoadConnections: func(context.Context) ([]types.Connection, error) {
				return []types.Connection{{ID: "a"}}, nil
			},
			CreateClient: func(ctx context.Context, _ types.Connection) (*string, error) {
				account := at
				if accepted, _ := resourcev2.AcceptedTarget(ctx); account != was && accepted != "sha256:"+account {
					return nil, resourcev2.NewReplaced("sha256:" + account)
				}
				was = account
				return &account, nil
			},
			DestroyClient: func(context.Context, *string) error { return nil },
			Reached:       func(_ context.Context, account *string) (string, error) { return *account, nil },
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, controller.Close()) })
	_, err = controller.LoadConnections(t.Context())
	require.NoError(t, err)
	s := grpc.NewServer()
	RegisterServer(s, controller)
	client := NewClient(pipe(t, s))
	client.Announce(resourcev2.FeatureConnectionAccepted)

	status, err := client.StartConnection(t.Context(), "a")
	require.NoError(t, err)
	require.Equal(t, "one", status.Place)
	_, err = client.StopConnection(t.Context(), "a")
	require.NoError(t, err)

	at = "two"
	status, err = client.StartConnection(t.Context(), "a")
	require.Equal(t, "sha256:two", resourcev2.FoundTarget(err))
	require.Empty(t, status)

	status, err = client.StartConnection(resourcev2.WithAcceptedTarget(t.Context(), "sha256:two"), "a")
	require.NoError(t, err)
	require.Equal(t, "two", status.Place)
	require.Equal(t, types.PlaceReached, status.PlaceState)
	status, err = client.CheckConnection(t.Context(), "a")
	require.NoError(t, err)
	require.Equal(t, "two", status.Place)
}

// A deadline or a cancellation that is joined to what was found hides it from nobody: a host from before the name is
// answered the RESET_REQUIRED that it knows, and one that reads it gets the name.
func TestWhatWasFoundOutranksADeadlineThatIsJoinedToIt(t *testing.T) {
	for _, joined := range []error{context.DeadlineExceeded, context.Canceled} {
		controller := connectionsThatCreate(t, func(context.Context) error {
			return errors.Join(resourcev2.NewReplaced("sha256:two"), joined)
		})
		s := grpc.NewServer()
		RegisterServer(s, controller)
		client := NewClient(pipe(t, s))

		_, err := client.StartConnection(t.Context(), "a")
		require.Equal(t, "RESET_REQUIRED", resourcev2.ErrorCode(err))
		require.ErrorContains(t, err, "The connection reaches another system.")

		client.Announce(resourcev2.FeatureConnectionAccepted)
		_, err = client.StartConnection(t.Context(), "a")
		require.Equal(t, "RESET_REQUIRED", resourcev2.ErrorCode(err))
		require.Equal(t, "sha256:two", resourcev2.FoundTarget(err))
	}
}

// Check, answer, next start: a host that does not stop the connection between them has the answer taken all the same.
func TestAnAnswerIsTakenByAStartOverAClientThatStillRuns(t *testing.T) {
	plugin := &followingConnections{was: "sha256:one", at: "sha256:one"}
	client := NewClient(plugin.serve(t))
	client.Announce(resourcev2.FeatureConnectionAccepted)
	first := clientID(t, client.StartConnection)

	plugin.at = "sha256:two"
	_, err := client.CheckConnection(t.Context(), "a")
	require.Equal(t, "sha256:two", resourcev2.FoundTarget(err))
	status, err := client.StartConnection(resourcev2.WithAcceptedTarget(t.Context(), "sha256:two"), "a")
	require.NoError(t, err)
	require.NotEqual(t, first, status.ClientID)
	require.Equal(t, []string{"", "sha256:two"}, plugin.asked)
}
