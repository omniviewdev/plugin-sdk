package plugin_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	statuspb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	transport "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	credentialpb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// These peer fixtures specify the protocol independently of the encoder and reader.
const (
	trailerDomain     = "omniview.sdk.credential.v1"
	trailerFailureURL = "type.googleapis.com/omniview.sdk.credential.v1.CredentialFailure"
	trailerInfoURL    = "type.googleapis.com/google.rpc.ErrorInfo"
	trailerRequired   = "CREDENTIAL_REQUIRED"
	trailerReauth     = "REAUTHENTICATION_REQUIRED"
	trailerAccess     = "ACCESS_REQUIRED"
	trailerCanary     = "CANARY: untrusted provider diagnostic"
	trailerHeader     = "grpc-status-details-bin"
)

func trailerInfo(reason string) *anypb.Any {
	return &anypb.Any{TypeUrl: trailerInfoURL, Value: cat(text(1, reason), text(2, trailerDomain))}
}

func trailerFailure(data []byte) *anypb.Any {
	return &anypb.Any{TypeUrl: trailerFailureURL, Value: data}
}

func trailerStatus(class codes.Code, details ...*anypb.Any) *statuspb.Status {
	return &statuspb.Status{Code: int32(class), Message: trailerCanary, Details: details}
}

func trailerMarshal(t *testing.T, msg proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal("could not encode test fixture")
	}
	return b
}

type credentialTrailerCase struct {
	name string
	send error
	want *credentialpb.CredentialFailure // nil means no credential classification may escape the boundary.
}

type credentialTrailerPeer struct {
	credentialpb.UnimplementedCredentialPluginServer
	credentialpb.UnimplementedCredentialHostServer
	replies map[string]error
}

func (p *credentialTrailerPeer) reply(key string) error {
	if err := p.replies[key]; err != nil {
		return err
	}
	return status.Error(codes.NotFound, "test fixture not found")
}

func (p *credentialTrailerPeer) Issue(
	_ context.Context, req *credentialpb.IssueRequest,
) (*credentialpb.IssueResult, error) {
	if !req.GetSilent() || len(req.GetInputs()) != 0 {
		return nil, status.Error(codes.FailedPrecondition, "expected silent root issue")
	}
	return nil, p.reply(req.GetOperationId())
}

func (p *credentialTrailerPeer) Watch(
	req *credentialpb.SourceRequest, _ credentialpb.CredentialHost_WatchServer,
) error {
	return p.reply(string(req.GetSourceRef()))
}

func credentialTrailerConn(t *testing.T, server *grpc.Server) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(64 << 10)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Error("credential trailer server failed")
		}
	})
	conn, err := grpc.NewClient("passthrough:///credentials",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	if err != nil {
		t.Fatal("could not create credential trailer client")
	}
	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error("could not close credential trailer client")
		}
	})
	return conn
}

// Every verdict comes from generated RPC calls on bufconn, not a timer. Compare the
// entire status to prove the tested bytes reached the client, even on refusal.
func exerciseCredentialTrailers(t *testing.T, cases []credentialTrailerCase) {
	t.Helper()
	peer := &credentialTrailerPeer{replies: make(map[string]error, len(cases))}
	for _, tc := range cases {
		if tc.send == nil || peer.replies[tc.name] != nil {
			t.Fatal("invalid credential trailer fixture")
		}
		peer.replies[tc.name] = tc.send
	}
	s := grpc.NewServer()
	credentialpb.RegisterCredentialPluginServer(s, peer)
	credentialpb.RegisterCredentialHostServer(s, peer)
	conn := credentialTrailerConn(t, s)
	issuer := credentialpb.NewCredentialPluginClient(conn)
	host := credentialpb.NewCredentialHostClient(conn)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var md metadata.MD
			result, err := issuer.Issue(ctx, &credentialpb.IssueRequest{
				Version: 1, IssuerId: "login", CandidateKey: "candidate", OperationId: tc.name, Silent: true,
			}, grpc.Trailer(&md))
			if result != nil {
				t.Fatal("unexpected successful Issue result")
			}
			checkCredentialTrailer(t, err, md, tc)
			stream, err := host.Watch(ctx, &credentialpb.SourceRequest{Version: 1, SourceRef: []byte(tc.name)})
			if err != nil {
				t.Fatal("could not open credential Watch")
			}
			item, err := stream.Recv()
			if item != nil {
				t.Fatal("unexpected successful Watch item")
			}
			checkCredentialTrailer(t, err, stream.Trailer(), tc)
		})
	}
}

