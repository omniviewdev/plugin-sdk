package protocol_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	hostconnectionspb "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
)

// This test binary imports the negotiation leaf and generated bindings, not
// the author API or SDK. Unknown fields of a stock-decoded message must survive.
func TestCredentialImportPreservesStockCodec(t *testing.T) {
	material := []protocol.Feature{protocol.FeatureMaterial}
	_, err := protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, material, material, nil)
	if err != nil {
		t.Fatal(err)
	}
	unknown := []byte{120, 1}
	var in hostconnectionspb.CallRequest
	if err := encoding.GetCodecV2("proto").Unmarshal(mem.BufferSlice{mem.SliceBuffer(unknown)}, &in); err != nil ||
		!bytes.Equal(in.ProtoReflect().GetUnknown(), unknown) {
		t.Fatal("importing negotiation changed the stock decoder")
	}
}

func TestCredentialImportGraph(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "./...")
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOTOOLCHAIN=local")
	deps, err := cmd.Output()
	if err != nil {
		t.Fatalf("list negotiation dependencies: %v", err)
	}
	for dep := range strings.FieldsSeq(string(deps)) {
		switch dep {
		case "github.com/omniviewdev/plugin-sdk/pkg/sdk", "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin",
			"github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel", "google.golang.org/grpc":
			t.Fatalf("negotiation imports %s", dep)
		}
	}
}
