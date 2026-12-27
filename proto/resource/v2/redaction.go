package resourcepb

import (
	"fmt"
	"log/slog"
)

// Go's generated String and the protobuf encoders render raw bytes, including
// nested messages, and protobuf-go does not act on debug_redact. Guard fmt, GoString
// and structured logs at the envelope itself; none of them should serialize a grant,
// even temporarily. proto/redaction_test.go finds every message that needs this.
func actionLogValue(message fmt.Stringer, input *ActionInput) slog.Value {
	if len(input.GetDelegationToken()) != 0 {
		return slog.StringValue("[delegated action]")
	}
	return slog.StringValue(message.String())
}

func (x *ActionInput) LogValue() slog.Value         { return actionLogValue(x, x) }
func (x *Request) LogValue() slog.Value             { return actionLogValue(x, x.GetAction()) }
func (x *ActionStreamRequest) LogValue() slog.Value { return actionLogValue(x, x.GetAction()) }

func (x *ActionInput) GoString() string         { return x.LogValue().String() }
func (x *Request) GoString() string             { return x.LogValue().String() }
func (x *ActionStreamRequest) GoString() string { return x.LogValue().String() }

func (x *ActionInput) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(x.LogValue().String()))
}

func (x *Request) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(x.LogValue().String()))
}

func (x *ActionStreamRequest) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(x.LogValue().String()))
}
