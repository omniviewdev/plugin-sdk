package resourcev2 //nolint:testpackage // Reach the unexported fixed sentences of a refused delegation.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	hostpb "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
)

const delegationTestToken = "tok-0123456789abcdef0123456789ab"

func delegatedRequest() ActionRequest {
	return ActionRequest{
		Route: AccessRoute{Connection: "borrowed"}, Action: "borrow", Input: Value{Kind: "null"},
		DelegationToken: DelegationToken(delegationTestToken),
	}
}

func requireNoTokenIn(t *testing.T, where, shown string) {
	t.Helper()
	token := []byte(delegationTestToken)
	for name, leak := range map[string]string{
		"bytes":    delegationTestToken,
		"hex":      hex.EncodeToString(token),
		"base64":   base64.StdEncoding.EncodeToString(token),
		"decimal":  fmt.Sprintf("%d %d %d", token[0], token[1], token[2]),
		"Go bytes": fmt.Sprintf("%#x, %#x, %#x", token[0], token[1], token[2]),
	} {
		if strings.Contains(shown, leak) {
			t.Fatalf("%s shows the token as %s: %q", where, name, shown)
		}
	}
}

// A token is a bearer credential for one call. No way to print, log or encode a request or its token shows it.
func TestDelegationTokenIsNeverShown(t *testing.T) {
	request := delegatedRequest()
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%q", "%d"} {
		requireNoTokenIn(t, "token "+verb, fmt.Sprintf(verb, request.DelegationToken))
		requireNoTokenIn(t, "request "+verb, fmt.Sprintf(verb, request))
		requireNoTokenIn(t, "pointer to request "+verb, fmt.Sprintf(verb, &request))
	}
	encoded, err := json.Marshal(request)
	require.NoError(t, err)
	requireNoTokenIn(t, "request JSON", string(encoded))
	require.NotContains(t, string(encoded), "elegation", "the request encodes no delegation member")
	asToken, err := json.Marshal(request.DelegationToken)
	require.NoError(t, err)
	requireNoTokenIn(t, "token JSON", string(asToken))
	text, err := request.DelegationToken.MarshalText()
	require.NoError(t, err)
	requireNoTokenIn(t, "token text", string(text))

	for name, handler := range map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		var out bytes.Buffer
		logger := slog.New(handler(&out))
		logger.Info("call", "request", request, "token", request.DelegationToken)
		logger.LogAttrs(context.Background(), slog.LevelInfo, "call", slog.Any("request", &request))
		requireNoTokenIn(t, "slog "+name, out.String())
	}

	// An error built from a refused request carries no token either.
	request.Scope()
	plugin := ActionRequest{Action: "borrow", Input: Value{Kind: "null"}, DelegationToken: request.DelegationToken}
	_, err = json.Marshal(plugin)
	require.Error(t, err, "a token on a plugin action is refused")
	requireNoTokenIn(t, "refusal", err.Error())
}

func TestDelegationWireFormatting(t *testing.T) {
	input, err := ToProtoActionRequest(delegatedRequest())
	require.NoError(t, err)
	for name, message := range map[string]proto.Message{
		"input":    input,
		"request":  &resourcepb.Request{Operation: &resourcepb.Request_Action{Action: input}},
		"stream":   &resourcepb.ActionStreamRequest{Action: input},
		"callback": &hostpb.CallRequest{DelegationToken: []byte(delegationTestToken)},
	} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%q", "%d"} {
			requireNoTokenIn(t, name+" "+verb, fmt.Sprintf(verb, message))
		}
		for _, handler := range []func(*bytes.Buffer) slog.Handler{
			func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
			func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
		} {
			var out bytes.Buffer
			slog.New(handler(&out)).Info("rpc", "message", message)
			requireNoTokenIn(t, name+" slog", out.String())
		}
	}
}

