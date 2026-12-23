package celprofile

import (
	"strconv"
	"strings"
	"time"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// ToCEL converts a tagged resource value to a CEL value through
// types.DefaultTypeAdapter. Maps stay plain CEL maps at every depth.
func ToCEL(v resourcev2.Value) (ref.Val, error) { return AdaptCEL(types.DefaultTypeAdapter, v) }

// AdaptCEL is ToCEL through adapter, which also adapts what the maps and lists of the value hold as they are read.
func AdaptCEL(adapter types.Adapter, v resourcev2.Value) (ref.Val, error) {
	if err := exactNumeric(); err != nil {
		return nil, err
	}
	native, refused := toNative(v)
	if refused != nil {
		return nil, refused.err()
	}
	return adapter.NativeToValue(native), nil
}

// refusal is a value that cannot be converted. Its pointer is built as the refusal is returned, from the value
// that is refused up, so that a value which converts costs no copy of its path.
type refusal struct {
	message string
	// path holds the tokens of the pointer, from the refused value to the root.
	path []string
}

func (r *refusal) under(token string) *refusal {
	r.path = append(r.path, token)
	return r
}

func (r *refusal) err() error {
	var pointer strings.Builder
	for i := len(r.path) - 1; i >= 0; i-- {
		pointer.WriteByte('/')
		pointer.WriteString(escapePointerToken(r.path[i]))
	}
	return invalid(r.message + " at pointer '" + pointer.String() + "'")
}

func refuse(message string) *refusal { return &refusal{message: message, path: nil} }

func toNative(v resourcev2.Value) (any, *refusal) {
	switch v.Kind {
	case "null":
		return types.NullValue, nil
	case "bool":
		return v.Bool, nil
	case "string":
		return v.String, nil
	case "int64":
		n, err := strconv.ParseInt(v.Int, 10, 64)
		if err != nil {
			return nil, refuse("invalid int64 value")
		}
		return n, nil
	case "uint64":
		n, err := strconv.ParseUint(v.Uint, 10, 64)
		if err != nil {
			return nil, refuse("invalid uint64 value")
		}
		return n, nil
	case "double":
		return v.Double, nil
	case "timestamp":
		t, err := time.Parse(time.RFC3339Nano, v.Timestamp)
		if err != nil {
			return nil, refuse("invalid timestamp value")
		}
		return t, nil
	case "list":
		out := make([]any, len(v.List))
		for i := range v.List {
			item, refused := toNative(v.List[i])
			if refused != nil {
				return nil, refused.under(strconv.Itoa(i))
			}
			out[i] = item
		}
		return out, nil
	case "map":
		out := make(map[string]any, len(v.Map))
		for k, item := range v.Map {
			converted, refused := toNative(item)
			if refused != nil {
				return nil, refused.under(k)
			}
			out[k] = converted
		}
		return out, nil
	default:
		return nil, refuse("unknown value kind " + strconv.Quote(v.Kind))
	}
}

//nolint:gochecknoglobals // Immutable and safe for concurrent use.
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

func escapePointerToken(token string) string { return pointerEscaper.Replace(token) }
