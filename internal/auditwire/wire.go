// Package auditwire bounds audit messages before generated protobuf decoding.
package auditwire

import (
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "github.com/omniviewdev/plugin-sdk/proto/audit/v1"
)

const (
	MaxRequestBytes     = 16 << 10
	MaxDescriptionBytes = 64 << 10
	MaxPageBytes        = 512 << 10
	MaxRows             = 100
	MaxCursorBytes      = 2 << 10
	MaxIdentifierBytes  = 256
	MaxTextBytes        = 1024
	MaxMajors           = 8
	MaxSources          = 32
	MaxModes            = 3
	MaxScopeValues      = 64
	MaxIntervals        = 32
	MaxActors           = 3
	maxFields           = 8192
	maxDepth            = 5
	namespace           = "omniview.sdk.audit.v1"
)

const (
	MaxMaterializationBytes = 16 << 10
	MaxFilePathBytes        = 4 << 10
	MaxSetupConnectors      = 8
	MaxSetupOverrides       = 24
)

func ServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.MethodMaxRecvMsgSize(pb.AuditEvidence_Describe_FullMethodName, MaxRequestBytes),
		grpc.MethodMaxRecvMsgSize(pb.AuditEvidenceV1_Query_FullMethodName, MaxRequestBytes),
		grpc.MethodMaxRecvMsgSize(pb.AuditEvidenceSetupV1_Materialize_FullMethodName, MaxRequestBytes),
		grpc.MethodPartialMessageReadTimeout(pb.AuditEvidence_Describe_FullMethodName, 5*time.Second),
		grpc.MethodPartialMessageReadTimeout(pb.AuditEvidenceV1_Query_FullMethodName, 5*time.Second),
		grpc.MethodPartialMessageReadTimeout(pb.AuditEvidenceSetupV1_Materialize_FullMethodName, 5*time.Second),
	}
}

func IsMethod(method string) bool {
	return method == pb.AuditEvidence_Describe_FullMethodName || method == pb.AuditEvidenceV1_Query_FullMethodName ||
		method == pb.AuditEvidenceSetupV1_Materialize_FullMethodName
}

func FrameLimit(d protoreflect.MessageDescriptor) int {
	if d.ParentFile().Package() != namespace {
		return 0
	}
	switch d.Name() {
	case "DescribeRequest", "QueryRequest", "MaterializeRequest":
		return MaxRequestBytes
	case "Description":
		return MaxDescriptionBytes
	case "Page":
		return MaxPageBytes
	case "Materialization":
		return MaxMaterializationBytes
	default:
		return 0
	}
}

// Decode discards additive unknown fields rather than retaining unreviewed
// bytes. Known singular fields, including oneofs, may occur at most once.
func Decode(data mem.BufferSlice, message proto.Message, frameLimit int) error {
	if data.Len() > frameLimit {
		return status.Error(codes.ResourceExhausted, "audit evidence frame exceeds byte limit")
	}
	buf := data.MaterializeToBuffer(mem.DefaultBufferPool())
	defer buf.Free()
	descriptor := message.ProtoReflect().Descriptor()
	remaining := maxFields
	if descriptor.FullName() == namespace+".Description" {
		// Full connector inventories can have more tags than an evidence page.
		// Every counted field takes at least a tag byte and a value or length
		// byte, even when nested, so the description frame bounds the walk.
		remaining = MaxDescriptionBytes / 2
	}
	b := buf.ReadOnlyData()
	if !walk(b, descriptor, 0, &remaining) ||
		(proto.UnmarshalOptions{DiscardUnknown: true, RecursionLimit: maxDepth + 1}).Unmarshal(b, message) != nil {
		return status.Error(codes.InvalidArgument, "invalid audit evidence frame")
	}
	return nil
}

