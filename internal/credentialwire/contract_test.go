package credentialwire_test

import (
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/state"
)

// Report the case index, never the rejected field or identifier.
func checkGrammar(t *testing.T, accepts func(string) bool, valid, invalid []string) {
	t.Helper()
	for i, s := range valid {
		if !accepts(s) {
			t.Errorf("valid case %d refused", i)
		}
	}
	for i, s := range invalid {
		if accepts(s) {
			t.Errorf("invalid case %d admitted", i)
		}
	}
}

func TestCredentialBudgetValues(t *testing.T) {
	// These are protocol choices, not just comparisons to the active policy.
	for _, tc := range []struct {
		name      string
		got, want int
	}{
		{"frame bytes", credentialwire.MaxFrameBytes, 1_048_576},
		{"material bytes per field", credentialwire.MaxMaterialBytes, 65_536},
		{"revocation handle bytes", credentialwire.MaxRevocationHandleBytes, 512},
		{"shortest secret a revocation handle may not contain", credentialwire.MinSecretLeakBytes, 8},
		{"material fields", credentialwire.MaxMaterialFields, 32},
		{"import document bytes", credentialwire.MaxImportBytes, 524_288},
		{"prompt answer bytes", credentialwire.MaxPromptAnswerBytes, 16_384},
		{"native connection ID bytes", credentialwire.MaxConnectionIDBytes, 4096},
		{"installed plugin ID bytes", credentialwire.MaxPluginIDBytes, 255},
		{"complete type ID bytes", credentialwire.MaxTypeIDBytes, 512},
		{"ordinary ID bytes", credentialwire.MaxIDBytes, 128},
		{"presentation title and label bytes", credentialwire.MaxTitleBytes, 64},
		{"presentation description and help bytes", credentialwire.MaxHelpBytes, 256},
		{"placeholder bytes", credentialwire.MaxPlaceholderBytes, 128},
		{"default value bytes", credentialwire.MaxDefaultBytes, 256},
		{"choice value bytes", credentialwire.MaxChoiceValueBytes, 128},
		{"choices per field", credentialwire.MaxChoices, 32},
		{"groups per type", credentialwire.MaxGroups, 8},
		{"group name bytes", credentialwire.MaxGroupBytes, 64},
		{"icon ID bytes", credentialwire.MaxIconBytes, 32},
		{"field order", credentialwire.MaxFieldOrder, 1000},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, tc.got, tc.want)
		}
	}
}

// A default and a choice are offered to a person as the value of a parameter, so each must be one the peers
// admit for it.
func TestPresentationValuesFitAParameter(t *testing.T) {
	if credentialwire.MaxDefaultBytes > credentialwire.MaxParameterBytes ||
		credentialwire.MaxChoiceValueBytes > credentialwire.MaxParameterBytes {
		t.Fatal("a default or a choice could exceed what a parameter admits")
	}
}

func TestPresentationText(t *testing.T) {
	valid := []string{
		"a", "Access key ID", "Sent as given. It does not have to be a JWT.", "us-east-1", "a  b", "100%",
		"ssh-ed25519-cert-v01@openssh.com AAAA...", "-----BEGIN CERTIFICATE-----", "Verify host & name",
		"résumé", "日本語", "key=value; other", "(optional)", "a-b_c.d/e",
	}
	invalid := []string{
		"", " ", " a", "a ", "  a  ", "a\nb", "a\r\nb", "a\tb", "a\x00b", "a\x1bb", "a\x7fb",
		"<b>bold</b>", "a<b", "a>b", "<", ">", "a\u202eb", "a\u00a0b", "a\u2028b", "a\u0085b", "\u200b",
		"a\xffb", "a\xc3",
	}
	checkGrammar(t, credentialwire.ValidPresentation, valid, invalid)
}

