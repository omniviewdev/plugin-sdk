package compat_test

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
)

// newWrites is a plugin that has only the new handlers.
func newWrites(t *testing.T) string {
	t.Helper()
	representation := resourcev2.Representation{ID: "native", Revision: "1"}
	stored := func(id string) resourcev2.RunReport {
		return resourcev2.Stored(resourcev2.Record{
			Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{ID: id}},
			Body: resourcev2.Value{
				Kind: "map",
			}, Representation: representation, Coverage: resourcev2.Coverage{Kind: "complete"},
		})
	}
	type create = func(context.Context, *struct{}, resourcev2.WriteRequest) (resourcev2.RunReport, error)
	answers := func(r resourcev2.RunReport) create {
		return func(_ context.Context, _ *struct{}, in resourcev2.WriteRequest) (resourcev2.RunReport, error) {
			if in.Followed {
				return resourcev2.RunReport{}, errors.New("an old host cannot follow")
			}
			return r, nil
		}
	}
	facts := func(n resourcev2.Naming) resourcev2.CreateFacts {
		return resourcev2.CreateFacts{
			Naming:      n,
			Overwrites:  resourcev2.No,
			AnswersOnce: resourcev2.No,
			Effects:     resourcev2.NoEffects(),
		}
	}
	mutate := func(_ context.Context, _ *struct{}, in resourcev2.MutationRequest) (resourcev2.Record, error) {
		return resourcev2.Record{
			Reference:      in.Reference,
			Body:           resourcev2.Value{Kind: "map"},
			Representation: representation,
			Coverage:       resourcev2.Coverage{Kind: "complete"},
		}, nil
	}
	going := resourcev2.Going(resourcev2.Handle{Format: 1, Data: []byte("x")}, resourcev2.RunStatus{})
	overwrites := facts(resourcev2.NamedByPerson)
	overwrites.Overwrites = resourcev2.Yes
	registrations := []resourcev2.Registration[struct{}]{
		{Type: "named", Create: answers(stored("x")), CreateFacts: facts(resourcev2.NamedByPerson), Mutate: mutate},
		{
			Type:        "serverNamed",
			Create:      answers(stored("made-7")),
			CreateFacts: facts(resourcev2.NamedByBackend),
			Mutate:      mutate,
		},
		{Type: "overwrites", Create: answers(stored("x")), CreateFacts: overwrites, Mutate: mutate},
		{Type: "goesOn", Create: answers(going), CreateFacts: facts(resourcev2.NamedByEither), Mutate: mutate},
	}
	controller, err := resourcev2.NewController(resourcev2.Config[struct{}]{
		Registrations: registrations,
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			out := resourcev2.Catalog{
				Provider: "compat",
				Revision: "1",
				Coverage: resourcev2.Coverage{Kind: "complete"},
			}
			for _, r := range registrations {
				typ := resourcev2.ResourceType{
					Type:                  r.Type,
					Representations:       []resourcev2.Representation{representation},
					DefaultRepresentation: "native",
				}
				for _, op := range []resourcev2.Operation{
					resourcev2.OperationCreate, resourcev2.OperationMutationUpdate, resourcev2.OperationDelete,
				} {
					typ.Capabilities = append(
						typ.Capabilities,
						resourcev2.Capability{Operation: op, Scope: resourcev2.QueryScope{}},
					)
				}
				out.Types = append(out.Types, typ)
			}
			return out, nil
		},
	})
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer(resourceplugin.ServerOptions()...)
	resourceplugin.RegisterServer(server, controller)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}

// What a host of an older release, built as it was, reads of a plugin whose creates go by the new handler; and what a
// new host is told by an older plugin.
func TestWritesAcrossReleases(t *testing.T) {
	const reads = `named create: record "x", error "", unknown false
named update: record "x", error "", unknown false
named delete: record "x", error "", unknown false
serverNamed create: record "", error "UNSUPPORTED", unknown false
serverNamed update: record "x", error "", unknown false
serverNamed delete: record "x", error "", unknown false
goesOn create: record "", error "PARTIAL_RESULT", unknown true
goesOn update: record "x", error "", unknown false
goesOn delete: record "x", error "", unknown false
overwrites create: record "", error "UNSUPPORTED", unknown false
overwrites update: record "x", error "", unknown false
overwrites delete: record "x", error "", unknown false
`
	for _, release := range []string{"v0.73.0", "v0.82.0", "v0.86.0"} {
		t.Run(release, func(t *testing.T) {
			program := build(t, release+".mod")
			out, err := exec.CommandContext(t.Context(), program, "write", newWrites(t)).CombinedOutput()
			require.NoError(t, err, "%s", out)
			require.Equal(t, reads, string(out))

			conn, err := grpc.NewClient(
				serveRelease(t, program),
				grpc.WithTransportCredentials(insecure.NewCredentials()),
			)
			require.NoError(t, err)
			defer conn.Close()
			c := resourceplugin.NewClient(conn)
			catalog, err := c.Catalog(
				t.Context(),
				resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}},
			)
			require.NoError(t, err)
			ctx := resourcev2.WithCatalogRevision(t.Context(), catalog.Revision)
			head := resourcev2.WriteHead{
				Route: resourcev2.AccessRoute{Connection: "one"},
				RunID: resourcev2.NewRunID(),
				Verb:  "create",
				Target: resourcev2.TypeActionTarget{
					Provider:  "compat",
					Authority: "h",
					Type:      "thing",
					Scope:     resourcev2.QueryScope{},
				},
			}
			_, err = c.Write(ctx, resourcev2.WriteRequest{WriteHead: head})
			require.True(t, resourcev2.IsWriteRefused(err), "%v", err)
			answer, err := c.ObserveRun(ctx, resourcev2.RunRef{WriteHead: head})
			require.NoError(t, err)
			require.Equal(t, resourcev2.PausedUnreadable, answer.Paused)
		})
	}
}
