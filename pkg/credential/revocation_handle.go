package credential

import (
	"bytes"

	"google.golang.org/grpc/codes"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// declaresRevocation reports whether the issuer can end a lease upstream: its class is Explicit or
// Verified, and the wire has already required a Revoke callback for either.
func declaresRevocation(d *pb.Issuer) bool {
	class := d.GetRevocationClass()
	return class == cw.Explicit || class == cw.Verified
}

// statesRevocation reports whether the leases of this issuer say, between the peers, how they are revoked.
// They do when the issuer declares revocation and the peers negotiated credential.revocation-handle.v1.
// Each lease then carries a revocation handle or states that it is unrevocable, and its Revoke and Observe
// name it by the handle and carry no private state. Every other issuer, and every call without the
// agreement, is what it was before the extension.
func statesRevocation(d *pb.Issuer, agreed bool) bool {
	return agreed && declaresRevocation(d)
}

// admitsRevocationState checks what a lease an issuer returned says of how it is revoked, whichever peer
// reads it. Where leases state it, a lease has exactly one of two things: a nonempty handle within the
// limit, or the statement that it is unrevocable. Neither is a handle which was forgotten and both
// contradict each other. Everywhere else a lease says nothing of it.
func admitsRevocationState(d *pb.Issuer, agreed bool, handle []byte, unrevocable bool) bool {
	if !statesRevocation(d, agreed) {
		return len(handle) == 0 && !unrevocable
	}
	if unrevocable {
		return len(handle) == 0
	}
	return len(handle) != 0 && len(handle) <= cw.MaxRevocationHandleBytes
}

// admitsLeaseAddress checks how a Revoke or Observe names its lease. Where the lease states how it is
// revoked the call carries its handle and no private state; everywhere else it carries no handle. A lease
// stated unrevocable has no handle to carry, so it is never called. It never says which part failed.
func admitsLeaseAddress(d *pb.Issuer, agreed bool, r *pb.LeaseOperation) bool {
	handle := r.GetRevocationHandle()
	if !statesRevocation(d, agreed) {
		return len(handle) == 0
	}
	return len(handle) != 0 && len(handle) <= cw.MaxRevocationHandleBytes && len(r.GetIssuerPrivateState()) == 0
}

// handleHoldsSecret reports whether a revocation handle contains, as an exact substring, the value of a
// secret field of the lease's own material which is at least cw.MinSecretLeakBytes long. It is the one
// check of a handle's content which an SDK can make: that the issuer did not put the credential it just
// issued where a host keeps what it revokes by. A shorter value could be there by chance, and a handle
// which only encodes the secret passes, so this guards against the mistake and proves nothing.
func (m *Manager) handleHoldsSecret(typeID string, material Material, handle []byte) bool {
	if len(handle) < cw.MinSecretLeakBytes {
		return false
	}
	fields, _ := m.fieldsOf(typeID)
	for _, f := range fields {
		if secret := material[f.Name]; f.Secret && len(secret) >= cw.MinSecretLeakBytes && bytes.Contains(handle, secret) {
			return true
		}
	}
	return false
}

// withAgreement applies the host's agreement to the lease an issuer returned, before the result is framed:
// its audience (see withAudience) and how it is revoked (see withRevocationHandle).
func (s *pluginServer) withAgreement(d *pb.Issuer, result IssueResult, err error) (IssueResult, error) {
	result, err = s.withAudience(result, err)
	return s.withRevocationHandle(d, result, err)
}

// withRevocationHandle applies the host's agreement to what an issued lease says of how it is revoked.
// Toward a host which did not negotiate credential.revocation-handle.v1 the handle and the statement that
// the lease is unrevocable are dropped, whatever they hold, so that host is never sent a field it cannot
// read, and it is the host it always was. Toward one which did, an issuer which declares revocation must
// have returned exactly one of a handle within the limit and the statement, and any other issuer neither:
// the issuance fails with the DataLoss class, and nothing is delivered, instead of reaching a host which
// would have nothing to revoke by, or a statement which contradicts the handle beside it.
func (s *pluginServer) withRevocationHandle(d *pb.Issuer, result IssueResult, err error) (IssueResult, error) {
	var lease IssuedLease
	switch v := result.(type) {
	case IssuedLease:
		lease = v
	case *IssuedLease:
		if v == nil {
			return result, err
		}
		lease = *v
	default:
		return result, err
	}
	agreed := s.agreement.has(protocol.FeatureRevocationHandle)
	switch {
	case err != nil:
		return result, err
	case !agreed:
		if len(lease.RevocationHandle) != 0 || lease.Unrevocable {
			lease.RevocationHandle, lease.Unrevocable = nil, false // A copy: the issuer's own value is not changed.
			return lease, nil
		}
	case !admitsRevocationState(d, agreed, lease.RevocationHandle, lease.Unrevocable):
		return nil, errInvalidRevocationHandle
	}
	return result, nil
}

// admitsLeaseOperation is what the plugin refuses of a Revoke or Observe frame once its issuer is known:
// the handle or the private state, whichever the agreement does not admit for this issuer.
func (s *pluginServer) admitsLeaseOperation(d *pb.Issuer, r *pb.LeaseOperation) error {
	if !admitsLeaseAddress(d, s.agreement.has(protocol.FeatureRevocationHandle), r) {
		return classError(codes.InvalidArgument)
	}
	return nil
}