func TestPresentationIdentifiers(t *testing.T) {
	t.Run("category", func(t *testing.T) {
		checkGrammar(t, credentialwire.ValidCategory, []string{
			"token", "login", "certificate", "ssh", "cloud", "kubernetes", "database", "source-control", "other",
		}, []string{
			"", "Token", "tokens", "token ", "cloud\n", "source_control", "sourcecontrol", "git", "aws", "default",
			"other\x00",
		})
	})
	t.Run("icon", func(t *testing.T) {
		checkGrammar(t, credentialwire.ValidIconID, []string{
			"key-round", "a", "shield-check", "square-terminal", "git-branch", "x1", strings.Repeat("a", 32),
		}, []string{
			"", "Key", "key_round", "key round", "https://example.test/i.svg", "//example.test/i", "../x", "a/b",
			"a.svg", "-a", "a-", "a--b", "1a", "é", "data:image/png;base64,AAAA", "a\n", strings.Repeat("a", 33),
		})
	})
	t.Run("group", func(t *testing.T) {
		checkGrammar(t, credentialwire.ValidGroupName, []string{
			"access-keys", "a", "connection", strings.Repeat("a", 64),
		}, []string{
			"", "Access", "a_b", "a b", "-a", "a-", "a--b", "0a", strings.Repeat("a", 65), "a\n",
		})
	})
}

func TestPluginID(t *testing.T) {
	valid := []string{
		"a", "A", "0", "9Vault", "-", "_", "-vault", "_vault", "vault-", "vault_", ".vault",
		"my_plugin-1", "Acme.Vault-1", "a--b", "a..b", "...vault", "core", "vault.con",
		".CON", "com0.json", "LPT10", "auxiliary", "NUL_", strings.Repeat("p", 255),
	}
	invalid := []string{
		"", ".", "..", "...", "vault.", "a.b.", " a", "a ", "a b", "a:b", `a\b`, "a/b",
		"a\tb", "a\n", "a\x00b", "é", "a\xff", "con", "CoN.ext", "PRN", "AuX.x", "nUl",
		"com1", "CoM9.ext", "lPt1.ext", "LPT9",
	}
	checkGrammar(t, credentialwire.ValidPluginID, valid, invalid)
	checkGrammar(t, func(id string) bool { return state.ValidateComponent(id) == nil }, valid, invalid)
	// The byte ceiling belongs to the wire, not the state-component grammar.
	long := strings.Repeat("p", 256)
	if state.ValidateComponent(long) != nil || credentialwire.ValidPluginID(long) {
		t.Fatal("wire and state component length policies changed")
	}
}

func TestTypeID(t *testing.T) {
	canonical := []string{
		"core.bearer/v1", "core.basic/v1", "core.x509/v1", "core.ssh-key/v1",
		"core.ssh-cert/v1", "core.oauth-token-set/v1", "core.opaque/v1",
	}
	// 255 namespace bytes + dot + 128 name bytes + /v + 126 digits = 512 bytes.
	atLimit := strings.Repeat("p", 255) + "." + strings.Repeat("x", 128) + "/v" + strings.Repeat("9", 126)
	declared := []string{
		"a.b/v1", "aws.sigv4/v1", "registry.robot-basic/v1", "p-2.t-3/v10",
		"core2.bearer/v1", "core-addon.bearer/v1", "other.core/v2", "Core.opaque/v1", "core.vendor.key/v1",
		"a.b.c/v1", "a..b.c/v1", ".vault.key/v1", "0a.b/v1", "A.b/v1", "a_.b/v1",
		"a-.b/v1", "a--x.b/v1", "my_plugin-1.key/v1", "a.b/v" + strings.Repeat("9", 507), atLimit,
	}
	invalid := []string{
		"", "bare/v1", ".b/v1", "a./v1", "a..b/v1", "CON.b/v1", "cOm2.x.key/v1",
		"a.0b/v1", "a.B/v1", "a.b_c/v1", "a.b-/v1", "a.é/v1", "a.\xff/v1",
		"a.b", "a.b/1", "a.b/V1", "a.b/v", "a.b/v0", "a.b/v01",
		"a.b/v-1", "a.b/v+1", "a.b/v1a", "a.b/v1.0", "a.b/v1/v2",
		" a.b/v1", "a.b/v1\n", "a.b/v1\x00", atLimit + "0",
		strings.Repeat("p", 256) + ".x/v1", "p." + strings.Repeat("x", 129) + "/v1",
		"core.custom/v1", "core.bearer/v2", "core.basic/v01",
	}
	t.Run("reference", func(t *testing.T) {
		checkGrammar(t, credentialwire.ValidTypeID, canonical, invalid)
		checkGrammar(t, credentialwire.ValidTypeID, declared, nil)
	})
	t.Run("declaration", func(t *testing.T) {
		checkGrammar(t, credentialwire.ValidDeclaredTypeID, declared, canonical)
		checkGrammar(t, credentialwire.ValidDeclaredTypeID, nil, invalid)
	})
}

