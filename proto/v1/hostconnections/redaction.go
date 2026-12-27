package hostconnectionspb

import (
	"fmt"
	"log/slog"
)

// CallRequest is a bearer envelope. Never pass it to the generated String
// method for logging, including when the request is malformed.
func (*CallRequest) LogValue() slog.Value { return slog.StringValue("[host connection call]") }

func (x *CallRequest) GoString() string { return x.LogValue().String() }

func (x *CallRequest) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(x.LogValue().String()))
}