func walk(b []byte, d protoreflect.MessageDescriptor, depth int, remaining *int) bool {
	if depth > maxDepth {
		return false
	}
	var seen, oneofs uint32
	var counts [16]uint16 // The largest v1 message has fourteen fields.
	for len(b) > 0 {
		*remaining--
		if *remaining < 0 {
			return false
		}
		number, kind, n := protowire.ConsumeTag(b)
		if n < 0 || number > protowire.MaxValidNumber || kind == protowire.StartGroupType || kind == protowire.EndGroupType {
			return false
		}
		b = b[n:]
		field := d.Fields().ByNumber(number)
		if field == nil {
			n = protowire.ConsumeFieldValue(number, kind, b)
			if n < 0 {
				return false
			}
			b = b[n:]
			continue
		}
		index := field.Index()
		if index >= len(counts) {
			return false
		}
		bit := uint32(1) << index
		if !field.IsList() && seen&bit != 0 {
			return false
		}
		seen |= bit
		if oneof := field.ContainingOneof(); oneof != nil {
			selection := uint32(1) << oneof.Index()
			if oneofs&selection != 0 {
				return false
			}
			oneofs |= selection
		}
		count := 1
		switch field.Kind() {
		case protoreflect.StringKind, protoreflect.BytesKind, protoreflect.MessageKind:
			if kind != protowire.BytesType {
				return false
			}
			var raw []byte
			raw, n = protowire.ConsumeBytes(b)
			if n < 0 {
				return false
			}
			switch field.Kind() {
			case protoreflect.StringKind:
				if len(raw) > textLimit(field.Name()) || !utf8.Valid(raw) {
					return false
				}
			case protoreflect.BytesKind:
				if len(raw) > MaxCursorBytes {
					return false
				}
			default:
				if !walk(raw, field.Message(), depth+1, remaining) {
					return false
				}
			}
		default:
			switch {
			case kind == protowire.VarintType:
				var value uint64
				value, n = protowire.ConsumeVarint(b)
				if n < 0 || !validScalar(field, value) {
					return false
				}
			case kind == protowire.BytesType && field.IsPacked():
				var packed []byte
				packed, n = protowire.ConsumeBytes(b)
				if n < 0 {
					return false
				}
				count = 0
				limit := listLimit(field.Name()) - int(counts[index])
				for len(packed) > 0 {
					value, size := protowire.ConsumeVarint(packed)
					count++
					if size < 0 || count > limit || !validScalar(field, value) {
						return false
					}
					packed = packed[size:]
				}
			default:
				return false
			}
		}
		if field.IsList() {
			counts[index] += uint16(count)
			if int(counts[index]) > listLimit(field.Name()) {
				return false
			}
		}
		b = b[n:]
	}
	return true
}

func validScalar(f protoreflect.FieldDescriptor, value uint64) bool {
	switch f.Kind() {
	case protoreflect.EnumKind:
		return value <= 1<<31-1 && f.Enum().Values().ByNumber(protoreflect.EnumNumber(value)) != nil
	case protoreflect.BoolKind:
		return value <= 1
	case protoreflect.Uint32Kind:
		return value <= 1<<32-1
	case protoreflect.Int32Kind:
		return uint64(int64(int32(value))) == value
	case protoreflect.Int64Kind:
		return true
	default:
		return false
	}
}

func textLimit(name protoreflect.Name) int {
	switch name {
	case "file_path":
		return MaxFilePathBytes
	case "authority", "type", "types", "scope", "scopes", "id", "incarnation", "label", "text", "text_values":
		return MaxTextBytes
	default:
		return MaxIdentifierBytes
	}
}

func listLimit(name protoreflect.Name) int {
	switch name {
	case "rows":
		return MaxRows
	case "sources":
		return MaxSources
	case "modes":
		return MaxModes
	case "types", "scopes", "text_values":
		return MaxScopeValues
	case "attested", "gaps":
		return MaxIntervals
	case "actors":
		return MaxActors
	case "supported_majors":
		return MaxMajors
	case "setup_connectors":
		return MaxSetupConnectors
	case "override_specs", "overrides":
		return MaxSetupOverrides
	default:
		return 0
	}
}
