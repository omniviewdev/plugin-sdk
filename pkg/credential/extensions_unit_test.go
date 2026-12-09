package credential //nolint:testpackage // Exercises declaration checks and source internals which are not exported.

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestIssuerParameterDeclarations(t *testing.T) {
	clock := timeutil.NewFakeClock()
	named := func(n int) []Field {
		fields := make([]Field, n)
		for i := range fields {
			fields[i] = Field{Name: "param" + strconv.Itoa(i)}
		}
		return fields
	}
	for _, tc := range []struct {
		name   string
		fields []Field
		ok     bool
	}{
		{"none", nil, true},
		{"required and optional", []Field{{Name: "role", Required: true}, {Name: "namespace"}}, true},
		{"the most", named(cw.MaxParameters), true},
		{"too many", named(cw.MaxParameters + 1), false},
		{"secret", []Field{{Name: "token", Secret: true}}, false},
		{"multi-line", []Field{{Name: "document", Multiline: true}}, false},
		{"duplicate name", []Field{{Name: "role"}, {Name: "role"}}, false},
		{"invalid name", []Field{{Name: "Not A Name"}}, false},
		{"empty name", []Field{{}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOpts(clock)
			opts.Issuers[0].Parameters = tc.fields
			m, err := NewManager(fixtureOwner, opts)
			if !tc.ok {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.fields, m.declarations().Issuers[0].Parameters)
		})
	}
}

func TestIssuerParameterDeclarationsAreDetached(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	opts.Issuers[0].Parameters = []Field{{Name: "role", Required: true}}
	m, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	opts.Issuers[0].Parameters[0].Name = "changed" // The caller's own slice.
	first := m.declarations()
	first.Issuers[0].Parameters[0].Name = "mutated" // A returned copy.
	require.Equal(t, []Field{{Name: "role", Required: true}}, m.declarations().Issuers[0].Parameters)
}

func TestAWSCredentialsSchema(t *testing.T) {
	clock := timeutil.NewFakeClock()
	m, err := NewManager(fixtureOwner, testOpts(clock))
	require.NoError(t, err)
	complete := AWSCredentials([]byte("AKIAEXAMPLE"), []byte("example-secret"), nil)
	withToken := AWSCredentials([]byte("AKIAEXAMPLE"), []byte("example-secret"), []byte("example-session"))
	require.NoError(t, m.checkMaterial(TypeAWSCredentials, complete))
	require.NoError(t, m.checkMaterial(TypeAWSCredentials, withToken))
	for name, bad := range map[string]Material{
		"no secret access key": {"access_key_id": []byte("AKIAEXAMPLE")},
		"no access key id":     {"secret_access_key": []byte("example-secret")},
		"empty secret":         {"access_key_id": []byte("AKIAEXAMPLE"), "secret_access_key": nil},
		"undeclared field": {
			"access_key_id": []byte("AKIAEXAMPLE"), "secret_access_key": []byte("example-secret"), "region": []byte("x"),
		},
		"no fields": {},
	} {
		require.Error(t, m.checkMaterial(TypeAWSCredentials, bad), name)
	}

	id, secret, token, err := ReadAWSCredentials(withToken)
	require.NoError(t, err)
	require.Equal(t, []byte("AKIAEXAMPLE"), id)
	require.Equal(t, []byte("example-secret"), secret)
	require.Equal(t, []byte("example-session"), token)
	_, _, token, err = ReadAWSCredentials(complete)
	require.NoError(t, err)
	require.Empty(t, token, "the session token is optional")
	_, _, _, err = ReadAWSCredentials(Material{"access_key_id": []byte("AKIAEXAMPLE")})
	require.Error(t, err)

	fields, ok := canonicalFields(TypeAWSCredentials)
	require.True(t, ok)
	require.Equal(t, []Field{
		{Name: "access_key_id", Required: true, Format: "aws-access-key-id"},
		{Name: "secret_access_key", Secret: true, Required: true, Format: "aws-secret-access-key"},
		{Name: "session_token", Secret: true, Format: "aws-session-token"},
	}, schemaOf(fields))
}