func TestLocalNameGrammar(t *testing.T) {
	atLimit := strings.Repeat("a", credentialwire.MaxIDBytes)
	valid := []string{"a", "api", "a0", "a-0", "native-api-v2", atLimit}
	invalid := []string{
		"", "0", "0a", "API", "api-V2", "-api", "api-", "api--v2", "p.api",
		"api/v1", " api", "api ", "a\tb", "api\n", "a\x00b", "é", "a\xff", atLimit + "x",
	}
	for _, kind := range []struct {
		label string
		check func(string) bool
	}{
		{"slot", credentialwire.ValidSlot},
		{"issuer", credentialwire.ValidIssuer},
		{"field", credentialwire.ValidFieldName},
	} {
		t.Run(kind.label, func(t *testing.T) { checkGrammar(t, kind.check, valid, invalid) })
	}
	t.Run("field separators", func(t *testing.T) {
		fields := []string{"private_key", "certificate_chain", "a_0-b_c"}
		checkGrammar(t, credentialwire.ValidFieldName, fields, []string{"_a", "a_", "a__b", "a-_b", "a_-b"})
		checkGrammar(t, credentialwire.ValidSlot, nil, fields)
		checkGrammar(t, credentialwire.ValidIssuer, nil, fields)
	})
}

func TestFeatureGrammar(t *testing.T) {
	atLimit := "credential." + strings.Repeat("a", credentialwire.MaxIDBytes-len("credential..v1")) + ".v1"
	checkGrammar(t, credentialwire.ValidFeature, []string{
		"credential.material.v1", "credential.host-callback.v1", "credential.future-trait.v1",
		"credential.material.v2", "credential.x2.v123", atLimit,
	}, []string{
		"", "material", "material.v1", "credential", "credential.", "credential..v1",
		"Credential.material.v1", "other.material.v1", "credential.extra.name.v1", "credential.name..v1",
		"credential.0name.v1", "credential.-a.v1", "credential.a-.v1", "credential.a--b.v1",
		"credential.a_b.v1", "credential.a\x00b.v1", "credential.é.v1", "credential.a\xff.v1",
		"credential.a/v1", "credential.a.1", "credential.a.V1", "credential.a.v", "credential.a.v0",
		"credential.a.v01", "credential.a.v+1", "credential.a.v-1", "credential.a.v1.0",
		"credential.a.v1x", "credential.a.v1\n", atLimit + "0",
	})
}

func TestClosedVocabulary(t *testing.T) {
	t.Run("revocation", func(t *testing.T) {
		checkGrammar(t, credentialwire.ValidRevocation, []string{"ttl-bound", "explicit", "verified"}, []string{
			"", "ttl", "TTL-BOUND", "static", "revoked", "verified ", "other",
		})
	})
	t.Run("delivery", func(t *testing.T) {
		checkGrammar(t, credentialwire.ValidDelivery, []string{"material"}, []string{
			"", "injected", "identity", "Material", "material\x00", "other",
		})
	})
	t.Run("failure", func(t *testing.T) {
		checkGrammar(t, credentialwire.ValidFailureCode, []string{
			"CREDENTIAL_REQUIRED", "REAUTHENTICATION_REQUIRED", "ACCESS_REQUIRED",
		}, []string{
			"", "UNAUTHORIZED", "FORBIDDEN", "credential_required", "ACCESS_REQUIRED\n", "OTHER",
		})
	})
}
