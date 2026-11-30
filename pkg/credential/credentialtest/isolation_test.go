package credentialtest //nolint:testpackage // Inspect each mount's private clock slot; the public API hides it.

import (
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/instanceclock"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Each mount captures its clock while mounting, so mount-level behaviour alone
// cannot tell a per-instance seam from a process-global one. Reading the seam
// afterwards can: a global would answer every instance with the last mount's
// clock, and an ordinary production plugin in the same process would no longer
// use the real clock.
func TestEachMountOwnsItsClockAndAnOrdinaryPluginKeepsTheProductionClock(t *testing.T) {
	opts := credential.PluginOpts{Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}}}
	first := Mount(t, "images", opts, WithStartTime(time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)))
	second := Mount(t, "images", opts, WithStartTime(time.Date(2071, time.June, 8, 9, 10, 11, 0, time.UTC)))
	if first.clock == second.clock {
		t.Fatal("two mounts shared one clock object")
	}
	for _, h := range []*Harness{first, second} {
		if instanceclock.Get(h.plugin) != timeutil.Clock(h.clock) {
			t.Fatal("a mounted plugin did not read its own clock")
		}
	}
	if _, ok := instanceclock.Get(&credential.Plugin{}).(timeutil.RealClock); !ok {
		t.Fatal("an ordinary plugin in the same process picked up a mounted clock")
	}
}

// Every operation the interceptor can record is named by an exported constant,
// and metadata exchanges are not operations.
func TestRecordedMethodsAreAllNamedByConstants(t *testing.T) {
	for method, req := range map[string]any{
		pb.CredentialPlugin_Validate_FullMethodName: &pb.TypedMaterial{},
		pb.CredentialPlugin_Describe_FullMethodName: &pb.TypedMaterial{},
		pb.CredentialPlugin_Import_FullMethodName:   &pb.ImportRequest{},
		pb.CredentialPlugin_Discover_FullMethodName: &pb.DiscoveryRequest{IssuerId: "issuer"},
		pb.CredentialPlugin_Issue_FullMethodName:    &pb.IssueRequest{IssuerId: "issuer"},
		pb.CredentialPlugin_Renew_FullMethodName:    &pb.LeaseOperation{IssuerId: "issuer", Revision: 2},
		pb.CredentialPlugin_Revoke_FullMethodName:   &pb.LeaseOperation{IssuerId: "issuer", Revision: 2},
		pb.CredentialPlugin_Observe_FullMethodName:  &pb.LeaseOperation{IssuerId: "issuer", Revision: 2},
	} {
		call, ok := wireCall(method, req)
		if !ok || !knownMethod(call.Method) {
			t.Fatalf("%s is not recorded under a named method", method)
		}
	}
	for method, req := range map[string]any{
		pb.CredentialPlugin_Negotiate_FullMethodName:     &pb.Features{},
		pb.CredentialPlugin_Declarations_FullMethodName:  &pb.Version{},
		pb.CredentialPlugin_AttachSources_FullMethodName: &pb.SourceSet{},
	} {
		if _, ok := wireCall(method, req); ok {
			t.Fatalf("%s is not an operation but was recorded", method)
		}
	}
}
