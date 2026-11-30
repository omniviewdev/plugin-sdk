package credential //nolint:testpackage // Inspect actual SDK-owned receipt state, never its redacted formatting.

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestSourceRefusesContradictoryFactsAcrossNativeRestarts(t *testing.T) {
	f := newGenerationFixture(t)
	ctx := t.Context()
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, fixtureSourceRefs("scoped")))
	n, subscription := f.start(t, "scoped")
	get := func(s Source, accepted bool) {
		t.Helper()
		l, err := s.Get(ctx)
		if accepted {
			require.NoError(t, err)
			require.Equal(t, f.host.revision.Load(), l.Revision)
			require.NotEmpty(t, l.Material)
			l.Wipe()
		} else {
			requireNoClientLease(t, l, err)
		}
		awaitValue(t, f.host.gets, "host Get for receipt")
	}
	get(n.source, true) // The same handle and ACTIVE at the same revision agree.
	f.host.mu.Lock()
	f.host.handle = "conflicting-lease"
	f.host.mu.Unlock()
	get(n.source, false)
	f.host.mu.Lock()
	f.host.handle = ""
	f.host.mu.Unlock()
	get(n.source, true)

	f.host.revision.Store(2)
	subscription.updates <- Replacement{Revision: 2, Status: StatusRevoked}
	item, err := nextSourceReplacement(t, n.watch)
	require.NoError(t, err)
	require.Equal(t, Replacement{Revision: 2, Status: StatusRevoked}, item)
	get(n.source, false)
	watch, err := n.source.Watch(ctx)
	require.NoError(t, err)
	defer watch.Close()
	item, err = nextSourceReplacement(t, watch) // Independent subscription claims ACTIVE(2).
	wantFailure{code: codes.DataLoss}.host(t, err)
	require.Zero(t, item)
	item, err = nextSourceReplacement(t, watch)
	wantFailure{code: codes.DataLoss}.host(t, err)
	require.Zero(t, item, "local terminal cleanup does not change the error")
	awaitValue(t, f.host.streams, "conflicting subscription")
	_, err = f.controller.StopConnection(ctx, sourceConnection)
	require.NoError(t, err)
	_, err = f.controller.StartConnection(ctx, sourceConnection)
	require.Equal(t, codes.DataLoss, status.Code(err), "withdrawal belongs to the attachment, not the native client")
	awaitValue(t, f.host.gets, "restart Get at withdrawn revision")
	f.host.revision.Store(3)
	fresh, _ := f.start(t, "scoped")
	get(fresh.source, true)
}

func TestSourceReceiptCompatibility(t *testing.T) {
	for _, state := range []ReplacementStatus{StatusUnbound, StatusIssuing, StatusActive, StatusNeedsInteraction,
		StatusPendingApproval, StatusRefreshing, StatusExpired, StatusRevoking, StatusRevoked, StatusRevokeUnverified} {
		t.Run(string(state), func(t *testing.T) {
			eligible := state == StatusActive || state == StatusRefreshing
			for _, leaseFirst := range []bool{false, true} {
				var progress sourceProgress
				var handle leaseReceipt
				handle.handle[0] = 1
				if leaseFirst {
					require.True(t, progress.observeLocked(9, "", &handle.handle))
					require.Equal(t, eligible, progress.observeLocked(9, state, nil))
				} else {
					require.True(t, progress.observeLocked(9, state, nil))
					require.True(t, progress.observeLocked(9, state, nil), "independent equal snapshots agree")
				}
				require.Equal(t, eligible, progress.observeLocked(9, "", &handle.handle))
				require.True(t, progress.observeLocked(10, "", &handle.handle), "newer authorized delivery")
			}
		})
	}
}

func TestCallbackNativeLeaseConverterRequiresMaterialMode(t *testing.T) {
	// Call the native converter directly. Strict wire admission normally
	// rejects these variants earlier and would hide a broken second guard.
	for _, mode := range []string{"material", "identity", "injected", ""} {
		r := hostClientLeaseFrame(TypeBearer, 1)
		r.Envelope.DeliveryMode = mode
		lease, err := readLease(r)
		if mode == "material" {
			require.NoError(t, err)
			require.Equal(t, testMaterial(), lease.Material)
			lease.Wipe()
		} else {
			requireNoClientLease(t, lease, err)
		}
	}
}

