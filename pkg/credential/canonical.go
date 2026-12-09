package credential

import "slices"

// canonicalTable is the closed canonical v1 schema with its English presentation. It is the one
// source of the material checks, of the fields a subtype inherits and of [CanonicalTypes]. Never
// modify it: every lookup copies.
//
//nolint:gochecknoglobals // Immutable table, built once rather than per lookup.
var canonicalTable = [...]TypeDeclaration{
	{
		ID: TypeBearer, Title: "Bearer token", Category: CategoryToken, Icon: "key-round",
		Description: "A token sent in an HTTP Authorization: Bearer header.",
		Fields: []Field{
			{
				Name: fieldToken, Secret: true, Required: true, Format: FormatBearerToken,
				Label: "Token", Help: "Sent as given. It does not have to be a JWT.",
			},
		},
	},
	{
		ID: TypeBasic, Title: "Username and password", Category: CategoryLogin, Icon: "lock",
		Description: "A user name and password, for HTTP Basic authentication or a plain sign-in.",
		Fields: []Field{
			{Name: fieldUsername, Required: true, Format: FormatText, Label: "Username", Placeholder: "alice"},
			{Name: fieldPassword, Secret: true, Required: true, Format: FormatText, Label: "Password"},
		},
	},
	{
		ID: TypeX509, Title: "X.509 certificate", Category: CategoryCertificate, Icon: "shield-check",
		Description: "A certificate chain and its private key, for client authentication or TLS.",
		Fields: []Field{
			{
				Name: fieldCertificateChain, Required: true, Format: FormatPEMCertificateChain, Multiline: true,
				Label: "Certificate chain", Help: "PEM, the leaf certificate first.",
				Placeholder: "-----BEGIN CERTIFICATE-----",
			},
			{
				Name: fieldPrivateKey, Secret: true, Required: true, Format: FormatPEMPrivateKey, Multiline: true,
				Label: "Private key", Help: "PEM, the key which matches the leaf certificate.",
				Placeholder: "-----BEGIN PRIVATE KEY-----",
			},
		},
	},
	{
		ID: TypeSSHKey, Title: "SSH key", Category: CategorySSH, Icon: "square-terminal",
		Description: "An OpenSSH private key.",
		Fields: []Field{
			{
				Name: fieldPrivateKey, Secret: true, Required: true, Format: FormatOpenSSHPrivateKey, Multiline: true,
				Label: "Private key", Help: "OpenSSH format.", Placeholder: "-----BEGIN OPENSSH PRIVATE KEY-----",
			},
		},
	},
	{
		ID: TypeSSHCert, Title: "SSH certificate", Category: CategorySSH, Icon: "square-terminal",
		Description: "A signed OpenSSH user certificate and the private key it was issued for.",
		Fields: []Field{
			{
				Name: fieldCertificate, Required: true, Format: FormatOpenSSHUserCertificate,
				Label: "Certificate", Help: "One line, as ssh-keygen -s writes it.",
				Placeholder: "ssh-ed25519-cert-v01@openssh.com AAAA...",
			},
			{
				Name: fieldPrivateKey, Secret: true, Required: true, Format: FormatOpenSSHPrivateKey, Multiline: true,
				Label: "Private key", Help: "The key the certificate was issued for.",
			},
		},
	},
	{
		ID: TypeOAuthTokenSet, Title: "OAuth tokens", Category: CategoryToken, Icon: "globe",
		Description: "An access token, an optional refresh token and the token type.",
		Fields: []Field{
			{Name: fieldAccessToken, Secret: true, Required: true, Format: FormatOAuthToken, Label: "Access token"},
			{
				Name: fieldRefreshToken, Secret: true, Format: FormatOAuthToken, Label: "Refresh token",
				Help: "Gets a new access token when the current one expires. Optional.",
			},
			{
				Name: fieldTokenType, Required: true, Format: FormatOAuthTokenType, Label: "Token type",
				Help: "Usually Bearer.", Default: "Bearer",
			},
		},
	},
	{
		ID: TypeOpaque, Title: "Opaque value", Category: CategoryOther, Icon: "scroll-text",
		Description: "A secret with no structure. Only a plugin which asks for this type can use it.",
		Fields: []Field{
			{Name: fieldValue, Secret: true, Required: true, Format: FormatBytes, Label: "Value"},
		},
	},
	{
		ID: TypeAWSCredentials, Title: "AWS credentials", Category: CategoryCloud, Icon: "cloud",
		Description: "An access key pair, with a session token when the credentials are temporary.",
		Fields: []Field{
			{
				Name: fieldAccessKeyID, Required: true, Format: FormatAWSAccessKeyID, Label: "Access key ID",
				Help:        "20 characters. AKIA starts a long-lived key, ASIA a temporary one.",
				Placeholder: "AKIAIOSFODNN7EXAMPLE",
			},
			{
				Name: fieldSecretAccessKey, Secret: true, Required: true, Format: FormatAWSSecretAccessKey,
				Label: "Secret access key", Help: "40 characters. AWS shows it once, when the key is created.",
			},
			{
				Name: fieldSessionToken, Secret: true, Format: FormatAWSSessionToken, Label: "Session token",
				Help: "Only for temporary credentials, such as those from STS or SSO.",
			},
		},
	},
}

// canonicalFields returns the SDK-owned base schema, not a plugin declaration.
// The caller owns the slice; merging a subtype cannot mutate the next lookup.
func canonicalFields(id string) ([]Field, bool) {
	for i := range canonicalTable {
		if canonicalTable[i].ID == id {
			return cloneFields(canonicalTable[i].Fields), true
		}
	}
	return nil, false
}

// CanonicalTypes returns the canonical types, the closed set the SDK owns in the core namespace, in
// the order of the Type constants. Each has its exact ID, its schema (the fields, which are secret or
// required, their formats and which are multiline) and its English presentation: a title, a
// description, a category and an icon, and for every field a label and, where it helps, help, a
// placeholder or a default. The schema is what the SDK checks material against and what a subtype
// inherits. The presentation is a default for a host which draws a canonical type: no plugin can
// change it, because the namespace is the SDK's, and a plugin's own types carry their own. A peer
// sends core.aws-credentials/v1 only after both negotiated credential.aws-credentials.v1. The
// result belongs to the caller.
func CanonicalTypes() []TypeDeclaration {
	out := make([]TypeDeclaration, len(canonicalTable))
	for i, d := range canonicalTable {
		d.Fields = cloneFields(d.Fields)
		d.Groups = slices.Clone(d.Groups)
		out[i] = d
	}
	return out
}
