package credential_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/log/logtest"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

func TestExplicitExpiry(t *testing.T) {
	at := time.Date(2026, 7, 12, 14, 30, 0, 123, time.UTC)
	for _, tc := range []struct {
		name               string
		expiry             credential.Expiry
		at                 time.Time
		timed, stat, until bool
	}{
		{name: "timestamp", expiry: credential.Until(at), at: at, timed: true},
		{name: "zero timestamp", expiry: credential.Until(time.Time{}), timed: true},
		{name: "static", expiry: credential.Static(), stat: true},
		{name: "unknown", expiry: credential.UnknownUntilRejected(), until: true},
		{name: "unspecified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, timed := tc.expiry.ExpiresAt()
			if !got.Equal(tc.at) || timed != tc.timed || tc.expiry.IsStatic() != tc.stat ||
				tc.expiry.IsUnknownUntilRejected() != tc.until {
				t.Fatal("expiry models collapsed or changed their timestamp")
			}
		})
	}
}

func TestIssuedAndPendingValues(t *testing.T) {
	input := []byte("test-only token")
	want := bytes.Clone(input)
	m := credential.Bearer(input)
	var result credential.IssueResult = credential.Issued(m, credential.UnknownUntilRejected())
	lease, ok := result.(credential.IssuedLease)
	if !ok || !lease.Expiry.IsUnknownUntilRejected() || lease.Renewable || !lease.RenewAfter.IsZero() ||
		lease.IssuerPrivateState != nil || lease.MaxTTL != 0 {
		t.Fatal("Issued did not return only the supplied material and expiry")
	}
	token, err := credential.ReadBearer(lease.Material)
	if err != nil || !bytes.Equal(token, want) || &token[0] != &input[0] {
		t.Fatal("Issued changed or copied the token")
	}
	result = credential.Pending{Handle: []byte("test-only handle"), RetryAfter: time.Second}
	if _, pending := result.(credential.Pending); !pending {
		t.Fatal("pending was not a distinct outcome")
	}
}

func TestOneCandidateSnapshotsMetadata(t *testing.T) {
	claims := []credential.Claim{{Kind: "host", Value: "registry.example.test"}}
	tier := &credential.PrivilegeTier{Scale: "registry", Ordinal: 0}
	discover := credential.OneCandidate("release", credential.Metadata{
		Type: credential.TypeBasic, IdentityLabel: "Release robot", Provenance: "registry",
		TargetClaims: claims, PrivilegeTier: tier,
	})
	claims[0].Value = "changed.example.test"
	tier.Ordinal = 42
	for range 2 {
		found, err := discover(t.Context())
		if err != nil || len(found) != 1 || found[0].Key != "release" {
			t.Fatal("did not discover the fixed candidate")
		}
		m := found[0].Metadata
		if m.Type != credential.TypeBasic || m.IdentityLabel != "Release robot" || m.Provenance != "registry" ||
			m.PrivilegeTier == nil || *m.PrivilegeTier != (credential.PrivilegeTier{Scale: "registry"}) ||
			len(m.TargetClaims) != 1 || m.TargetClaims[0] != (credential.Claim{Kind: "host", Value: "registry.example.test"}) {
			t.Fatal("discover did not preserve typed candidate metadata")
		}
		found[0].Key = "changed"
		m.PrivilegeTier.Scale = "changed"
		m.TargetClaims[0].Value = "another.example.test"
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if found, err := discover(ctx); found != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled discovery returned a result or lost cancellation")
	}
}

const (
	protectedKeyCanary  = "test-only-key-canary"
	protectedDataCanary = "test-only-secret-canary"
	protectedGobError   = "cannot gob-encode protected credential data"
)

