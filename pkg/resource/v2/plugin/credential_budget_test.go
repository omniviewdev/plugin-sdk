package plugin_test

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	transport "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	credentialpb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Keep these raw field sizes independent of the constants under test. A change
// to a policy constant alone must not silently move the positive and negative cases.
func TestCredentialLiteralFieldBudgets(t *testing.T) {
	c := newCredentialCases(t)
	for _, tc := range []struct {
		name, message string
		tag           protowire.Number
		limit         int
	}{
		{"import document", "ImportRequest", 3, 524_288},
		{"issue prompt answer", "IssueRequest", 10, 16_384},
		{"lease prompt answer", "LeaseOperation", 11, 16_384},
		{"ordinary operation ID", "IssueRequest", 4, 128},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := bytes.Repeat([]byte{'x'}, tc.limit+1)
			base := c.frames[tc.message]
			c.check(t, tc.message, replace(base, tc.tag, blob(tc.tag, value[:tc.limit])), true)
			c.check(t, tc.message, replace(base, tc.tag, blob(tc.tag, value)), false)
		})
	}
	// Opaque size fixture for the measured eight-context inline kubeconfig, not a parser test.
	c.check(t, "ImportRequest", replace(c.frames["ImportRequest"], 3, blob(3, make([]byte, 204_549))), true)
}

func TestCredentialNativeConnectionIDBudget(t *testing.T) {
	c := newCredentialCases(t)
	const prefix = "arn:aws:eks:us-west-2:123456789012:cluster/"
	for _, tc := range []struct {
		name, id string
		accept   bool
	}{
		{"empty", "", false}, {"invalid UTF-8", "bad\xffid", false},
		{"nonbreaking space", "my\u00a0connection", true},
		{"zero-width joiner", "team/\U0001F469\u200d\U0001F4BB", true},
		{"controls are ID bytes", "scope\x00line\nid", true},
		{"whitespace is significant", " name ", true},
		{"UTF-8 at limit", strings.Repeat("é", 2048), true},
		{"UTF-8 over limit", strings.Repeat("é", 2048) + "x", false},
		{"143-byte EKS context", prefix + strings.Repeat("a", 100), true},
		{"at limit", strings.Repeat("a", 4096), true},
		{"over limit", strings.Repeat("a", 4097), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := resourcev2.ConnectionMetadataSnapshot{
				ConnectionID: tc.id, Revision: "1", Entries: map[string]resourcev2.ConnectionMetadataEntry{},
			}
			native := resourcev2.ValidateConnectionMetadataSnapshot(snapshot) == nil
			if native != tc.accept {
				t.Fatal("unexpected native metadata admission")
			}
			c.check(t, "SourceSet", replace(c.frames["SourceSet"], 2, text(2, tc.id)), native)
		})
	}
}

func TestCredentialInstalledPluginWireIdentity(t *testing.T) {
	c := newCredentialCases(t)
	for _, tc := range []struct {
		name, id string
		accept   bool
	}{
		{"dotted mixed case", "Acme.Vault", true}, {"leading digit", "7vault", true},
		{"leading period", ".vault", true}, {"trailing dash", "vault-", true},
		{"trailing underscore", "vault_", true}, {"interior hyphens", "my_plugin--1", true},
		{"trailing period", "CANARY.", false}, {"reserved device base", "lPt9.ext", false},
		{"path separator", "vault/key", false}, {"at plugin limit", strings.Repeat("p", 255), true},
		{"over plugin limit", strings.Repeat("p", 256), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issuer := replace(c.frames["IssuerRef"], 1, text(1, tc.id))
			envelope := replace(c.frames["Envelope"], 2, blob(2, issuer))
			c.check(t, "LeaseReply", replace(c.frames["LeaseReply"], 2, blob(2, envelope)), tc.accept)
			draft := replace(c.frames["ConnectionDraft"], 1, text(1, tc.id))
			c.check(t, "ImportDrafts", replace(c.frames["ImportDrafts"], 3, blob(3, draft)), tc.accept)
		})
	}
}

func TestCredentialQualifiedTypeWireIdentity(t *testing.T) {
	c := newCredentialCases(t)
	atLimit := strings.Repeat("p", 255) + "." + strings.Repeat("x", 128) + "/v" + strings.Repeat("9", 126)
	for _, tc := range []struct {
		name, id         string
		declare, referTo bool
	}{
		{"installed namespace", ".Acme.vault_.robot-basic/v2", true, true},
		{"at type limit", atLimit, true, true}, {"over type limit", atLimit + "0", false, false},
		{"oversize namespace", strings.Repeat("p", 256) + ".x/v1", false, false},
		{"oversize local name", "p." + strings.Repeat("x", 129) + "/v1", false, false},
		{"core reference only", "core.bearer/v1", false, true}, {"unknown core", "core.extra/v1", false, false},
		{"leading version zero", "p.q.x/v01", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			declaration := replace(c.frames["Type"], 1, text(1, tc.id))
			c.check(t, "Inventory", replace(c.frames["Inventory"], 2, blob(2, declaration)), tc.declare)
			c.check(t, "ImportRequest", replace(c.frames["ImportRequest"], 2, text(2, tc.id)), tc.referTo)
		})
	}
}

