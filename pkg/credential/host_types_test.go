package credential_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

func TestEmbeddedCallbackValuesDoNotLeakThroughJSONFieldPromotion(t *testing.T) {
	b := []byte(protectedDataCanary)
	lease := credential.Lease{Handle: b, ParentLeases: [][]byte{b}, Material: credential.Material{protectedKeyCanary: b}}
	device := credential.DeviceCodePrompt{VerificationURI: protectedDataCanary, UserCode: protectedDataCanary}
	browser := credential.OpenURLPrompt{AuthorizationURI: protectedDataCanary, LoopbackSession: protectedDataCanary}
	form := credential.FormPrompt{Fields: []credential.Field{{Name: protectedKeyCanary, Format: protectedDataCanary}}}
	// Ambiguous promoted MarshalJSON methods make encoding/json flatten fields.
	flattened := struct {
		credential.Lease
		credential.DeviceCodePrompt
		credential.OpenURLPrompt
		credential.FormPrompt
	}{lease, device, browser, form}
	data, err := json.Marshal(flattened)
	if err != nil || bytes.Contains(data, b) || bytes.Contains(data, []byte(protectedKeyCanary)) ||
		bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(b))) {
		t.Fatal("flattened callback value disclosed a protected field")
	}
}

func TestLeaseWipeClearsAllOwnedBytes(t *testing.T) {
	handle := []byte("handle")
	a, b := []byte("first"), []byte("second")
	value := []byte("material")
	parents, material := [][]byte{a, b}, credential.Bearer(value)
	lease := credential.Lease{Revision: 9, Handle: handle, ParentLeases: parents, Material: material}
	lease.Wipe()
	lease.Wipe()
	for _, field := range [][]byte{handle, a, b, value} {
		if !bytes.Equal(field, make([]byte, len(field))) {
			t.Fatal("lease wipe retained a visible protected byte")
		}
	}
	if len(material) != 0 || parents[0] != nil || parents[1] != nil || lease.Handle != nil ||
		lease.ParentLeases != nil || lease.Material != nil || lease.Revision != 0 {
		t.Fatal("lease wipe retained references or revision")
	}
}