// A window cannot send a token: it has no JSON member, so the strict decoder refuses it as unknown.
func TestDelegationTokenHasNoJSONMember(t *testing.T) {
	const window = `{"route":{"connection":"borrowed"},"action":"borrow","input":{"kind":"null"},` +
		`"delegationToken":"dG9rZW4="}`
	var request ActionRequest
	err := json.Unmarshal([]byte(window), &request)
	require.Error(t, err)
	require.Equal(t, "INVALID_REQUEST", ErrorCode(err))
	require.Empty(t, request.DelegationToken)

	const plain = `{"route":{"connection":"borrowed"},"action":"borrow","input":{"kind":"null"}}`
	require.NoError(t, json.Unmarshal([]byte(plain), &request))
	require.False(t, request.Delegated())
}

func TestValidateActionRequestDelegation(t *testing.T) {
	instance := instanceActionRequest("")
	for _, tc := range []struct {
		name     string
		mutate   func(*ActionRequest)
		code     string
		sentence string
	}{
		{"a connection action", func(*ActionRequest) {}, "", ""},
		{"the largest token", func(r *ActionRequest) {
			r.DelegationToken = bytes.Repeat([]byte{1}, MaxDelegationTokenBytes)
		}, "", ""},
		{"a token over the bound", func(r *ActionRequest) {
			r.DelegationToken = bytes.Repeat([]byte{1}, MaxDelegationTokenBytes+1)
		}, "INVALID_REQUEST", delegationMalformed},
		{"an empty token", func(r *ActionRequest) {
			r.DelegationToken = DelegationToken{}
		}, "INVALID_REQUEST", delegationMalformed},
		{"an instance target", func(r *ActionRequest) {
			r.Reference = instance.Reference
		}, "INVALID_REQUEST", delegationTargetSentence},
		{"a type target", func(r *ActionRequest) {
			r.TypeTarget = &TypeActionTarget{Provider: "p", Authority: "a", Type: "t"}
		}, "INVALID_REQUEST", delegationTargetSentence},
		{"a plugin action", func(r *ActionRequest) { r.Route = AccessRoute{} }, "INVALID_REQUEST", delegationTargetSentence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := delegatedRequest()
			tc.mutate(&request)
			err := ValidateActionRequest(request)
			require.Equal(t, tc.code, ErrorCode(err), "%v", err)
			if tc.code != "" {
				var classified *ResourceOperationError
				require.ErrorAs(t, err, &classified)
				require.Equal(t, tc.sentence, classified.Message)
			}
		})
	}
}

func TestCheckActionDelegation(t *testing.T) {
	owned := &sdkaction.Descriptor{
		ID: "borrow", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite, ConnectionOwner: "widgets",
	}
	plain := &sdkaction.Descriptor{ID: "local", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectRead}
	token := delegatedRequest()
	none := token
	none.DelegationToken = nil
	for _, tc := range []struct {
		name       string
		request    ActionRequest
		descriptor *sdkaction.Descriptor
		code       string
		sentence   string
	}{
		{"owner and token", token, owned, "", ""},
		{"no owner and no token", none, plain, "", ""},
		{"owner and no token", none, owned, "DELEGATION_NOT_ACTIVE", delegationInactive},
		{"token and no owner", token, plain, "INVALID_REQUEST", delegationDeclaredNot},
		{"token and no descriptor", token, nil, "INVALID_REQUEST", delegationDeclaredNot},
		{"no token and no descriptor", none, nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckActionDelegation(tc.request, tc.descriptor)
			require.Equal(t, tc.code, ErrorCode(err), "%v", err)
			if tc.code != "" {
				var classified *ResourceOperationError
				require.ErrorAs(t, err, &classified)
				require.Equal(t, tc.sentence, classified.Message)
			}
		})
	}
}