type unformattableCredentialError struct{ cause error }

func (unformattableCredentialError) Error() string   { panic("formatted an untrusted RPC error") }
func (e unformattableCredentialError) Unwrap() error { return e.cause }

func checkCredentialTrailer(t *testing.T, err error, md metadata.MD, tc credentialTrailerCase) {
	t.Helper()
	sent := status.Convert(tc.send).Proto()
	wire := &statuspb.Status{}
	encoded := trailerMarshal(t, sent)
	if len(sent.GetDetails()) != 0 {
		if values := md.Get(trailerHeader); len(values) != 1 || values[0] != string(encoded) {
			t.Fatal("generated client did not receive the original binary trailer")
		}
	}
	// The gRPC error may already have merged duplicate fields that the raw trailer retains.
	if proto.Unmarshal(encoded, wire) != nil {
		t.Fatal("could not decode fixture status")
	}
	if err == nil || !proto.Equal(status.Convert(err).Proto(), wire) {
		t.Fatal("generated client did not receive the fixture status")
	}
	for _, input := range []error{err, unformattableCredentialError{cause: err}} {
		got, ok := transport.CredentialFailureFromError(input, md)
		if ok != (tc.want != nil) || !proto.Equal(got, tc.want) {
			t.Fatal("wrong credential trailer verdict or classified fields")
		}
	}
}

func TestCredentialStatusRoundTrip(t *testing.T) {
	var cases []credentialTrailerCase
	for _, tc := range []struct {
		name  string
		class codes.Code
		f     *credentialpb.CredentialFailure
	}{
		{"binding", codes.Unauthenticated, &credentialpb.CredentialFailure{Code: trailerRequired, Slot: "api"}},
		{"signin", codes.Unauthenticated, &credentialpb.CredentialFailure{Code: trailerReauth, Slot: "api"}},
		{"root_signin", codes.Unauthenticated, &credentialpb.CredentialFailure{Code: trailerReauth}},
		{"grant", codes.PermissionDenied, &credentialpb.CredentialFailure{Code: trailerAccess, Slot: "api"}},
		{"root_grant", codes.PermissionDenied, &credentialpb.CredentialFailure{Code: trailerAccess}},
		{"suggestion", codes.PermissionDenied, &credentialpb.CredentialFailure{
			Code: trailerAccess, SuggestedIssuer: &credentialpb.IssuerRef{Plugin: "provider", Issuer: "login"},
		}},
	} {
		err := transport.CredentialRPCError(tc.f)
		p := status.Convert(err).Proto()
		if status.Code(err) != tc.class || p.GetMessage() != "credential request failed" || len(p.GetDetails()) != 2 {
			t.Fatalf("%s: wrong local status class, text or detail count", tc.name)
		}
		info, body := p.GetDetails()[0], p.GetDetails()[1]
		if body.GetTypeUrl() == trailerInfoURL {
			info, body = body, info
		}
		if !proto.Equal(info, trailerInfo(tc.f.GetCode())) || !proto.Equal(body, trailerFailure(trailerMarshal(t, tc.f))) {
			t.Fatalf("%s: encoder did not produce the specified credential details", tc.name)
		}
		cases = append(cases, credentialTrailerCase{tc.name, err, tc.f})
	}
	// Neither the order of details nor the order of fields within either Any.Value is significant.
	// Only the admitted pair survives the peer's untrusted message.
	want := &credentialpb.CredentialFailure{Code: trailerRequired, Slot: "api"}
	body := trailerFailure(cat(text(2, "api"), text(1, trailerRequired)))
	info := &anypb.Any{TypeUrl: trailerInfoURL, Value: cat(text(2, trailerDomain), text(1, trailerRequired))}
	const auth = codes.Unauthenticated
	cases = append(cases,
		credentialTrailerCase{"peer_info_first", status.ErrorProto(trailerStatus(auth, info, body)), want},
		credentialTrailerCase{"peer_failure_first", status.ErrorProto(trailerStatus(auth, body, info)), want},
	)
	exerciseCredentialTrailers(t, cases)
}

