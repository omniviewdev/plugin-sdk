package credentialtest //nolint:testpackage // The barrier sits between a script's validation and its publication.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// mintingIssuer issues one explicit-revocation bearer lease and accepts its revocation, so a test can
// hold a lease with a real, withdrawable handle.
func mintingIssuer() credential.Issuer {
	return credential.Issuer{ID: "mint", Produces: credential.TypeBearer, Revocation: credential.Explicit,
		Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Mint"}),
		Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
			return credential.Issued(credential.Bearer([]byte("parent")), credential.Static()), nil
		},
		Revoke: func(context.Context, credential.LeaseOperation) (credential.Observation, error) {
			return credential.Observation{Outcome: credential.ObservationUnknown, ObservedAt: time.Unix(1, 0)}, nil
		},
	}
}

func bearerLease(value string, parents ...[]byte) credential.Lease {
	return credential.Lease{Type: credential.TypeBearer, Expiry: credential.Static(),
		Material: credential.Bearer([]byte(value)), ParentLeases: parents}
}

// bindRefusedAtPublication issues a fresh parent, then binds a script naming it as a parent while the
// parent is withdrawn between the script's checks and its publication. Bind must refuse and leave nothing.
func bindRefusedAtPublication(
	ctx context.Context, t *testing.T, h *Harness, script func(parent []byte) []credential.Lease,
) {
	t.Helper()
	var parent credential.Lease
	t.Cleanup(parent.Wipe)
	receipt, err := h.Issue(ctx, "mint", "only", Attempt{Lease: &parent})
	if err != nil {
		t.Fatal("the issuer did not issue the parent")
	}
	revoked := false
	h.beforePublish = func() {
		// Runs on Bind's own goroutine: the parent is withdrawn after the script passed its checks.
		revoked = true
		if _, revokeErr := h.Revoke(ctx, receipt); revokeErr != nil {
			t.Error("the parent could not be withdrawn")
		}
	}
	bindErr := h.Bind(ctx, map[string][]credential.Lease{"api": script(parent.Handle)})
	h.beforePublish = nil
	if !revoked {
		t.Fatal("the barrier between validation and publication never ran")
	}
	if bindErr == nil || !strings.Contains(bindErr.Error(), "withdrawn") {
		t.Fatalf("Bind published a binding whose parent was withdrawn first: %v", bindErr)
	}
	h.mu.Lock()
	active, slots := len(h.refs), len(h.slots)
	h.mu.Unlock()
	if active != 0 || slots != 0 {
		t.Fatalf("a refused Bind left %d references and %d slots behind", active, slots)
	}
}

// A withdrawal which lands after a script was checked and before its references publish must not be
// missed: the new binding is not in the reference index yet, so the withdrawal cannot fence it. Bind
// therefore rechecks every parent where it publishes, and fails there, leaving no reference active.
func TestBindRechecksParentDenialWhereItPublishes(t *testing.T) {
	h := Mount(t, "images", credential.PluginOpts{Issuers: []credential.Issuer{mintingIssuer()},
		Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := h.Discover(ctx, "mint"); err != nil {
		t.Fatal("discovery did not complete")
	}
	for name, script := range map[string]func(parent []byte) []credential.Lease{
		"current lease": func(parent []byte) []credential.Lease { return []credential.Lease{bearerLease("child", parent)} },
		"later lease": func(parent []byte) []credential.Lease {
			return []credential.Lease{bearerLease("first"), bearerLease("second", parent)}
		},
	} {
		t.Run(name, func(t *testing.T) { bindRefusedAtPublication(ctx, t, h, script) })
	}

	// The profile stays usable after a refused Bind.
	if err := h.Bind(ctx, map[string][]credential.Lease{"api": {bearerLease("fresh")}}); err != nil {
		t.Fatal("a valid script could not bind after the refusals")
	}
}
