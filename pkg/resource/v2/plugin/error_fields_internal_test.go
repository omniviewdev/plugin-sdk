package plugin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The field map of a provider error rides in the gRPC status as a BadRequest
// detail, beside the ErrorInfo and the LocalizedMessage. Like the sentence it is
// not a field of a resource message, so contract.ResourceWire does not move.

func fieldsError(code, message string, fields map[string]string) *resourcev2.ResourceOperationError {
	return &resourcev2.ResourceOperationError{
		Err:     errors.New(nativeDiagnostic),
		Code:    code,
		Title:   "Invalid request",
		Message: message,
		Fields:  fields,
	}
}

func badRequests(st *status.Status) []*errdetails.BadRequest {
	var out []*errdetails.BadRequest
	for _, d := range st.Details() {
		if m, ok := d.(*errdetails.BadRequest); ok {
			out = append(out, m)
		}
	}
	return out
}

func badRequest(t *testing.T, violations ...[2]string) *anypb.Any {
	t.Helper()
	m := &errdetails.BadRequest{}
	for _, v := range violations {
		m.FieldViolations = append(m.FieldViolations, &errdetails.BadRequest_FieldViolation{Field: v[0], Description: v[1]})
	}
	return anyOf(t, m)
}

func TestFieldMapCrossesTheResourceTransport(t *testing.T) {
	want := map[string]string{
		"/replicas":       "Replicas must be zero or more.",
		"/template/image": "The image name is empty.",
	}
	got := asTyped(t, catalogError(t, fieldsError("INVALID_INPUT", "The request has errors.", want)))
	if got.Code != "INVALID_INPUT" || got.Message != "The request has errors." {
		t.Fatalf("class or sentence lost: %+v", got)
	}
	if !maps.Equal(got.Fields, want) {
		t.Fatalf("fields = %v, want %v", got.Fields, want)
	}
	if got.Title != "" || len(got.Suggestions) != 0 {
		t.Fatalf("title or suggestions crossed: %+v", got)
	}
}

func TestFieldMapIsSentSortedByKey(t *testing.T) {
	fields := map[string]string{"/c": "C.", "/a": "A.", "/b": "B.", "/a/x": "AX."}
	st := status.Convert(rpcErrorContext(context.Background(), "test", fieldsError("INVALID_INPUT", "Bad.", fields)))
	details := badRequests(st)
	if len(details) != 1 {
		t.Fatalf("want one BadRequest detail, got %d", len(details))
	}
	var keys []string
	for _, v := range details[0].GetFieldViolations() {
		keys = append(keys, v.GetField())
		if v.GetDescription() != fields[v.GetField()] {
			t.Fatalf("description of %q = %q", v.GetField(), v.GetDescription())
		}
	}
	if strings.Join(keys, ",") != "/a,/a/x,/b,/c" {
		t.Fatalf("violations not sorted by key: %v", keys)
	}
}

// The largest status an error can carry: 32 entries of the largest key and value
// beside the largest sentence. It must cross a real transport whole. Its encoded
// size is what docs/resource-v2-contracts.md states.
func TestLargestFieldMapAndSentenceCrossTogether(t *testing.T) {
	fields := make(map[string]string, MaxErrorFields)
	for i := range MaxErrorFields {
		prefix := fmt.Sprintf("/%02d", i)
		fields[prefix+strings.Repeat("k", MaxErrorFieldKeyBytes-len(prefix))] = strings.Repeat("v", MaxErrorFieldValueBytes)
	}
	sentence := strings.Repeat("s", MaxErrorMessageBytes)
	err := fieldsError("INVALID_INPUT", sentence, fields)
	got := asTyped(t, catalogError(t, err))
	if got.Message != sentence || !maps.Equal(got.Fields, fields) {
		t.Fatalf("the largest status did not arrive whole: %d byte sentence, %d entries", len(got.Message), len(got.Fields))
	}
	st := status.Convert(rpcErrorContext(context.Background(), "test", err))
	encoded, marshalErr := proto.Marshal(st.Proto())
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	// The trailer carries the status base64-encoded (grpc-status-details-bin).
	trailer := (len(encoded) + 2) / 3 * 4
	if trailer < 20<<10 || trailer > 24<<10 {
		t.Fatalf("the largest status is %d bytes in the trailer; the docs say about 22 KiB", trailer)
	}
}