func budgetMaterialField(key string, value []byte) []byte {
	return blob(1, cat(text(1, key), blob(2, value)))
}

func budgetTypedMaterial(id string, fields []byte) []byte {
	return cat(uintField(1, 1), text(2, id), blob(3, fields))
}

func TestCredentialMaterialWireBudgets(t *testing.T) {
	c := newCredentialCases(t)
	data := make([]byte, 65_537)
	// The review measured these protected fields separately. The wire admits
	// opaque bytes of these sizes; certificate and key validation belongs to the type.
	x509 := budgetTypedMaterial("core.x509/v1", cat(
		budgetMaterialField("certificate_chain", data[:19_640]), budgetMaterialField("private_key", data[:3243])))
	if len(x509) != 22_949 {
		t.Fatal("incorrect encoded chain fixture size")
	}
	c.check(t, "TypedMaterial", x509, true)
	c.check(t, "TypedMaterial", budgetTypedMaterial("core.ssh-cert/v1", cat(
		budgetMaterialField("certificate", data[:18_709]), budgetMaterialField("private_key", data[:399]))), true)
	c.check(t, "TypedMaterial", budgetTypedMaterial("core.opaque/v1", budgetMaterialField("value", data[:65_536])), true)
	c.check(t, "TypedMaterial", budgetTypedMaterial("core.opaque/v1", budgetMaterialField("value", data)), false)

	var fields []byte
	for i := range 32 {
		fields = append(fields, budgetMaterialField("k"+strconv.Itoa(i), data[:1])...)
	}
	c.check(t, "TypedMaterial", budgetTypedMaterial("p.k/v1", fields), true)
	fields = append(fields, budgetMaterialField("extra", data[:1])...)
	c.check(t, "TypedMaterial", budgetTypedMaterial("p.k/v1", fields), false)
}

func TestCredentialLiteralFrameBoundary(t *testing.T) {
	c := newCredentialCases(t)
	value := make([]byte, 65_536)
	fields := make([]byte, 0, 1_048_577)
	for _, k := range "abcdefghijklmno" { // Fifteen full, singly named map values.
		fields = append(fields, budgetMaterialField(string(k), value)...)
	}
	// For these sizes each map entry adds 11 bytes: 3 for the key, 4 for
	// the value tag/length, 4 for the entry tag/length. The outer version,
	// type ID and material header add 14. Only the final value is shortened.
	const lastSize = 65_536 - 16*11 - 14
	prefixLen := len(fields)
	for extra := range 2 {
		fields = append(fields[:prefixLen], budgetMaterialField("p", value[:lastSize+extra])...)
		frame := budgetTypedMaterial("p.k/v1", fields)
		if len(frame) != 1_048_576+extra {
			t.Fatal("incorrect encoded frame boundary fixture size")
		}
		c.check(t, "TypedMaterial", frame, extra == 0)
	}
}

// Buffer has sealed methods. Only Len may be used for these segments: even
// one ReadOnlyData call means an oversized frame reached materialization.
type credentialLengthOnlyBuffer struct {
	mem.Buffer
	t    *testing.T
	size int
}

func (b credentialLengthOnlyBuffer) Len() int { return b.size }

func (b credentialLengthOnlyBuffer) ReadOnlyData() []byte {
	b.t.Helper()
	b.t.Fatal("read oversized credential buffer before refusal")
	return nil
}

func TestCredentialOversizePrecedesBufferRead(t *testing.T) {
	segments := func(t *testing.T) mem.BufferSlice {
		return mem.BufferSlice{
			credentialLengthOnlyBuffer{t: t, size: 524_288},
			credentialLengthOnlyBuffer{t: t, size: 524_289},
		}
	}
	t.Run("registered request decoder", func(t *testing.T) {
		err := encoding.GetCodecV2("proto").Unmarshal(segments(t), &credentialpb.ImportRequest{})
		if status.Code(err) != codes.ResourceExhausted {
			t.Fatal("oversized request did not return the size refusal")
		}
	})
	t.Run("per-call response decoder", func(t *testing.T) {
		opt, admitted := transport.ResponseAdmission()
		response, ok := opt.(grpc.ForceCodecV2CallOption)
		if !ok {
			t.Fatal("missing response admission codec")
		}
		if err := response.CodecV2.Unmarshal(segments(t), &credentialpb.ImportDrafts{}); err != nil {
			t.Fatal("response admission did not retain the refusal")
		}
		if resourcev2.ErrorCode(admitted()) != "RESOURCE_LIMIT" {
			t.Fatal("oversized response did not retain the size refusal")
		}
	})
}