func TestProtectedAuthorRendering(t *testing.T) {
	const mask = "[REDACTED]"
	data := []byte(protectedDataCanary)
	m := credential.Basic(data, data)
	m[protectedKeyCanary] = data
	imp := credential.ImportRequest{Type: credential.TypeBearer, Document: data}
	draft := credential.CredentialDraft{Key: "draft", Material: m}
	drafts := credential.ImportResult{Credentials: []credential.CredentialDraft{draft}}
	ref := credential.SourceRef{Slot: "api", Ref: data}
	refs := []credential.SourceRef{ref}
	issue := credential.IssueRequest{IssuerID: "issuer", PendingHandle: data, Inputs: refs, ProtectedPromptAnswer: data}
	op := credential.LeaseOperation{LeaseHandle: data, IssuerPrivateState: data, PendingHandle: data,
		Inputs: refs, ProtectedPromptAnswer: data}
	lease := credential.IssuedLease{Material: m, IssuerPrivateState: data}
	pending := credential.Pending{Handle: data}
	consumer := credential.Lease{Handle: data, ParentLeases: [][]byte{data}, Material: m}
	device := credential.DeviceCodePrompt{VerificationURI: protectedKeyCanary, UserCode: protectedDataCanary}
	url := credential.OpenURLPrompt{AuthorizationURI: protectedKeyCanary, LoopbackSession: protectedDataCanary}
	form := credential.FormPrompt{Fields: []credential.Field{{Name: protectedKeyCanary, Format: protectedDataCanary}}}
	approval := credential.ApprovalPendingPrompt{}
	for _, tc := range []struct {
		name       string
		value, ptr gob.GobEncoder
	}{
		{"material", m, &m}, {"import request", imp, &imp}, {"credential draft", draft, &draft},
		{"import result", drafts, &drafts}, {"issue request", issue, &issue}, {"lease operation", op, &op},
		{"issued", lease, &lease}, {"pending", pending, &pending},
		{"source ref", ref, &ref}, {"consumer lease", consumer, &consumer}, {"device code", device, &device},
		{"open URL", url, &url}, {"form", form, &form}, {"approval", approval, &approval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireProtectedValue(t, tc.value)
			requireProtectedValue(t, tc.ptr)
			nested := struct {
				Values []any `json:"values"`
			}{Values: []any{tc.value, tc.ptr}}
			if fmt.Sprint(&nested) != "&{["+mask+" "+mask+"]}" ||
				!strings.HasSuffix(fmt.Sprintf("%#v", nested.Values), "{"+mask+", "+mask+"}") {
				t.Fatal("nested formatting did not redact values and pointers")
			}
			b, err := json.Marshal(&nested)
			if err != nil || string(b) != `{"values":["[REDACTED]","[REDACTED]"]}` {
				t.Fatal("nested JSON did not redact values and pointers")
			}
			requireRedactedLogs(t, &nested)
		})
	}
}

// Only rendered events are redacted. A structured SDK sink can still access
// the original request; it must never receive a protected field in production.
func TestStructuredSinkReceivesLiveValue(t *testing.T) {
	req := &credential.ImportRequest{Document: []byte(protectedDataCanary)}
	sink := &logtest.RecordingSink{}
	logger := logging.New(logging.Config{Backend: logging.NewSinkBackend(sink)})
	logger.Info(t.Context(), "example", logging.Any("request", req))
	records := sink.Records()
	if len(records) != 1 || records[0].ToMap()["request"] != req {
		t.Fatal("expected structured field to retain the original request pointer")
	}
}

func requireRedactedLogs(t *testing.T, nested any) {
	t.Helper()
	var buf bytes.Buffer
	for _, jsonOutput := range []bool{false, true} {
		backend := logging.NewHCLBackend(hclog.New(&hclog.LoggerOptions{Output: &buf, JSONFormat: jsonOutput}))
		logging.New(logging.Config{Backend: backend}).Info(t.Context(), "example", logging.Any("values", nested))
		requireRedactedRecord(t, buf.String())
		buf.Reset()

		var handler slog.Handler
		if jsonOutput {
			handler = slog.NewJSONHandler(&buf, nil)
		} else {
			handler = slog.NewTextHandler(&buf, nil)
		}
		slog.New(handler).LogAttrs(t.Context(), slog.LevelInfo, "example", slog.Any("values", nested))
		requireRedactedRecord(t, buf.String())
		buf.Reset()
	}
}