func TestCredentialStatusRejectsInvalidFailures(t *testing.T) {
	withIssuer := func() *credentialpb.CredentialFailure {
		return &credentialpb.CredentialFailure{
			Code: trailerAccess, SuggestedIssuer: &credentialpb.IssuerRef{Plugin: "provider", Issuer: "login"},
		}
	}
	top, nested, dupCode, dupIssuer := withIssuer(), withIssuer(), withIssuer(), withIssuer()
	top.ProtoReflect().SetUnknown(text(63, trailerCanary))
	nested.GetSuggestedIssuer().ProtoReflect().SetUnknown(text(63, trailerCanary))
	dupCode.ProtoReflect().SetUnknown(text(1, trailerAccess))
	dupIssuer.GetSuggestedIssuer().ProtoReflect().SetUnknown(text(2, "login"))
	var cases []credentialTrailerCase
	for _, tc := range []struct {
		name string
		f    *credentialpb.CredentialFailure
	}{
		{"nil", nil}, {"empty", &credentialpb.CredentialFailure{}},
		{"no_code", &credentialpb.CredentialFailure{Slot: "api"}},
		{"future", &credentialpb.CredentialFailure{Code: "FUTURE_CODE", Slot: "api"}},
		{"missing_slot", &credentialpb.CredentialFailure{Code: trailerRequired}},
		{"invalid_slot", &credentialpb.CredentialFailure{Code: trailerAccess, Slot: trailerCanary}},
		{"oversized", &credentialpb.CredentialFailure{Code: trailerRequired, Slot: strings.Repeat("s", 1025)}},
		{"empty_issuer", &credentialpb.CredentialFailure{Code: trailerAccess, SuggestedIssuer: &credentialpb.IssuerRef{}}},
		{"invalid_issuer", &credentialpb.CredentialFailure{
			Code: trailerAccess, SuggestedIssuer: &credentialpb.IssuerRef{Plugin: "provider", Issuer: trailerCanary},
		}},
		{"suggestion_for_binding", &credentialpb.CredentialFailure{
			Code: trailerRequired, Slot: "api", SuggestedIssuer: withIssuer().GetSuggestedIssuer(),
		}},
		{"suggestion_for_signin", &credentialpb.CredentialFailure{
			Code: trailerReauth, SuggestedIssuer: withIssuer().GetSuggestedIssuer(),
		}},
		{"unknown_field", top}, {"unknown_nested", nested}, {"duplicate_code", dupCode}, {"duplicate_nested", dupIssuer},
	} {
		cases = append(cases, invalidLocalCredentialStatus(t, tc.name+"/local", tc.f))
		var raw []byte
		if tc.f != nil {
			raw = trailerMarshal(t, tc.f)
		}
		class := codes.Unauthenticated
		if tc.f.GetCode() == trailerAccess {
			class = codes.PermissionDenied
		}
		peer := trailerStatus(class, trailerInfo(tc.f.GetCode()), trailerFailure(raw))
		cases = append(cases, credentialTrailerCase{tc.name + "/peer", status.ErrorProto(peer), nil})
	}
	// Unknown storage is never a local substitute for an omitted, otherwise valid slot.
	hidden := &credentialpb.CredentialFailure{Code: trailerRequired}
	hidden.ProtoReflect().SetUnknown(text(2, "hidden"))
	invalidUTF8 := &credentialpb.CredentialFailure{Code: trailerRequired, Slot: "\xff"}
	cases = append(cases, invalidLocalCredentialStatus(t, "hidden_local_slot", hidden),
		invalidLocalCredentialStatus(t, "invalid_local_utf8", invalidUTF8))
	exerciseCredentialTrailers(t, cases)
}

func invalidLocalCredentialStatus(t *testing.T, name string, f *credentialpb.CredentialFailure) credentialTrailerCase {
	t.Helper()
	err := transport.CredentialRPCError(f)
	want := &statuspb.Status{Code: int32(codes.Internal), Message: "invalid credential failure"}
	if !proto.Equal(status.Convert(err).Proto(), want) {
		t.Fatalf("%s: invalid local failure did not produce a fixed, detail-free Internal status", name)
	}
	return credentialTrailerCase{name, err, nil}
}

