package resourcepb

import (
	"fmt"
	"log/slog"
)

// Go's generated String and the protobuf encoders render raw bytes, including
// nested messages. Guard both fmt and structured logs at the envelope itself;
// neither operation should serialize a grant, even temporarily.
func actionLogValue(message fmt.Stringer, input *ActionInput) slog.Value {
	if len(input.GetDelegationToken()) != 0 {
		return slog.StringValue("[delegated action]")
	}
	return slog.StringValue(message.String())
}

func (x *ActionInput) LogValue() slog.Value         { return actionLogValue(x, x) }
func (x *Request) LogValue() slog.Value             { return actionLogValue(x, x.GetAction()) }
func (x *ActionStreamRequest) LogValue() slog.Value { return actionLogValue(x, x.GetAction()) }

func (x *ActionInput) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(x.LogValue().String()))
}

func (x *Request) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(x.LogValue().String()))
}

func (x *ActionStreamRequest) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(x.LogValue().String()))
}
