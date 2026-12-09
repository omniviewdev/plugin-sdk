package plugin_test

import (
	"bytes"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"

	transport "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"

	_ "github.com/omniviewdev/plugin-sdk/proto/v1/credential" // Register the real generated descriptors and constructors.
)

const credentialPackage = "omniview.sdk.credential.v1"

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func blob(tag protowire.Number, v []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, tag, protowire.BytesType), v)
}

func text(tag protowire.Number, s string) []byte { return blob(tag, []byte(s)) }

func uintField(tag protowire.Number, v uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(nil, tag, protowire.VarintType), v)
}

// replace rewrites raw field occurrences without canonicalizing the replacement.
func replace(frame []byte, tag protowire.Number, fields ...[]byte) []byte {
	var out []byte
	for len(frame) > 0 {
		number, _, size := protowire.ConsumeField(frame)
		if size < 0 {
			panic("malformed source fixture")
		}
		if number != tag {
			out = append(out, frame[:size]...)
		}
		frame = frame[size:]
	}
	return append(out, cat(fields...)...)
}

// These are independent raw fixtures, not synthesized from the admission table.
// Include synthetic map entries: generated decoding otherwise supplies missing defaults.
func credentialFixtures() map[string][]byte {
	m := make(map[string][]byte)
	v := uintField(1, 1)
	typeID := "core.bearer/v1"
	m["Version"] = v
	m["Features"] = cat(v, text(2, "credential.material.v1"), text(2, "credential.future.v9"))
	m["BindRequest"] = cat(v, uintField(2, 42), uintField(3, 1))
	m["Slot"] = cat(text(1, "api"), text(2, typeID))
	m["Field"] = cat(text(1, "token_value"), uintField(2, 1), uintField(3, 1), text(4, "bytes"), uintField(5, 1))
	m["Choice"] = cat(text(1, "verify-full"), text(2, "Verify the host and its name"))
	m["FieldGroup"] = cat(text(1, "access-keys"), text(2, "Access keys"), uintField(3, 1))
	m["Type"] = cat(text(1, "example.key/v1"), text(2, typeID), blob(3, m["Field"]), uintField(4, 1), uintField(5, 1))
	m["Issuer"] = cat(text(1, "login"), text(2, typeID), blob(3, m["Slot"]), text(4, "verified"),
		text(5, "device-code"), uintField(6, 1), uintField(7, 1), uintField(8, 1))
	m["Inventory"] = cat(v, blob(2, m["Type"]), blob(3, m["Issuer"]), blob(4, m["Slot"]))
	m["Claim"] = cat(text(1, "aud"), text(2, "registry.example.test"))
	m["PrivilegeTier"] = cat(text(1, "issuer-scale"), uintField(2, 7))
	m["Metadata"] = cat(text(1, typeID), text(2, "Release robot"), blob(3, m["PrivilegeTier"]),
		text(4, "Imported"), blob(5, m["Claim"]))
	m["FieldsEntry"] = cat(text(1, "token_value"), blob(2, []byte{0, 127, 255}))
	m["Material"] = blob(1, m["FieldsEntry"])
	m["TypedMaterial"] = cat(v, text(2, typeID), blob(3, m["Material"]))
	m["Description"] = cat(v, blob(2, m["Metadata"]))
	m["ImportRequest"] = cat(v, text(2, typeID), blob(3, []byte{255}))
	m["CredentialDraft"] = cat(text(1, "robot"), blob(2, m["Metadata"]), blob(3, m["Material"]))
	m["SlotDraftKeysEntry"] = cat(text(1, "api"), text(2, "robot"))
	m["ConnectionDraft"] = cat(text(1, "images"), text(2, "Mailbox"), text(3, "https://mail.example.test"),
		blob(4, m["SlotDraftKeysEntry"]))
	m["ImportDrafts"] = cat(v, blob(2, m["CredentialDraft"]), blob(3, m["ConnectionDraft"]))
	m["DiscoveryRequest"] = cat(v, text(2, "login"))
	m["Candidate"] = cat(text(1, "robot"), blob(2, m["Metadata"]))
	m["Candidates"] = cat(v, blob(2, m["Candidate"]))
	m["Source"] = cat(text(1, "api"), blob(2, []byte{0, 255}))
	m["SourceSet"] = cat(v, text(2, "connection"), uintField(3, 11), blob(4, m["Source"]))
	m["SourceRequest"] = cat(v, blob(2, []byte{255}))
	m["Rejection"] = cat(v, text(2, "source"), text(3, "handle"), uintField(4, 8), text(5, "target-rejected"))
	hint := uintField(1, 60)
	m["IssueRequest"] = cat(v, text(2, "login"), text(3, "robot"), text(4, "operation"), blob(5, m["Source"]),
		uintField(6, 1), text(7, "ticket"), blob(8, m["Claim"]), blob(9, hint), text(10, "answer"))
	m["Expiry"] = blob(1, uintField(1, 12))
	m["Issued"] = cat(blob(1, m["Material"]), blob(2, m["Expiry"]), blob(3, uintField(1, 10)),
		uintField(4, 1), text(5, "private"), blob(6, hint))
	m["Pending"] = cat(text(1, "ticket"), blob(2, hint))
	m["IssueResult"] = cat(v, blob(2, m["Issued"]))
	m["LeaseOperation"] = cat(v, text(2, "login"), text(3, "handle"), uintField(4, 8), text(5, "state"),
		text(6, "operation"), uintField(7, 1), text(8, "ticket"), blob(9, m["Source"]), blob(10, hint), text(11, "answer"))
	m["Observation"] = cat(v, text(2, "unavailable"), blob(3, uintField(1, 12)))
	m["IssuerRef"] = cat(text(1, "provider"), text(2, "login"))
	m["Principal"] = cat(text(1, "subject"), text(2, "robot"))
	m["HolderBinding"] = cat(text(1, "thumbprint"), blob(2, []byte{0, 255}))
	m["Envelope"] = cat(text(1, typeID), blob(2, m["IssuerRef"]), text(3, "handle"), uintField(4, 8),
		blob(5, m["Expiry"]), blob(6, uintField(1, 10)), uintField(7, 1), blob(8, hint), text(9, "ttl-bound"),
		blob(10, []byte{0, 1}), blob(10, []byte{0, 2}), text(14, "material"))
	m["LeaseReply"] = cat(v, blob(2, m["Envelope"]), blob(3, m["Material"]))
	m["Replacement"] = cat(v, uintField(2, 8), text(3, "ACTIVE"))
	m["DeviceCode"] = cat(text(1, "https://sign-in.example.test/verify"), text(2, "ABC-234"))
	m["OpenURL"] = cat(text(1, "https://sign-in.example.test/authorize?state=one"), text(2, "loopback"))
	m["Form"] = blob(1, m["Field"])
	m["ApprovalPending"] = nil
	m["PromptRequest"] = cat(v, text(2, "operation"), blob(3, m["DeviceCode"]))
	m["PromptReply"] = cat(v, text(2, "presented"))
	m["CredentialFailure"] = cat(text(1, "ACCESS_REQUIRED"), text(2, "api"), blob(3, m["IssuerRef"]))
	return m
}

