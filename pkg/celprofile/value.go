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
func ToCEL(v resourcev2.Value) (ref.Val, error) {
	if err := exactNumeric(); err != nil {
		return nil, err
	}
	native, err := toNative(v, "")
	if err != nil {
		return nil, err
	}
	return types.DefaultTypeAdapter.NativeToValue(native), nil
}

func toNative(v resourcev2.Value, pointer string) (any, error) {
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
			return nil, invalidValue(pointer, "invalid int64 value")
		}
		return n, nil
	case "uint64":
		n, err := strconv.ParseUint(v.Uint, 10, 64)
		if err != nil {
			return nil, invalidValue(pointer, "invalid uint64 value")
		}
		return n, nil
	case "double":
		return v.Double, nil
	case "timestamp":
		t, err := time.Parse(time.RFC3339Nano, v.Timestamp)
		if err != nil {
			return nil, invalidValue(pointer, "invalid timestamp value")
		}
		return t, nil
	case "list":
		out := make([]any, len(v.List))
		for i := range v.List {
			item, err := toNative(v.List[i], pointer+"/"+strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			out[i] = item
		}
		return out, nil
	case "map":
		out := make(map[string]any, len(v.Map))
		for k, item := range v.Map {
			converted, err := toNative(item, pointer+"/"+escapePointerToken(k))
			if err != nil {
				return nil, err
			}
			out[k] = converted
		}
		return out, nil
	default:
		return nil, invalidValue(pointer, "unknown value kind "+strconv.Quote(v.Kind))
	}
}

func invalidValue(pointer, message string) error {
	return invalid(message + " at pointer '" + pointer + "'")
}

//nolint:gochecknoglobals // Immutable and safe for concurrent use.
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

func escapePointerToken(token string) string { return pointerEscaper.Replace(token) }