func TestCallbackReceiverRejectsSourceReferenceAsLeaseHandle(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m := hostClientManager(t, TypeBearer)
	client := (hostClientPeer{unary: func(_ context.Context, _ string, in any) (any, error) {
		r := hostClientLeaseFrame(TypeBearer, 1)
		req, ok := in.(*pb.SourceRequest)
		if !ok {
			return nil, status.Errorf(codes.Internal, "expected SourceRequest, got %T", in)
		}
		source := req.GetSourceRef()
		switch string(source) {
		case "collision":
			r.Envelope.LeaseHandle = source
		case "source-parent":
			r.Envelope.ParentLeases = append(r.Envelope.ParentLeases, source)
		case "self-parent":
			r.Envelope.ParentLeases = append(r.GetEnvelope().GetParentLeases(), r.GetEnvelope().GetLeaseHandle())
		}
		return r, nil
	}}).client(t, clock, m)
	l, err := client.get(t.Context(), hostClientCursor(m, "distinct"))
	require.NoError(t, err)
	l.Wipe()
	for _, ref := range []string{"collision", "source-parent", "self-parent"} {
		l, err = client.get(t.Context(), hostClientCursor(m, ref))
		requireNoClientLease(t, l, err)
	}
}

func TestConcreteSourceDoesNotRetainLeaseMaterial(t *testing.T) {
	f := newGenerationFixture(t)
	require.NoError(t, f.client.AttachSources(t.Context(), sourceConnection, 1, fixtureSourceRefs("scope")))
	n, _ := f.start(t, "scope")
	first, err := n.source.Get(t.Context())
	require.NoError(t, err)
	second, err := n.source.Get(t.Context())
	require.NoError(t, err)
	defer second.Wipe()
	hasMaterial := func(root any) bool {
		return sourceGraphContains(reflect.ValueOf(root), []byte(canary), make(map[uintptr]bool))
	}
	require.True(t, hasMaterial(&first), "positive control sees the actual owned bytes")
	require.False(t, hasMaterial(n.source), "source must not even borrow its current caller's material")
	original := first.Material["token"]
	first.Wipe()
	require.Equal(t, make([]byte, len(canary)), original)
	require.False(t, hasMaterial(n.source), "a hidden second snapshot survives wiping the caller's lease")
	require.Equal(t, []byte(canary), second.Material["token"], "independent Get owns its bytes")
}

// Traverse the concrete source/attachment/cursor graph, including unexported
// maps and backing bytes. Stop at foreign context/transport internals and the
// separately owned manager and bind: those are not native lease caches.
func sourceGraphContains(v reflect.Value, needle []byte, seen map[uintptr]bool) bool {
	switch v.Kind() {
	case reflect.Interface:
		return sourceGraphContains(v.Elem(), needle, seen)
	case reflect.Pointer:
		if v.IsNil() || v.Type() == reflect.TypeFor[*Manager]() || v.Type() == reflect.TypeFor[*bindGeneration]() {
			return false
		}
		if seen[v.Pointer()] {
			return false
		}
		seen[v.Pointer()] = true
		return sourceGraphContains(v.Elem(), needle, seen)
	case reflect.Struct:
		return v.Type().PkgPath() == reflect.TypeFor[liveSource]().PkgPath() &&
			sourceGraphElementsContain(v.NumField(), v.Field, needle, seen)
	case reflect.Map:
		it := v.MapRange()
		for it.Next() {
			if sourceGraphContains(it.Key(), needle, seen) || sourceGraphContains(it.Value(), needle, seen) {
				return true
			}
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return bytes.Contains(v.Bytes(), needle)
		}
		fallthrough
	case reflect.Array:
		return sourceGraphElementsContain(v.Len(), v.Index, needle, seen)
	case reflect.String:
		return strings.Contains(v.String(), string(needle))
	case reflect.Invalid, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.Chan, reflect.Func,
		reflect.UnsafePointer:
		// Scalars and opaque handles have no traversable source-owned fields.
	}
	return false
}

func sourceGraphElementsContain(n int, at func(int) reflect.Value, needle []byte, seen map[uintptr]bool) bool {
	for i := range n {
		if sourceGraphContains(at(i), needle, seen) {
			return true
		}
	}
	return false
}