// Planning precedes confirmation and minting. A token, if present, still requires an owner.
func TestActionDescriptorRequestAgreesOnDelegation(t *testing.T) {
	owned := sdkaction.Descriptor{
		ID: "borrow", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite, ConnectionOwner: "widgets",
	}
	plain := owned
	plain.ID, plain.ConnectionOwner = "borrow", ""
	request := delegatedRequest()
	require.NoError(t, ValidateActionDescriptorRequest(request, owned, false))
	require.Equal(t, "INVALID_REQUEST", ErrorCode(ValidateActionDescriptorRequest(request, plain, false)))
	request.DelegationToken = nil
	require.NoError(t, ValidateActionDescriptorRequest(request, owned, false))
	require.NoError(t, ValidateActionDescriptorRequest(request, plain, false))
}

func TestOwnerActionPlansWithoutTokenButNeverLeasesConsumer(t *testing.T) {
	cfg := controllerConfig()
	cfg.Lifecycle = controllerLifecycle(&atomic.Int32{})
	owned := connectionDescriptor("borrow", false)
	owned.ConnectionOwner = "widgets"
	cfg.ConnectionActions = &ConnectionActionRegistration[string]{
		Actions: []sdkaction.Descriptor{owned},
		Action: func(context.Context, *string, ActionRequest) (Value, error) {
			t.Fatal("a direct call ran without a bound delegation")
			return Value{}, nil
		},
	}
	c := newTestController(t, cfg)
	request := delegatedRequest()
	request.DelegationToken = nil
	descriptor, err := ResolveActionDescriptor(t.Context(), c, request, false)
	require.NoError(t, err)
	require.Equal(t, &owned, descriptor)
	for _, pin := range []*sdkaction.Descriptor{nil, descriptor} {
		request.ExpectedDescriptor = pin
		_, err = c.Action(t.Context(), request)
		require.Equal(t, "DELEGATION_NOT_ACTIVE", ErrorCode(err), "must refuse before leasing the unstarted route")
	}
	request.DelegationToken = DelegationToken(delegationTestToken)
	_, err = c.Action(t.Context(), request)
	require.Equal(t, "DELEGATION_NOT_ACTIVE", ErrorCode(err), "only the server can bind a delegation")
}

// The wire form of a request: a delegated request adds exactly field 9 to the bytes of the same request without
// a token, and the bytes of a request without one are what they were before the field existed.
func TestDelegatedActionRequestWireGolden(t *testing.T) {
	deterministic := proto.MarshalOptions{Deterministic: true}
	plain := delegatedRequest()
	plain.DelegationToken = nil
	plainProto, err := ToProtoActionRequest(plain)
	require.NoError(t, err)
	plainBytes, err := deterministic.Marshal(plainProto)
	require.NoError(t, err)
	require.Equal(t,
		"0a0a0a08626f72726f776564"+ // route (1) { connection (1) "borrowed" }
			"1a06626f72726f77"+ // action (3) "borrow"
			"22020a00", // input (4): the null value
		hex.EncodeToString(plainBytes), "a request without a token keeps its wire bytes")

	delegatedProto, err := ToProtoActionRequest(delegatedRequest())
	require.NoError(t, err)
	delegatedBytes, err := deterministic.Marshal(delegatedProto)
	require.NoError(t, err)
	field9 := protowire.AppendTag(nil, 9, protowire.BytesType)
	field9 = protowire.AppendBytes(field9, []byte(delegationTestToken))
	require.Equal(t, hex.EncodeToString(append(bytes.Clone(plainBytes), field9...)), hex.EncodeToString(delegatedBytes))
	require.Equal(t, "4a20", hex.EncodeToString(field9[:2]), "field 9, 32 bytes")

	decoded, err := FromProtoActionRequest(delegatedProto)
	require.NoError(t, err)
	require.Equal(t, delegatedRequest(), decoded)
	// The decoded token is the request's own copy: the message cannot change it afterwards.
	delegatedProto.DelegationToken[0] ^= 0xff
	require.Equal(t, delegationTestToken, string(decoded.DelegationToken))
}
