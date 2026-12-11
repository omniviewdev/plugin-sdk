package audit

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math/big"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/auditwire"
)

func TestAuditSetupMaterializesOnlyDeclaredNativeOverrides(t *testing.T) {
	r, connector, result := setupFixture(t)
	source := setupSource()
	source.SetupConnectors, source.SetupEnabledKey = []*SetupConnector{connector}, "enabled"
	provider := &auditSetupFixture{legacyAuditFixture: legacyAuditFixture{sources: []*Source{source}}, result: result, seen: make(chan *MaterializeRequest, 1)}
	c := setupTestClient(t, provider)
	d, err := c.Describe(t.Context(), &DescribeRequest{SupportedMajors: []uint32{Major}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Materialize(t.Context(), r, d.Sources[0].SetupConnectors[0])
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"enabled": true, "scopes": []string{"chosen"}, "stamp": "pin", "file": r.FilePath,
		"parent": filepath.Dir(r.FilePath), "name": filepath.Base(r.FilePath)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("native patch differs: %#v", got)
	}
	if seen := <-provider.seen; !proto.Equal(r, seen) {
		t.Fatal("setup did not preserve the admitted route, profile, scope and selected file")
	}
}

func TestAuditSetupRefusesMissingSetupAndUnknownConnector(t *testing.T) {
	r, connector, result := setupFixture(t)
	legacy := setupTestClient(t, &legacyAuditFixture{sources: []*Source{setupSource()}})
	d, err := legacy.Describe(t.Context(), &DescribeRequest{SupportedMajors: []uint32{Major}})
	if err != nil || len(d.GetSources()) != 1 || len(d.Sources[0].GetSetupConnectors()) != 0 {
		t.Fatalf("provider without setup failed inventory: %v", err)
	}
	if got, err := legacy.Materialize(t.Context(), r, connector); !errors.Is(err, ErrUnsupported) || got != nil {
		t.Fatalf("missing service produced an unexpected setup result: %v", err)
	}

	source := setupSource()
	source.SetupConnectors, source.SetupEnabledKey = []*SetupConnector{connector}, "enabled"
	provider := &auditSetupFixture{legacyAuditFixture: legacyAuditFixture{sources: []*Source{source}}, result: result, seen: make(chan *MaterializeRequest, 1)}
	c := setupTestClient(t, provider)
	unknown := proto.CloneOf(connector)
	unknown.Id, r.ConnectorId = "undeclared", "undeclared"
	if got, err := c.Materialize(t.Context(), r, unknown); !errors.Is(err, ErrUnsupported) || got != nil {
		t.Fatalf("unknown connector produced an unexpected setup result: %v", err)
	}
	select {
	case <-provider.seen:
		t.Fatal("unknown connector reached source probing")
	default:
	}
}

func TestAuditSetupRefusesUnvalidatedPatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Materialization)
	}{
		{"undeclared", func(m *Materialization) { m.Overrides[2].Key = "unrelated_setting" }},
		{"wrong type", func(m *Materialization) { m.Overrides[2].Value = &SetupOverride_Toggle{Toggle: true} }},
		{"duplicate key", func(m *Materialization) { m.Overrides[2] = m.Overrides[0] }},
		{"source substitutes path", func(m *Materialization) { m.Overrides[2].Key = "file" }},
		{"oversized value", func(m *Materialization) { m.Overrides[2].Value = &SetupOverride_Text{Text: strings.Repeat("a", MaxProjectionBytes+1)} }},
		{"disabled result", func(m *Materialization) { m.Overrides[0].Value = &SetupOverride_Toggle{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, connector, result := setupFixture(t)
			tc.edit(result)
			source := setupSource()
			source.SetupConnectors, source.SetupEnabledKey = []*SetupConnector{connector}, "enabled"
			p := &auditSetupFixture{legacyAuditFixture: legacyAuditFixture{sources: []*Source{source}}, result: result}
			c := setupTestClient(t, p)
			if got, err := c.Materialize(t.Context(), r, connector); !errors.Is(err, ErrInvalidEvidence) || got != nil {
				t.Fatalf("invalid patch was not rejected: %v", err)
			}
		})
	}
}

func TestAuditSetupInventoryRefusesSharedEnableKey(t *testing.T) {
	_, connector, _ := setupFixture(t)
	source, other := setupSource(), setupSource()
	source.SetupConnectors, source.SetupEnabledKey = []*SetupConnector{connector}, "enabled"
	other.Id, other.SetupConnectors, other.SetupEnabledKey = "other", []*SetupConnector{proto.CloneOf(connector)}, "enabled"
	r := &DescribeRequest{SupportedMajors: []uint32{Major}}
	d := &Description{Major: Major, Sources: []*Source{source, other}}
	if err := ValidateDescription(r, d); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("disabling one source could disable another: %v", err)
	}
	other.SetupEnabledKey = "other_enable"
	other.SetupConnectors[0].OverrideSpecs = append(other.SetupConnectors[0].OverrideSpecs, &SetupOverrideSpec{Key: "other_enable", Kind: SetupOverrideKind_TOGGLE})
	if err := ValidateDescription(r, d); !errors.Is(err, ErrIncompatible) {
		t.Fatalf("one source could change another's enable key: %v", err)
	}
}

