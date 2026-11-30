package credentialtest_test

import (
	"context"
	"fmt"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// A device-code sign-in: the host presents it, the issuer never sees an answer.
func deviceSignIn() credential.DeviceCodePrompt {
	return credential.DeviceCodePrompt{VerificationURI: "https://signin.example.test/device", UserCode: "ABCD-1234"}
}

// This provider has one issuer. It needs one upstream credential and asks the user to sign in.
// Mount runs its real callbacks behind the real SDK transports; only the host is scripted.
func ExampleMount_provider() {
	t := newExampleT() // An Example has no *testing.T; in a test, pass your own.
	defer t.Close()
	ctx := t.Context()

	issuer := credential.Issuer{
		ID: "login", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Requires:    []credential.Slot{{Name: "upstream", Accepts: []string{credential.TypeBearer}}},
		Interaction: []credential.PromptKind{credential.KindDeviceCode},
		Discover: credential.OneCandidate("robot", credential.Metadata{
			Type: credential.TypeBearer, IdentityLabel: "Release robot"}),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			upstream, err := r.Input(ctx, "upstream") // The host supplies this lease and checks its type.
			if err != nil {
				return nil, err
			}
			defer upstream.Wipe()
			if _, err = r.Prompt(ctx, deviceSignIn()); err != nil {
				return nil, err
			}
			return credential.Issued(credential.Bearer([]byte("derived-token")), credential.Static()), nil
		},
	}
	h := credentialtest.Mount(t, "registry", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})

	candidates, err := h.Discover(ctx, "login")
	if err != nil {
		panic(err)
	}
	upstream := credential.Lease{Type: credential.TypeBearer, Material: credential.Bearer([]byte("upstream-token")),
		Expiry: credential.Until(h.Now().Add(time.Hour))}
	result, err := h.Issue(ctx, "login", candidates[0].Key, credentialtest.Attempt{
		Interactive: true, // Silent attempts are refused with credential.ErrInteractionRequired.
		Inputs:      map[string]credential.Lease{"upstream": upstream},
		Prompts:     []credentialtest.PromptReply{{Challenge: deviceSignIn(), Disposition: credential.PromptPresented}},
	})
	fmt.Println(result.Status, err)

	// Only dispatched operations are counted, by declared names and kinds, never by content.
	fmt.Println(h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "login"}),
		h.Count(credentialtest.Call{Method: credentialtest.MethodPrompt, Issuer: "login", Prompt: credential.KindDeviceCode}))
	// Output:
	// ACTIVE <nil>
	// 1 1
}