func TestCredentialStatusRejectsUntrustedDetails(t *testing.T) {
	const auth = codes.Unauthenticated
	reason, domain := text(1, trailerRequired), text(2, trailerDomain)
	slot := text(2, "api")
	info, body := trailerInfo(trailerRequired), trailerFailure(cat(reason, slot))
	foreign := &anypb.Any{TypeUrl: "type.googleapis.com/google.rpc.LocalizedMessage", Value: text(2, trailerCanary)}
	var cases []credentialTrailerCase
	reject := func(name string, class codes.Code, details ...*anypb.Any) {
		cases = append(cases, credentialTrailerCase{name, status.ErrorProto(trailerStatus(class, details...)), nil})
	}
	reject("neither_detail", auth)
	reject("no_failure", auth, info)
	reject("no_info", auth, body)
	reject("duplicate_failure", auth, body, body)
	reject("duplicate_info", auth, info, info)
	reject("extra_failure", auth, info, body, body)
	reject("conflicting_info", auth, info, body, trailerInfo(trailerReauth))
	reject("extra_foreign_detail", auth, body, info, foreign)
	reject("replaced_info", auth, body, foreign)
	reject("replaced_failure", auth, foreign, info)
	reject("empty_any", auth, info, &anypb.Any{})
	reject("failure_url_alias", auth, info, &anypb.Any{
		TypeUrl: "foreign/omniview.sdk.credential.v1.CredentialFailure", Value: body.GetValue(),
	})
	reject("info_url_alias", auth, body, &anypb.Any{
		TypeUrl: "https://type.googleapis.com/google.rpc.ErrorInfo", Value: info.GetValue(),
	})
	reject("failure_url_suffix", auth, info, &anypb.Any{TypeUrl: trailerFailureURL + "/", Value: body.GetValue()})
	reject("truncated_failure", auth, info, trailerFailure(cat(reason, []byte{0x12, 0x02, 's'})))
	reject("explicit_empty_slot", auth, info, trailerFailure(cat(reason, blob(2, nil))))
	reject("invalid_failure_utf8", auth, info, trailerFailure(cat(reason, blob(2, []byte{0xff}))))
	reject("duplicate_slot", auth, info, trailerFailure(cat(reason, slot, slot)))
	reject("conflicting_codes", auth, info, trailerFailure(cat(text(1, "FUTURE_CODE"), reason, slot)))
	reject("wrong_auth_class", codes.PermissionDenied, info, body)
	reject("wrong_grant_class", auth, trailerInfo(trailerAccess), trailerFailure(text(1, trailerAccess)))
	reject("canceled", codes.Canceled, info, body)
	reject("deadline", codes.DeadlineExceeded, info, body)
	reject("unavailable", codes.Unavailable, info, body)
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"empty", nil}, {"no_reason", domain}, {"no_domain", reason},
		{"wrong_domain", cat(reason, text(2, "omniview.resource.v2"))},
		{"wrong_reason", cat(text(1, trailerReauth), domain)},
		{"duplicate_reason", cat(reason, domain, reason)}, {"duplicate_domain", cat(domain, domain, reason)},
		{"conflicting_reason", cat(text(1, "FUTURE_CODE"), reason, domain)},
		{"metadata", cat(domain, reason, blob(3, text(2, trailerCanary)))},
		{"empty_metadata", cat(reason, domain, blob(3, nil))},
		{"unknown_field", cat(reason, domain, blob(63, nil))},
		{"truncated", cat(reason, []byte{0x12, 0x02, 'd'})},
		{"wrong_wire_type", cat(reason, []byte{0x10, 1})},
		{"overlong_tag", cat([]byte{0x8a, 0x00}, reason[1:], domain)},
		{"overlong_length", cat([]byte{0x0a, 0x80 | byte(len(trailerRequired)), 0x00}, []byte(trailerRequired), domain)},
		{"oversized", bytes.Repeat([]byte{'s'}, 1025)},
	} {
		reject("info_"+tc.name, auth, body, &anypb.Any{TypeUrl: trailerInfoURL, Value: tc.raw})
	}
	for _, detail := range []*anypb.Any{info, body} {
		extra := proto.CloneOf(detail)
		extra.ProtoReflect().SetUnknown(blob(63, nil))
		if detail == info {
			reject("unknown_info_envelope_field", auth, extra, body)
		} else {
			reject("unknown_failure_envelope_field", auth, info, extra)
		}
	}
	extra := trailerStatus(auth, info, body)
	extra.ProtoReflect().SetUnknown(blob(63, nil))
	cases = append(cases, credentialTrailerCase{"unknown_status_field", status.ErrorProto(extra), nil})
	exerciseCredentialTrailers(t, cases)
}