func requireRedactedRecord(t *testing.T, rendered string) {
	t.Helper()
	if strings.Count(rendered, "[REDACTED]") != 2 {
		t.Fatal("rendered record did not redact both nested fields")
	}
	for _, canary := range []string{protectedKeyCanary, protectedDataCanary} {
		b := []byte(canary)
		for _, form := range []string{
			canary, fmt.Sprintf("%d", b), fmt.Sprintf("%#v", b), hex.EncodeToString(b), base64.StdEncoding.EncodeToString(b),
		} {
			if strings.Contains(rendered, form) {
				t.Fatal("rendered record disclosed protected data")
			}
		}
	}
}

func TestGobRefusesNestedProtectedPointer(t *testing.T) {
	op := &credential.LeaseOperation{IssuerPrivateState: []byte(protectedDataCanary)}
	nested := struct{ Operations []*credential.LeaseOperation }{Operations: []*credential.LeaseOperation{op}}
	requireGobRefusal(t, nested)
}

func requireGobRefusal(t *testing.T, v any) {
	t.Helper()
	var wire bytes.Buffer
	err := gob.NewEncoder(&wire).Encode(v)
	// Gob may have written public type descriptors before the value refused.
	if err == nil || err.Error() != protectedGobError ||
		bytes.Contains(wire.Bytes(), []byte(protectedKeyCanary)) ||
		bytes.Contains(wire.Bytes(), []byte(protectedDataCanary)) {
		t.Fatal("gob did not refuse the protected value without disclosing its data")
	}
}

func requireProtectedValue(t *testing.T, v gob.GobEncoder) {
	t.Helper()
	// Numeric verbs do not consult String or GoString. Reject any
	// representation of names or bytes, not just literal canary text.
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%o", "%c"} {
		if fmt.Sprintf(verb, v) != "[REDACTED]" {
			t.Fatalf("%s did not redact protected value", verb)
		}
	}
	errWithValue := fmt.Errorf("rejected: %v", v)
	if fmt.Errorf("wrapped: %w", errWithValue).Error() != "wrapped: rejected: [REDACTED]" {
		t.Fatal("wrapped error formatting disclosed protected state")
	}
	b, err := json.Marshal(v)
	if err != nil || string(b) != `"[REDACTED]"` {
		t.Fatal("JSON did not redact protected value")
	}
	if raw, refusal := v.GobEncode(); raw != nil || refusal == nil || refusal.Error() != protectedGobError {
		t.Fatal("GobEncode did not return nil bytes and the fixed refusal")
	}
	requireGobRefusal(t, v)
}

func TestProtectedFieldsInFlattenedJSON(t *testing.T) {
	data := []byte("test-only secret canary")

	// Competing embedded MarshalJSON methods cancel each other. Even when
	// encoding/json flattens the structs, individual secret fields stay out.
	flattened := struct {
		credential.ImportRequest
		credential.Pending
		credential.LeaseOperation
	}{
		ImportRequest:  credential.ImportRequest{Type: credential.TypeBearer, Document: data},
		Pending:        credential.Pending{Handle: data},
		LeaseOperation: credential.LeaseOperation{LeaseHandle: data, IssuerPrivateState: data, PendingHandle: data},
	}
	b, err := json.Marshal(flattened)
	if err != nil || bytes.Contains(b, data) || bytes.Contains(b, []byte(base64.StdEncoding.EncodeToString(data))) ||
		bytes.Contains(b, []byte("Handle")) || bytes.Contains(b, []byte("PrivateState")) ||
		bytes.Contains(b, []byte("Document")) {
		t.Fatal("JSON flattened protected fields into an enclosing object")
	}
}