type credentialCases struct {
	frames map[string][]byte
	types  map[string]protoreflect.MessageType
}

func newCredentialCases(t *testing.T) credentialCases {
	t.Helper()
	c := credentialCases{frames: credentialFixtures(), types: make(map[string]protoreflect.MessageType)}
	var visit func(protoreflect.MessageDescriptors)
	visit = func(ds protoreflect.MessageDescriptors) {
		for i := range ds.Len() {
			d := ds.Get(i)
			var typ protoreflect.MessageType
			if d.IsMapEntry() {
				typ = dynamicpb.NewMessageType(d)
			} else {
				var err error
				typ, err = protoregistry.GlobalTypes.FindMessageByName(d.FullName())
				if err != nil {
					t.Fatal(err)
				}
			}
			name := string(d.Name())
			if _, ok := c.frames[name]; !ok {
				t.Fatalf("missing independent raw fixture for %s", d.FullName())
			}
			c.types[name] = typ
			visit(d.Messages())
		}
	}
	protoregistry.GlobalFiles.RangeFilesByPackage(credentialPackage, func(file protoreflect.FileDescriptor) bool {
		visit(file.Messages())
		return true
	})
	if len(c.types) != len(c.frames) {
		t.Fatalf("descriptor/fixture mismatch: %d types, %d fixtures", len(c.types), len(c.frames))
	}
	return c
}

type credentialDecoder struct {
	name  string
	codec encoding.CodecV2
	after func() error
}

func (d credentialDecoder) decode(buf mem.BufferSlice, msg proto.Message) error {
	if err := d.codec.Unmarshal(buf, msg); err != nil {
		return err
	}
	if d.after != nil {
		return d.after()
	}
	return nil
}

