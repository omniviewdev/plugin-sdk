package credentialtest_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// signInIssuer signs in the connection "prod" with one device-code challenge, and issues once it was presented.
func signInIssuer(challenge credential.DeviceCodePrompt) credential.Issuer {
	return credential.Issuer{
		ID: "login", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Interaction: []credential.PromptKind{credential.KindDeviceCode}, SignsIn: true,
		Discover: credential.OneCandidate("prod", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "prod"}),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			if _, err := r.Prompt(ctx, challenge); err != nil {
				return nil, err
			}
			return credential.Issued(credential.Bearer([]byte("signed-in")), credential.Static()), nil
		},
	}
}

// The host is told the address that already carries the code with the challenge, and that the issuer signs in
// the plugin's connections.
func TestDeviceCodeWithItsCompleteAddressReachesTheHost(t *testing.T) {
	challenge := credential.DeviceCodePrompt{
		VerificationURI: "https://device.example.test/", UserCode: "ABCD-EFGH",
		VerificationURIComplete: "https://device.example.test/?user_code=ABCD-EFGH",
	}
	h := credentialtest.Mount(t, "cloud", credential.PluginOpts{Issuers: []credential.Issuer{signInIssuer(challenge)}})
	require.True(t, h.Declarations().Issuers[0].SignsIn)
	ctx := t.Context()
	_, err := h.Discover(ctx, "login")
	require.NoError(t, err)

	// The scripted host matches the challenge it receives with the one it expects, the complete address included.
	result, err := h.Issue(ctx, "login", "prod", credentialtest.Attempt{Interactive: true,
		Prompts: []credentialtest.PromptReply{{Challenge: challenge, Disposition: credential.PromptPresented}}})
	require.NoError(t, err)
	require.Equal(t, credential.StatusActive, result.Status)

	without := challenge
	without.VerificationURIComplete = ""
	_, err = h.Issue(ctx, "login", "prod", credentialtest.Attempt{Interactive: true,
		Prompts: []credentialtest.PromptReply{{Challenge: without, Disposition: credential.PromptPresented}}})
	require.Error(t, err, "a challenge without the complete address is not the one the issuer sent")
}

// The default port written out is on the origin of an address that leaves it out (RFC 6454): the challenge is sent.
func TestDeviceCodeWithTheDefaultPortWrittenOutReachesTheHost(t *testing.T) {
	challenge := credential.DeviceCodePrompt{
		VerificationURI: "https://device.example.test/", UserCode: "ABCD-EFGH",
		VerificationURIComplete: "https://device.example.test:443/?user_code=ABCD-EFGH",
	}
	h := credentialtest.Mount(t, "cloud", credential.PluginOpts{Issuers: []credential.Issuer{signInIssuer(challenge)}})
	ctx := t.Context()
	_, err := h.Discover(ctx, "login")
	require.NoError(t, err)
	result, err := h.Issue(ctx, "login", "prod", credentialtest.Attempt{Interactive: true,
		Prompts: []credentialtest.PromptReply{{Challenge: challenge, Disposition: credential.PromptPresented}}})
	require.NoError(t, err)
	require.Equal(t, credential.StatusActive, result.Status)
}

// An address to open on another origin than the one shown is refused before it is sent: the host never sees it.
func TestDeviceCodeWithACompleteAddressElsewhereIsNotSent(t *testing.T) {
	for name, complete := range map[string]string{
		"another host": "https://elsewhere.example.test/?user_code=ABCD-EFGH",
		"another port": "https://device.example.test:8443/?user_code=ABCD-EFGH",
	} {
		t.Run(name, func(t *testing.T) {
			challenge := credential.DeviceCodePrompt{
				VerificationURI: "https://device.example.test/", UserCode: "ABCD-EFGH", VerificationURIComplete: complete,
			}
			h := credentialtest.Mount(t, "cloud", credential.PluginOpts{Issuers: []credential.Issuer{signInIssuer(challenge)}})
			ctx := t.Context()
			_, err := h.Discover(ctx, "login")
			require.NoError(t, err)
			_, err = h.Issue(ctx, "login", "prod", credentialtest.Attempt{Interactive: true,
				Prompts: []credentialtest.PromptReply{{Challenge: challenge, Disposition: credential.PromptPresented}}})
			require.Error(t, err)
			require.Zero(t, h.Count(credentialtest.Call{Method: credentialtest.MethodPrompt, Issuer: "login", Prompt: credential.KindDeviceCode}))
		})
	}
}