func TestCredentialStatusByteLimit(t *testing.T) {
	const limit = 1024 // Pin the chosen total limit independently, with otherwise valid trailers.
	want := &credentialpb.CredentialFailure{Code: trailerReauth}
	var cases []credentialTrailerCase
	for _, tc := range []struct {
		name string
		size int
		want *credentialpb.CredentialFailure
	}{{"below", limit - 1, want}, {"at", limit, want}, {"above", limit + 1, nil}} {
		p := trailerStatus(codes.Unauthenticated, trailerInfo(trailerReauth), trailerFailure(trailerMarshal(t, want)))
		// Keep the message length in the two-byte varint range on either side of this trim.
		p.Message = strings.Repeat("x", tc.size)
		overhead := proto.Size(p) - len(p.GetMessage())
		p.Message = p.GetMessage()[:tc.size-overhead]
		if proto.Size(p) != tc.size {
			t.Fatal("wrong credential status boundary fixture size")
		}
		cases = append(cases, credentialTrailerCase{tc.name, status.ErrorProto(p), tc.want})
	}
	exerciseCredentialTrailers(t, cases)
}

func TestCredentialStatusLeavesOtherErrorsAlone(t *testing.T) {
	valid := transport.CredentialRPCError(&credentialpb.CredentialFailure{Code: trailerReauth})
	md := metadata.Pairs(trailerHeader, string(trailerMarshal(t, status.Convert(valid).Proto())))
	for _, err := range []error{
		nil, errors.New(trailerCanary), context.Canceled, context.DeadlineExceeded,
		unformattableCredentialError{cause: context.Canceled}, unformattableCredentialError{cause: context.DeadlineExceeded},
		status.Error(codes.PermissionDenied, trailerAccess),
		errors.Join(valid, context.Canceled), errors.Join(context.DeadlineExceeded, valid),
		errors.Join(valid, errors.New(trailerCanary)),
	} {
		if f, ok := transport.CredentialFailureFromError(err, md); ok || f != nil {
			t.Fatal("unrelated, ambiguous or context error became a credential failure")
		}
	}
	// Even a valid classified gRPC error is insufficient without its original trailer.
	for _, missing := range []metadata.MD{nil, {}, metadata.Pairs(trailerHeader, ""),
		{trailerHeader: {md.Get(trailerHeader)[0], md.Get(trailerHeader)[0]}}} {
		if f, ok := transport.CredentialFailureFromError(valid, missing); ok || f != nil {
			t.Fatal("missing, empty or ambiguous binary trailers became a credential failure")
		}
	}
}

func TestCredentialStatusRejectsNormalizedTrailers(t *testing.T) {
	const auth = codes.Unauthenticated
	failure := text(1, trailerReauth)
	valid := func() *statuspb.Status {
		return trailerStatus(auth, trailerInfo(trailerReauth), trailerFailure(failure))
	}
	code, message, oversize, url, value := valid(), valid(), valid(), valid(), valid()
	// Marshal these tags verbatim. The generated receiver sees an ordinary valid
	// pair after gRPC merges the duplicate, but its original trailer is inadmissible.
	code.ProtoReflect().SetUnknown(uintField(1, uint64(auth)))
	message.ProtoReflect().SetUnknown(text(2, "short"))
	oversize.Message = strings.Repeat("x", 2048)
	oversize.ProtoReflect().SetUnknown(text(2, "short"))
	url.GetDetails()[0].ProtoReflect().SetUnknown(text(1, trailerInfoURL))
	value.GetDetails()[1].ProtoReflect().SetUnknown(blob(2, failure))
	var cases []credentialTrailerCase
	for _, tc := range []struct {
		name string
		send *statuspb.Status
	}{
		{"duplicate_status_code", code}, {"duplicate_status_message", message},
		{"oversize_before_normalization", oversize}, {"duplicate_type_url", url}, {"duplicate_value", value},
	} {
		cases = append(cases, credentialTrailerCase{tc.name, status.ErrorProto(tc.send), nil})
	}
	exerciseCredentialTrailers(t, cases)
}