func TestFieldMapAtItsBoundsCrosses(t *testing.T) {
	longest := "/" + strings.Repeat("k", MaxErrorFieldKeyBytes-1)
	fields := map[string]string{longest: strings.Repeat("v", MaxErrorFieldValueBytes)}
	for i := 1; i < MaxErrorFields; i++ {
		fields[fmt.Sprintf("/f%d", i)] = "Sentence."
	}
	if len(fields) != MaxErrorFields {
		t.Fatalf("setup: %d entries", len(fields))
	}
	got := asTyped(t, catalogError(t, fieldsError("INVALID_INPUT", "Bad.", fields)))
	if !maps.Equal(got.Fields, fields) {
		t.Fatalf("a map at its bounds did not arrive: %d entries", len(got.Fields))
	}
}

// The map is a second channel for the same kind of text as the sentence. It crosses
// only when a sentence is carried: a missing, over-long or invalid sentence takes the
// map with it.
func TestFieldMapCrossesOnlyWithACarriedSentence(t *testing.T) {
	fields := map[string]string{"/a": "Sentence."}
	for name, message := range map[string]string{
		"no sentence":               "",
		"an over-long sentence":     strings.Repeat("s", MaxErrorMessageBytes+1),
		"an invalid UTF-8 sentence": "bad \xff text",
	} {
		t.Run(name, func(t *testing.T) {
			wire := rpcErrorContext(context.Background(), "test", fieldsError("INVALID_INPUT", message, fields))
			st := status.Convert(wire)
			if len(localizedMessages(st)) != 0 {
				t.Fatalf("setup: the sentence was carried: %v", st.Details())
			}
			if got := badRequests(st); len(got) != 0 {
				t.Fatalf("a map crossed without a sentence: %v", got)
			}
			got := asTyped(t, catalogError(t, fieldsError("INVALID_INPUT", message, fields)))
			if got.Code != "INVALID_INPUT" || got.Message != "" || got.Fields != nil {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// A typed PROVIDER_ERROR is what the SDK itself sends for what the provider did not
// classify. Its text and its map never cross, on either side.
func TestTypedProviderErrorCarriesNoFieldMap(t *testing.T) {
	fields := map[string]string{"/a": "Sentence."}
	wire := rpcErrorContext(context.Background(), "test", fieldsError("PROVIDER_ERROR", "Bad.", fields))
	if got := badRequests(status.Convert(wire)); len(got) != 0 {
		t.Fatalf("the encoder sent a map for PROVIDER_ERROR: %v", got)
	}
	crafted := craftedStatus(codes.Internal,
		info(t, "PROVIDER_ERROR", resourceErrorDomain),
		sentence(t, "en", "Bad."),
		badRequest(t, [2]string{"/a", "Sentence."}))
	got := asTyped(t, domainError(crafted))
	if got.Code != "PROVIDER_ERROR" || got.Fields != nil {
		t.Fatalf("the decoder admitted a map for PROVIDER_ERROR: %+v", got)
	}
}

// A map that breaks a bound is dropped whole, never cut, and the class and the
// sentence arrive as they would without it.
func TestOverBoundFieldMapArrivesAsNoMap(t *testing.T) {
	many := map[string]string{}
	for i := range MaxErrorFields + 1 {
		many[fmt.Sprintf("/f%d", i)] = "Sentence."
	}
	cases := []struct {
		name   string
		fields map[string]string
	}{
		{"33 entries", many},
		{"a 257-byte key", map[string]string{"/" + strings.Repeat("k", MaxErrorFieldKeyBytes): "Sentence."}},
		{"a 201-byte value", map[string]string{"/a": strings.Repeat("v", MaxErrorFieldValueBytes+1)}},
		{"a multi-byte value over the bound in bytes", map[string]string{
			"/a": strings.Repeat("é", MaxErrorFieldValueBytes/2+1),
		}},
		{"an invalid UTF-8 value", map[string]string{"/a": "bad \xff text"}},
		{"an invalid UTF-8 key", map[string]string{"/a\xff": "Sentence."}},
		{"an empty value", map[string]string{"/a": ""}},
		{"an empty key", map[string]string{"": "Sentence."}},
		{"a key with a NUL", map[string]string{"/a\x00b": "Sentence."}},
		{"a key with a newline", map[string]string{"/a\nb": "Sentence."}},
		{"a key with DEL", map[string]string{"/a\x7fb": "Sentence."}},
		{"a value with a NUL", map[string]string{"/a": "Sen\x00tence."}},
		{"a value with a newline", map[string]string{"/a": "Line one.\nLine two."}},
		{"a value with a tab", map[string]string{"/a": "Tab\there."}},
		{"a value with a C1 control", map[string]string{"/a": "Next\u0085line."}},
		{"a key that is not a JSON Pointer", map[string]string{"replicas": "Sentence."}},
		{"a key with a bad escape", map[string]string{"/a~2b": "Sentence."}},
		{"a key that ends in a bare tilde", map[string]string{"/a~": "Sentence."}},
		{"one bad entry among good ones", map[string]string{"/ok": "Sentence.", "bad": "Sentence."}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wire := rpcErrorContext(context.Background(), "test", fieldsError("INVALID_INPUT", "Bad.", c.fields))
			if got := badRequests(status.Convert(wire)); len(got) != 0 {
				t.Fatalf("an invalid map was sent: %v", got)
			}
			got := asTyped(t, catalogError(t, fieldsError("INVALID_INPUT", "Bad.", c.fields)))
			if got.Code != "INVALID_INPUT" || got.Message != "Bad." || got.Fields != nil {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestEscapedJSONPointerKeysCross(t *testing.T) {
	fields := map[string]string{"/a~0b": "Tilde.", "/a~1b": "Slash.", "/": "Empty name.", "/items/0/name": "Index."}
	got := asTyped(t, catalogError(t, fieldsError("INVALID_INPUT", "Bad.", fields)))
	if !maps.Equal(got.Fields, fields) {
		t.Fatalf("fields = %v", got.Fields)
	}
}

// What the provider did not classify carries nothing, and neither does a class the
// SDK does not review: the map goes only where the sentence may go.
func TestFieldMapCrossesOnlyWhereTheSentenceMayCross(t *testing.T) {
	fields := map[string]string{"/a": "Sentence."}
	t.Run("an unclassified error", func(t *testing.T) {
		got := asTyped(t, catalogError(t, errors.New(nativeDiagnostic)))
		if got.Code != "PROVIDER_ERROR" || got.Fields != nil {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("an unreviewed class", func(t *testing.T) {
		wire := rpcErrorContext(context.Background(), "test", fieldsError("MADE_UP", "Bad.", fields))
		if got := badRequests(status.Convert(wire)); len(got) != 0 {
			t.Fatalf("map sent for an unreviewed class: %v", got)
		}
	})
	t.Run("an encoder that carries no sentence", func(t *testing.T) {
		for name, wire := range map[string]error{
			"rpcError":         rpcError(fieldsError("INVALID_INPUT", "Bad.", fields)),
			"ResourceRPCError": ResourceRPCError(fieldsError("INVALID_INPUT", "Bad.", fields)),
		} {
			st := status.Convert(wire)
			if got := badRequests(st); len(got) != 0 || len(localizedMessages(st)) != 0 {
				t.Fatalf("%s sent provider text: %v", name, st.Details())
			}
		}
	})
	t.Run("a wrapped classified error", func(t *testing.T) {
		got := asTyped(t, catalogError(t, fmt.Errorf("context: %w", fieldsError("INVALID_INPUT", "Bad.", fields))))
		if !maps.Equal(got.Fields, fields) {
			t.Fatalf("fields = %v", got.Fields)
		}
	})
	t.Run("a cancellation", func(t *testing.T) {
		wire := rpcErrorContext(context.Background(), "test", context.Canceled)
		if got := badRequests(status.Convert(wire)); len(got) != 0 {
			t.Fatalf("got %v", got)
		}
	})
}

func TestErrorWithoutFieldsSendsNoBadRequest(t *testing.T) {
	for _, k := range kubernetesErrors {
		t.Run(k.code, func(t *testing.T) {
			st := status.Convert(rpcErrorContext(context.Background(), "test", k.typed()))
			if got := badRequests(st); len(got) != 0 {
				t.Fatalf("a BadRequest detail without a map: %v", got)
			}
			if got := asTyped(t, catalogError(t, k.typed())); got.Fields != nil {
				t.Fatalf("map invented: %v", got.Fields)
			}
		})
	}
}

func TestFieldMapNeverAppearsInErrorText(t *testing.T) {
	err := fieldsError("INVALID_INPUT", "Bad.", map[string]string{"/secret-place": "A-PUBLIC-SENTENCE."})
	leaks := func(text string) bool {
		return strings.Contains(text, "secret-place") || strings.Contains(text, "A-PUBLIC-SENTENCE")
	}
	if text := err.Error(); leaks(text) {
		t.Fatalf("Error() carries the map: %s", text)
	}
	received := asTyped(t, catalogError(t, err))
	if text := received.Error(); leaks(text) {
		t.Fatalf("a received error's text carries the map: %s", text)
	}
	if st := receivedStatus(t, catalogError(t, err)); strings.Contains(st.Message(), "A-PUBLIC-SENTENCE") {
		t.Fatalf("status text carries the map: %q", st.Message())
	}
}

func TestNativeDiagnosticStaysOffTheWireWithAFieldMap(t *testing.T) {
	st := receivedStatus(t, catalogError(t, fieldsError("INVALID_INPUT", "Bad.", map[string]string{"/a": "Sentence."})))
	raw, err := proto.Marshal(st.Proto())
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"NATIVE-SECRET", "/Users/someone", "x509", "Invalid request"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("%q reached the wire", leak)
		}
	}
}

// The reader trusts nothing it does not bound.
func TestReaderDropsAHostileFieldMapWhole(t *testing.T) {
	infoDetail := info(t, "INVALID_INPUT", resourceErrorDomain)
	carried := sentence(t, "en", "Bad.")
	good := [2]string{"/a", "Sentence."}
	tooMany := make([][2]string, 0, MaxErrorFields+1)
	for i := range MaxErrorFields + 1 {
		tooMany = append(tooMany, [2]string{fmt.Sprintf("/f%d", i), "Sentence."})
	}
	other := [2]string{"/b", "Other."}
	longValue := [2]string{"/b", strings.Repeat("v", MaxErrorFieldValueBytes+1)}
	longKey := [2]string{"/" + strings.Repeat("k", MaxErrorFieldKeyBytes), "Other."}
	notPointer := [2]string{"b", "Other."}
	late := [2]string{"/z", "Late."}
	justA := map[string]string{"/a": "Sentence."}
	malformed := &anypb.Any{TypeUrl: anyOf(t, &errdetails.BadRequest{}).GetTypeUrl(), Value: []byte{0xff, 0xff, 0xff}}
	huge := make([][2]string, 0, 4096)
	for i := range 4096 {
		huge = append(huge, [2]string{fmt.Sprintf("/f%d", i), "Sentence."})
	}
	// withClass is the status details of a classified error and its carried
	// sentence, followed by maps.
	withClass := func(details ...*anypb.Any) []*anypb.Any {
		return append([]*anypb.Any{infoDetail, carried}, details...)
	}
	cases := []struct {
		name    string
		details []*anypb.Any
		want    map[string]string
	}{
		{"a valid map", withClass(badRequest(t, good, other)), map[string]string{"/a": "Sentence.", "/b": "Other."}},
		{"a map before the class and the sentence", []*anypb.Any{badRequest(t, good), infoDetail, carried}, justA},
		{"a map without a sentence", []*anypb.Any{infoDetail, badRequest(t, good)}, nil},
		{"a map beside a sentence in another language", []*anypb.Any{
			infoDetail, sentence(t, "fr", "Mauvais."), badRequest(t, good),
		}, nil},
		{"a map beside an over-long sentence", []*anypb.Any{
			infoDetail, sentence(t, "en", strings.Repeat("s", MaxErrorMessageBytes+1)), badRequest(t, good),
		}, nil},
		{"a map with a control character", withClass(badRequest(t, [2]string{"/a", "Line\none."})), nil},
		{"a malformed first map is not replaced by a later one", withClass(malformed, badRequest(t, good)), nil},
		{"an over-size first map is not replaced by a later one",
			withClass(badRequest(t, huge...), badRequest(t, good)), nil},
		{"a map with no class", []*anypb.Any{badRequest(t, good)}, nil},
		{"a duplicate key", withClass(badRequest(t, good, [2]string{"/a", "Again."})), nil},
		{"a key that is not a pointer", withClass(badRequest(t, good, notPointer)), nil},
		{"an empty key", withClass(badRequest(t, [2]string{"", "Other."})), nil},
		{"an empty value", withClass(badRequest(t, [2]string{"/b", ""})), nil},
		{"an over-long value", withClass(badRequest(t, longValue)), nil},
		{"an over-long key", withClass(badRequest(t, longKey)), nil},
		{"33 violations", withClass(badRequest(t, tooMany...)), nil},
		{"a bad first map is not replaced by a later one", withClass(badRequest(t, notPointer), badRequest(t, good)), nil},
		{"a good first map is not extended by a later one", withClass(badRequest(t, good), badRequest(t, late)), justA},
		{"an empty map", withClass(badRequest(t)), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := domainError(craftedStatus(codes.InvalidArgument, c.details...))
			var typed *resourcev2.ResourceOperationError
			if !errors.As(got, &typed) {
				if c.name == "a map with no class" {
					return // no class: the status is a transport failure, as it was
				}
				t.Fatalf("class lost: %v", got)
			}
			if !maps.Equal(typed.Fields, c.want) || (c.want == nil && typed.Fields != nil) {
				t.Fatalf("fields = %v, want %v", typed.Fields, c.want)
			}
			if typed.Code != "INVALID_INPUT" {
				t.Fatalf("code = %q", typed.Code)
			}
		})
	}
}

// An older host reading a plugin built on this SDK skips the detail and reads the
// class as before.
func TestOldReaderIgnoresTheFieldMap(t *testing.T) {
	fields := map[string]string{"/a": "Sentence."}
	wire := rpcErrorContext(context.Background(), "test", fieldsError("INVALID_INPUT", "Bad.", fields))
	if got := badRequests(status.Convert(wire)); len(got) != 1 {
		t.Fatalf("the map is not on the wire, so this proves nothing: %v", got)
	}
	received := receivedStatus(t, catalogError(t, fieldsError("INVALID_INPUT", "Bad.", fields)))
	if got := badRequests(received); len(got) != 1 {
		t.Fatalf("the map is not in the received trailers: %v", got)
	}
	for name, err := range map[string]error{"encoded status": wire, "received trailers": received.Err()} {
		old := asTyped(t, releasedDomainError(err))
		if old.Code != "INVALID_INPUT" || old.Message != "Bad." || old.Fields != nil {
			t.Fatalf("%s: the released reader changed its reading: %+v", name, old)
		}
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("%s: status %s", name, status.Code(err))
		}
	}
}

// releasedDomainError is the reader of the SDK on origin/main before the field map
// (codec.go, domainError, without its observability calls): a host built on it reads a
// plugin built on this SDK. It keeps the class and the first English sentence, and
// skips every other detail.
func releasedDomainError(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return status.Error(codes.Unknown, "resource transport failed")
	}
	var info *errdetails.ErrorInfo
	message, sawMessage := "", false
	for _, d := range st.Details() {
		switch detail := d.(type) {
		case *errdetails.ErrorInfo:
			if info == nil && detail.GetDomain() == resourceErrorDomain {
				info = detail
			}
		case *errdetails.LocalizedMessage:
			if !sawMessage && detail.GetLocale() == errorMessageLocale {
				sawMessage = true
				message = boundedMessage(detail.GetMessage())
			}
		}
	}
	if info != nil {
		if !resourcev2.IsErrorCode(info.GetReason()) {
			return status.Error(codes.Internal, "invalid resource error classification")
		}
		return &resourcev2.ResourceOperationError{Err: err, Code: info.GetReason(), Message: message}
	}
	return status.Error(st.Code(), "resource transport failed")
}

// A newer host reading a plugin built on an older SDK gets no map and no error.
func TestNewReaderReadsAnOldPluginWithoutAFieldMap(t *testing.T) {
	got := asTyped(t, domainError(legacyWire(t, "INVALID_INPUT", codes.InvalidArgument)))
	if got.Code != "INVALID_INPUT" || got.Fields != nil {
		t.Fatalf("got %+v", got)
	}
}