func TestAuditSetupInventoryRoundTripsAtDeclaredMaximum(t *testing.T) {
	want := &Description{Major: Major, Sources: make([]*Source, auditwire.MaxSources)}
	for i := range want.Sources {
		source := setupSource()
		source.Id, source.Label = fmt.Sprintf("records-%d", i), fmt.Sprintf("Audit records %d", i)
		source.Modes = []Mode{Mode_RESOURCE, Mode_ACTOR_REF, Mode_LITERAL_EXACT}
		source.SetupEnabledKey = fmt.Sprintf("on%d", i)
		specs := make([]*SetupOverrideSpec, auditwire.MaxSetupOverrides)
		specs[0] = &SetupOverrideSpec{Key: source.SetupEnabledKey, Kind: SetupOverrideKind_TOGGLE}
		specs[1] = &SetupOverrideSpec{Key: "file", Kind: SetupOverrideKind_SELECTED_FILE}
		for j := 2; j < len(specs); j++ {
			specs[j] = &SetupOverrideSpec{Key: fmt.Sprintf("p%d", j), Kind: SetupOverrideKind_TEXT}
		}
		source.SetupConnectors = make([]*SetupConnector, auditwire.MaxSetupConnectors)
		for j := range source.SetupConnectors {
			source.SetupConnectors[j] = &SetupConnector{Id: fmt.Sprintf("file-%d", j), Label: fmt.Sprintf("Audit file %d", j),
				FileKind: SetupFileKind_AUDIT_LOG, OverrideSpecs: specs}
		}
		want.Sources[i] = source
	}
	request := &DescribeRequest{SupportedMajors: []uint32{Major}}
	if err := ValidateDescription(request, want); err != nil {
		t.Fatalf("invalid discovery fixture (%d bytes): %v", proto.Size(want), err)
	}
	client := setupTestClient(t, &legacyAuditFixture{sources: want.Sources})
	got, err := client.Describe(t.Context(), request)
	if err != nil {
		t.Fatalf("valid discovery inventory rejected by transport: %v", err)
	}
	if !proto.Equal(got, want) {
		t.Fatal("discovery inventory changed in transit")
	}
}

func setupFixture(t *testing.T) (*MaterializeRequest, *SetupConnector, *Materialization) {
	t.Helper()
	return &MaterializeRequest{SourceId: "records", ConnectorId: "file", ConnectionId: "owner", ProfileId: "profile",
		Scope: &Scope{Authority: "registry", Types: []string{"artifact"}, Scopes: []string{"chosen"}}, FilePath: filepath.Join(t.TempDir(), "selected.log")},
		&SetupConnector{Id: "file", Label: "Log file", FileKind: SetupFileKind_AUDIT_LOG, OverrideSpecs: []*SetupOverrideSpec{
			{Key: "enabled", Kind: SetupOverrideKind_TOGGLE}, {Key: "scopes", Kind: SetupOverrideKind_TEXT_LIST}, {Key: "stamp", Kind: SetupOverrideKind_TEXT},
			{Key: "file", Kind: SetupOverrideKind_SELECTED_FILE}, {Key: "parent", Kind: SetupOverrideKind_SELECTED_PARENT}, {Key: "name", Kind: SetupOverrideKind_SELECTED_NAME},
		}}, &Materialization{Overrides: []*SetupOverride{
			{Key: "enabled", Value: &SetupOverride_Toggle{Toggle: true}},
			{Key: "scopes", Value: &SetupOverride_TextList{TextList: &SetupTextList{TextValues: []string{"chosen"}}}},
			{Key: "stamp", Value: &SetupOverride_Text{Text: "pin"}},
		}}
}

func setupSource() *Source {
	return &Source{Id: "records", Label: "Records", Modes: []Mode{Mode_RESOURCE}, ResourceMatch: MatchPrecision_ADDRESS,
		MaxRangeSeconds: 60, MaxRows: 2}
}

type legacyAuditFixture struct{ sources []*Source }

func (p *legacyAuditFixture) Describe(context.Context, *DescribeRequest) (*Description, error) {
	return &Description{Major: Major, Sources: p.sources}, nil
}

func (*legacyAuditFixture) Query(context.Context, *QueryRequest, *PageWriter) error {
	return ErrUnsupported
}

type auditSetupFixture struct {
	legacyAuditFixture
	result *Materialization
	seen   chan *MaterializeRequest
}

func (p *auditSetupFixture) Materialize(_ context.Context, r *MaterializeRequest) (*Materialization, error) {
	if p.seen != nil {
		p.seen <- proto.CloneOf(r)
	}
	return p.result, nil
}

func setupTestClient(t *testing.T, p Provider) *Client {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"native"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	certs := []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}
	listener := bufconn.Listen(64 << 10)
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: certs, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert})))
	if err := (&GRPCPlugin{provider: p}).GRPCServer(nil, server); err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	creds := credentials.NewTLS(&tls.Config{ServerName: "native", RootCAs: roots, Certificates: certs})
	conn, err := grpc.NewClient("passthrough:///native", grpc.WithTransportCredentials(creds),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return NewClient(conn)
}
