package credential_test

import (
	"os/exec"
	"strings"
	"testing"

	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

// This package's test binary deliberately does not import the strict transport.
// Importing metadata-only negotiation must leave generated-only clients unchanged.
func TestCredentialImportPreservesStockCodec(t *testing.T) {
	material := []credential.Feature{credential.FeatureMaterial}
	if _, err := credential.Negotiate(credential.Version, credential.Version, material, material, nil); err != nil {
		t.Fatal(err)
	}
	unknown := []byte{120, 1}
	var in toolspb.ListToolsRequest
	if err := encoding.GetCodecV2("proto").Unmarshal(mem.BufferSlice{mem.SliceBuffer(unknown)}, &in); err != nil ||
		string(in.ProtoReflect().GetUnknown()) != string(unknown) {
		t.Fatal("importing negotiation changed the stock tools decoder")
	}
}

func TestCredentialImportGraph(t *testing.T) {
	deps, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("list negotiation dependencies: %v", err)
	}
	for dep := range strings.Lines(string(deps)) {
		if strings.TrimSpace(dep) == "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin" {
			t.Fatal("negotiation imports the process-wide strict codec")
		}
	}
}