// What the peers refuse for a target, SourceFor refuses first and names it.
func TestWithTargetRefusesWhatThePeersRefuse(t *testing.T) {
	live := &liveSource{cursor: sourceCursor{
		slot: &pb.Slot{Name: "api"}, ref: []byte("reference"), sharedRevision: new(sourceProgress),
	}}
	many := make([]Claim, cw.MaxClaims+1)
	for i := range many {
		many[i] = originClaim(t, "https://host"+strconv.Itoa(i)+".example.test")
	}
	valid := []Claim{originClaim(t, "https://registry.example.test"), originClaim(t, "ssh://registry.example.test:2222")}
	view, err := live.reporting(valid)
	require.NoError(t, err)
	reporting, ok := view.(*liveSource)
	require.True(t, ok)
	require.Equal(t, valid, convertList(reporting.cursor.target, fromClaim))
	require.Equal(t, live.cursor.ref, reporting.cursor.ref)
	require.Same(t, live.cursor.sharedRevision, reporting.cursor.sharedRevision, "revisions are shared, not forked")
	require.Same(t, live.generation, reporting.generation)

	_, err = live.reporting(many[:cw.MaxClaims])
	require.NoError(t, err, "the limit itself is allowed")
	for name, claims := range map[string][]Claim{
		"too many":          many,
		"repeated claim":    {valid[0], valid[0]},
		"empty claim":       {{}},
		"another kind":      {{Kind: "host", Value: "registry.example.test"}},
		"not canonical":     {{Kind: ClaimOrigin, Value: "https://Registry.example.test:443"}},
		"default port":      {{Kind: ClaimOrigin, Value: "https://registry.example.test"}},
		"user information":  {{Kind: ClaimOrigin, Value: "https://user:secret@registry.example.test:443"}},
		"oversized value":   {{Kind: ClaimOrigin, Value: "https://" + strings.Repeat("a", cw.MaxClaimBytes) + ":443"}},
		"one of two is bad": {valid[0], {Kind: "host", Value: "registry.example.test"}},
	} {
		_, err = live.reporting(claims)
		require.ErrorIs(t, err, ErrInvalidTarget, name)
	}
}

// Several options add their claims together, rather than the last one silently replacing the rest.
func TestWithTargetOptionsAccumulate(t *testing.T) {
	first, second := originClaim(t, "https://registry.example.test"), originClaim(t, "ssh://registry.example.test:2222")
	var options sourceOptions
	WithTarget(first)(&options)
	WithTarget(second)(&options)
	WithTarget()(&options)
	require.Equal(t, []Claim{first, second}, options.target)
}

// A host which did not negotiate the target extension is never sent one: the call proceeds as
// without it, because the host would refuse the field and the claims are only descriptive.
func TestHostClientSendsATargetOnlyAfterNegotiation(t *testing.T) {
	claims := []*pb.Claim{{Kind: ClaimOrigin, Value: "https://registry.example.test:443"}}
	for _, tc := range []struct {
		name   string
		agreed []protocol.Feature
		target []*pb.Claim
		sent   bool
	}{
		{"no agreement", nil, claims, false},
		{"roles only", testRoles(), claims, false},
		{"other extensions", append(testRoles(), protocol.FeatureAudience), claims, false},
		{"negotiated", append(testRoles(), protocol.FeatureTarget), claims, true},
		{"negotiated but none reported", append(testRoles(), protocol.FeatureTarget), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &hostClient{agreed: tc.agreed}
			request := h.sourceRequest(&sourceCursor{ref: []byte("reference"), target: tc.target})
			require.Equal(t, []byte("reference"), request.GetSourceRef())
			if tc.sent {
				require.Equal(t, claims, request.GetTarget())
			} else {
				require.Empty(t, request.GetTarget())
			}
		})
	}
}