// Exercise the registered request/default stream decoder and the SDK's
// per-call client response codec. On refusal, generated decoding must not
// have populated even the otherwise-valid prefix of the destination.
func (c credentialCases) check(t *testing.T, name string, data []byte, accept bool) {
	t.Helper()
	typ := c.types[name]
	if typ == nil {
		t.Fatalf("no generated type for %s", name)
	}
	buf := mem.BufferSlice{mem.SliceBuffer(data[:len(data)/2]), mem.SliceBuffer(data[len(data)/2:])}
	opt, admitted := transport.ResponseAdmission()
	response, ok := opt.(grpc.ForceCodecV2CallOption)
	if !ok {
		t.Fatal("response admission did not install a codec")
	}
	var want proto.Message
	if accept {
		want = typ.New().Interface()
		if err := proto.Unmarshal(data, want); err != nil {
			t.Fatalf("%s: malformed positive fixture", name)
		}
	}
	for _, path := range []credentialDecoder{
		{"request", encoding.GetCodecV2("proto"), nil}, {"response", response.CodecV2, admitted},
	} {
		got := typ.New().Interface()
		err := path.decode(buf, got)
		if (err == nil) != accept {
			t.Fatalf("%s %s: accepted=%t, want %t; class: %v", name, path.name, err == nil, accept, err)
		}
		if err != nil {
			if proto.Size(got) != 0 || strings.Contains(err.Error(), "CANARY") {
				t.Fatalf("%s %s: rejection exposed input", name, path.name)
			}
			continue
		}
		if !proto.Equal(got, want) {
			t.Fatalf("%s %s: decoded message lost fields", name, path.name)
		}
		path.roundTrip(t, got)
	}
}

func (d credentialDecoder) roundTrip(t *testing.T, msg proto.Message) {
	t.Helper()
	wire, err := d.codec.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	defer wire.Free()
	round := msg.ProtoReflect().New().Interface()
	if err = d.decode(wire, round); err != nil || !proto.Equal(msg, round) {
		t.Fatalf("%s %s: generated message did not round-trip", msg.ProtoReflect().Descriptor().Name(), d.name)
	}
}

func TestCredentialFrames(t *testing.T) {
	c := newCredentialCases(t)
	for name, raw := range c.frames {
		t.Run(name, func(t *testing.T) {
			c.check(t, name, raw, true)
			c.check(t, name, cat(raw, text(63, "CANARY")), false)
			d := c.types[name].Descriptor()
			if d.Fields().ByName("version") != nil {
				c.check(t, name, replace(raw, 1), false)
				c.check(t, name, replace(raw, 1, uintField(1, 2)), false)
				c.check(t, name, cat(raw, uintField(1, 1)), false)
			}
		})
	}
}

func TestCredentialRPCFrames(t *testing.T) {
	var services, methods, streams int
	protoregistry.GlobalFiles.RangeFilesByPackage(credentialPackage, func(file protoreflect.FileDescriptor) bool {
		svcs := file.Services()
		services += svcs.Len()
		for i := range svcs.Len() {
			rpcs := svcs.Get(i).Methods()
			methods += rpcs.Len()
			for j := range rpcs.Len() {
				rpc := rpcs.Get(j)
				checkCredentialRPC(t, rpc)
				if rpc.IsStreamingServer() {
					streams++
				}
			}
		}
		return true
	})
	if services != 3 || methods != 16 || streams != 1 {
		t.Fatalf("unexpected service/method/stream counts: %d/%d/%d", services, methods, streams)
	}
}

func checkCredentialRPC(t *testing.T, rpc protoreflect.MethodDescriptor) {
	t.Helper()
	if rpc.IsStreamingServer() && (rpc.Name() != "Watch" || rpc.Output().Name() != "Replacement") {
		t.Fatalf("unexpected stream %s", rpc.FullName())
	}
	for _, d := range []protoreflect.MessageDescriptor{rpc.Input(), rpc.Output()} {
		f := d.Fields().ByNumber(1)
		if f == nil || f.Name() != "version" || f.Kind() != protoreflect.Uint32Kind {
			t.Fatalf("%s has unversioned frame %s", rpc.FullName(), d.FullName())
		}
	}
}

func TestCredentialFailureShape(t *testing.T) {
	c := newCredentialCases(t)
	freeText := strings.Fields("error message detail description cause stack debug summary explanation diagnostic text")
	// Presentation text is bounded plain text a plugin declares for a person to read, not a failure: the
	// descriptions of a type, an issuer and a slot are the only fields of this package named for prose.
	presentation := map[protoreflect.FullName]bool{
		credentialPackage + ".Type.description": true, credentialPackage + ".Issuer.description": true,
		credentialPackage + ".Slot.description": true,
	}
	for _, typ := range c.types {
		d := typ.Descriptor()
		for i := range d.Fields().Len() {
			f := d.Fields().Get(i)
			for _, word := range freeText {
				if strings.Contains(string(f.Name()), word) && !presentation[f.FullName()] {
					t.Fatalf("free-text error field in credential protocol: %s", f.FullName())
				}
			}
			if f.Name() == "reason" && d.Name() != "Rejection" {
				t.Fatalf("unexpected reason field: %s", f.FullName())
			}
		}
	}
	f := c.types["CredentialFailure"].Descriptor().Fields()
	if f.Len() != 3 || f.Get(0).Name() != "code" || f.Get(1).Name() != "slot" || f.Get(2).Name() != "suggested_issuer" ||
		f.Get(2).Message().FullName() != credentialPackage+".IssuerRef" {
		t.Fatal("failure details must contain only a code, slot and issuer reference")
	}
}
