package hostconnectionspb

import (
	"encoding/json"
	"fmt"
	"log/slog"
)

// CallRequest is a bearer envelope. Never pass it to the generated String
// method for logging, including when the request is malformed.
func (*CallRequest) LogValue() slog.Value { return slog.StringValue("[host connection call]") }

func (x *CallRequest) GoString() string { return x.LogValue().String() }

// MarshalJSON keeps the grant out of encoding/json, and so out of a logger that encodes with it.
func (x *CallRequest) MarshalJSON() ([]byte, error) { return json.Marshal(x.LogValue().String()) }

func (x *CallRequest) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(x.LogValue().String()))
}
