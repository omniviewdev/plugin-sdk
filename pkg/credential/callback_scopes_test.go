package credential //nolint:testpackage // Verify per-installation fences independent of host policy.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func (s *callbackScopes) beginOperation(
	ctx context.Context, id string, issuer *pb.Issuer, refs []SourceRef, silent bool,
) (func(), error) {
	return s.startOperation(ctx, id, issuer, refs, silent, nil)
}

func TestCallbackScopeFencesReplacementAndLostReply(t *testing.T) {
	var s callbackScopes
	slots := []*pb.Slot{{Name: "api"}}
	old := SourceRef{Slot: "api", Ref: []byte("a")}
	next := SourceRef{Slot: "api", Ref: []byte("b")}
	attach := func(revision uint64, ref SourceRef) func(bool) {
		finish, err := s.stageSources("conn", revision, []SourceRef{ref}, slots)
		require.NoError(t, err)
		return finish
	}
	activate := attach(1, old)
	require.Nil(t, s.forSource(old.Ref), "sending a ref does not publish it")
	activate(true)
	first := s.forSource(old.Ref)
	require.Equal(t, slots, first)
	_, err := s.stageSources("other", 1, []SourceRef{old}, slots)
	require.Error(t, err, "a different binding cannot borrow the live reference")
	_, err = s.stageSources("conn", 1, nil, slots)
	require.Error(t, err, "stale revision")
	activate = attach(2, next)
	require.False(t, s.stillSource(old.Ref, first))
	require.Nil(t, s.forSource(next.Ref))
	_, err = s.stageSources("conn", 3, nil, slots)
	require.Error(t, err, "serialize attachments to one connection")
	activate(false)
	require.Nil(t, s.forSource(old.Ref))
	require.Nil(t, s.forSource(next.Ref))
	for _, revision := range []uint64{1, 2} {
		_, err = s.stageSources("conn", revision, []SourceRef{next}, slots)
		require.Error(t, err, "ambiguous reply consumes attempted revision %d", revision)
	}
	firstLost, err := s.stageSources("fresh", 4, []SourceRef{next}, slots)
	require.NoError(t, err)
	firstLost(false)
	_, err = s.stageSources("fresh", 4, []SourceRef{next}, slots)
	require.Error(t, err, "even the first lost reply leaves a watermark")
	attach(3, old)(true)
	require.False(t, s.stillSource(old.Ref, first), "A→B→A did not revive the in-flight authority")
	require.True(t, s.stillSource(old.Ref, s.forSource(old.Ref)))
}

func TestCallbackScopeIsOperationLocal(t *testing.T) {
	var s callbackScopes
	reference := SourceRef{Slot: "upstream", Ref: []byte("scoped")}
	refs := []SourceRef{reference}
	issuer := &pb.Issuer{Requires: []*pb.Slot{{Name: "upstream"}}, InteractionKinds: []string{string(KindDeviceCode)}}
	begin := func(id string, silent bool) func() {
		done, err := s.beginOperation(t.Context(), id, issuer, refs, silent)
		require.NoError(t, err)
		return done
	}
	for _, bad := range [][]SourceRef{{{Slot: "another", Ref: reference.Ref}}, {reference, reference}} {
		_, err := s.beginOperation(t.Context(), "attempt", issuer, bad, false)
		require.Error(t, err)
	}
	done := begin("attempt", false)
	pin := s.forPrompt("attempt", KindDeviceCode)
	require.NotNil(t, pin)
	require.Nil(t, s.forPrompt("attempt", KindApprovalPending))
	require.Nil(t, s.forPrompt("another", KindDeviceCode))
	require.Equal(t, issuer.GetRequires(), s.forSource(reference.Ref))
	_, err := s.beginOperation(t.Context(), "attempt", issuer, nil, false)
	require.Error(t, err, "concurrent operation IDs alias prompt authority")
	_, err = s.beginOperation(t.Context(), "different", issuer, refs, false)
	require.Error(t, err, "concurrent references alias issuer inputs")
	done()
	require.Nil(t, s.forSource(reference.Ref))
	require.Nil(t, s.forPrompt("attempt", KindDeviceCode))
	silentDone := begin("silent-attempt", true)
	require.Nil(t, s.forPrompt("silent-attempt", KindDeviceCode))
	silentDone()
	done = begin("resumed-attempt", false)
	defer done()
	resumed := s.forPrompt("resumed-attempt", KindDeviceCode)
	require.NotNil(t, resumed)
	require.NotSame(t, pin, resumed, "resume has its own callback authority")
}

func TestWithdrawnIssuerScopePreservesOnlyPrimaryInterruption(t *testing.T) {
	canceled, cancel := context.WithCancelCause(t.Context())
	expired, stop := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer stop()
	cancel(errors.New(canary))
	for _, tc := range []struct {
		ctx  context.Context
		want error
	}{
		{t.Context(), classError(codes.PermissionDenied)},
		{canceled, context.Canceled},
		{expired, context.DeadlineExceeded},
	} {
		var scopes callbackScopes
		slot := &pb.Slot{Name: "input"}
		ref := SourceRef{Slot: slot.GetName(), Ref: []byte("operation-input")}
		issuer := &pb.Issuer{Requires: []*pb.Slot{slot}}
		end, err := scopes.beginOperation(tc.ctx, "attempt", issuer, []SourceRef{ref}, false)
		require.NoError(t, err)
		pin := scopes.operations["attempt"].life
		if tc.ctx.Err() != nil {
			require.Nil(t, scopes.lookup(ref.Ref, false), "interrupted caller must never authorize an input")
		} else {
			require.NotNil(t, scopes.lookup(ref.Ref, false))
		}
		end()
		require.ErrorIs(t, scopeRefusal(pin), tc.want)
		require.NotContains(t, scopeRefusal(pin).Error(), canary)
	}
}