func TestCredentialStatusRawEnvelopeFields(t *testing.T) {
	const auth = codes.Unauthenticated
	err := status.Error(auth, trailerCanary)
	code := uintField(1, uint64(auth))
	info := blob(3, trailerMarshal(t, trailerInfo(trailerReauth)))
	kind := text(1, trailerFailureURL)
	value := blob(2, text(1, trailerReauth))
	body := blob(3, cat(value, kind))
	for _, tc := range []struct {
		name string
		raw  []byte
		ok   bool
	}{
		{"arbitrary_order_without_message", cat(body, info, code), true},
		{"empty_message", cat(blob(2, nil), body, code, info), true},
		{"class_mismatch", cat(info, body, uintField(1, uint64(codes.PermissionDenied))), false},
		{"missing_code", cat(info, body), false},
		{"overlong_code", cat(info, body, []byte{8, 0x90, 0}), false},
		{"overlong_tag", cat(code, info, body, []byte{0x92, 0, 0}), false},
		{"unknown_status_field", cat(code, info, body, blob(4, nil)), false},
		{"malformed_status_length", cat(code, info, body, []byte{0x12, 0xff}), false},
		{"overlong_status_length", cat(code, info, body, []byte{0x12, 0x80, 0}), false},
		{"truncated_status_message", cat(code, info, body, []byte{0x12, 3, 'x'}), false},
		{"invalid_status_utf8", cat(code, info, body, blob(2, []byte{0xff})), false},
		{"empty_any", cat(code, info, blob(3, nil)), false},
		{"incomplete_any", cat(code, info, blob(3, kind)), false},
		{"overlong_any_value", cat(code, info, blob(3, cat(kind, []byte{0x12, 0x80, 0}))), false},
		{"third_any_field", cat(code, info, blob(3, cat(value, kind, blob(4, nil)))), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ok := transport.CredentialFailureFromError(err, metadata.Pairs(trailerHeader, string(tc.raw)))
			if ok != tc.ok || (!ok && f != nil) || (ok && f.GetCode() != trailerReauth) {
				t.Fatal("wrong original status envelope verdict")
			}
		})
	}
}

func TestCredentialStatusRefusesBeforeCopy(t *testing.T) {
	const auth = codes.Unauthenticated
	// Prepare both the original trailer and the gRPC error *before* measuring the SDK reader.
	check := func(t *testing.T, p *statuspb.Status, multiple bool) {
		t.Helper()
		err := status.ErrorProto(p)
		raw := string(trailerMarshal(t, p))
		md := metadata.Pairs(trailerHeader, raw)
		if multiple {
			md[trailerHeader] = make([]string, 4096)
			md[trailerHeader][0] = raw
		}
		allocs := testing.AllocsPerRun(32, func() {
			if f, ok := transport.CredentialFailureFromError(err, md); ok || f != nil {
				t.Fatal("inadmissible status escaped preflight")
			}
		})
		if allocs != 0 {
			t.Fatalf("refusing the %d-byte, %d-detail status allocated %.1f times", len(raw), len(p.GetDetails()), allocs)
		}
		t.Logf("%d trailer bytes, %d details, %d headers: %.0f allocations", len(raw), len(p.GetDetails()),
			len(md.Get(trailerHeader)), allocs)
	}
	for _, tc := range []struct {
		name string
		size int
	}{{"8KiB_detail", 8192}, {"64KiB_detail", 65536}} {
		t.Run(tc.name, func(t *testing.T) { check(t, trailerStatus(auth, trailerFailure(make([]byte, tc.size))), false) })
	}
	info, failure := trailerInfo(trailerReauth), trailerFailure(text(1, trailerReauth))
	for _, tc := range []struct {
		name  string
		count int
	}{{"many_details_under_byte_limit", 128}, {"many_details_over_byte_limit", 4096}} {
		t.Run(tc.name, func(t *testing.T) {
			details := make([]*anypb.Any, tc.count)
			details[0], details[1] = info, failure
			for i := range details[2:] {
				details[i+2] = &anypb.Any{}
			}
			check(t, trailerStatus(auth, details...), false)
		})
	}
	t.Run("many_headers", func(t *testing.T) { check(t, trailerStatus(auth, info, failure), true) })
}
