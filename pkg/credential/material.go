package credential

import (
	"errors"
	"fmt"
	"io"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

// Exact canonical type IDs. Only the SDK owns the core namespace. Every one but
// TypeAWSCredentials was admitted by the first release: a peer sends the AWS ID
// only after both negotiated credential.aws-credentials.v1.
const (
	TypeBearer         = cw.Bearer
	TypeBasic          = cw.Basic
	TypeX509           = cw.X509
	TypeSSHKey         = cw.SSHKey
	TypeSSHCert        = cw.SSHCert
	TypeOAuthTokenSet  = cw.OAuthTokenSet
	TypeOpaque         = cw.Opaque
	TypeAWSCredentials = cw.AWSCredentials
)

const (
	fieldToken            = "token"
	fieldUsername         = "username"
	fieldPassword         = "password"
	fieldCertificateChain = "certificate_chain"
	fieldPrivateKey       = "private_key"
	fieldCertificate      = "certificate"
	fieldAccessToken      = "access_token"
	fieldRefreshToken     = "refresh_token"
	fieldTokenType        = "token_type"
	fieldValue            = "value"
	fieldAccessKeyID      = "access_key_id"
	fieldSecretAccessKey  = "secret_access_key"
	fieldSessionToken     = "session_token"
)

// canonicalFields returns the SDK-owned base schema, not a plugin declaration.
// The caller owns the slice; merging a subtype cannot mutate the next lookup.
func canonicalFields(id string) ([]Field, bool) {
	switch id {
	case TypeBearer:
		return []Field{{Name: fieldToken, Secret: true, Required: true, Format: "bearer-token"}}, true
	case TypeBasic:
		return []Field{
			{Name: fieldUsername, Required: true, Format: "text"},
			{Name: fieldPassword, Secret: true, Required: true, Format: "text"},
		}, true
	case TypeX509:
		return []Field{
			{Name: fieldCertificateChain, Required: true, Format: "pem-certificate-chain", Multiline: true},
			{Name: fieldPrivateKey, Secret: true, Required: true, Format: "pem-private-key", Multiline: true},
		}, true
	case TypeSSHKey:
		return []Field{
			{Name: fieldPrivateKey, Secret: true, Required: true, Format: "openssh-private-key", Multiline: true},
		}, true
	case TypeSSHCert:
		return []Field{
			{Name: fieldCertificate, Required: true, Format: "openssh-user-certificate"},
			{Name: fieldPrivateKey, Secret: true, Required: true, Format: "openssh-private-key", Multiline: true},
		}, true
	case TypeOAuthTokenSet:
		return []Field{
			{Name: fieldAccessToken, Secret: true, Required: true, Format: "oauth-token"},
			{Name: fieldRefreshToken, Secret: true, Format: "oauth-token"},
			{Name: fieldTokenType, Required: true, Format: "oauth-token-type"},
		}, true
	case TypeOpaque:
		return []Field{{Name: fieldValue, Secret: true, Required: true, Format: "bytes"}}, true
	case TypeAWSCredentials:
		return []Field{
			{Name: fieldAccessKeyID, Required: true, Format: "aws-access-key-id"},
			{Name: fieldSecretAccessKey, Secret: true, Required: true, Format: "aws-secret-access-key"},
			{Name: fieldSessionToken, Secret: true, Format: "aws-session-token"},
		}, true
	default:
		return nil, false
	}
}

// Material holds the protected bytes of an authorized schema projection. Every
// value is protected, even a username or certificate. Constructors and readers
// share byte slices with their caller; they neither copy nor normalize data.
//
// Canonical fields and format identifiers (all required unless noted):
//
//	Type                Field: format
//	core.bearer/v1      token: bearer-token (secret)
//	core.basic/v1       username: text; password: text (secret)
//	core.x509/v1        certificate_chain: pem-certificate-chain; private_key: pem-private-key (secret)
//	core.ssh-key/v1     private_key: openssh-private-key (secret)
//	core.ssh-cert/v1    certificate: openssh-user-certificate; private_key: openssh-private-key (secret)
//	core.oauth-token-set/v1  access_token: oauth-token (secret); refresh_token: oauth-token (optional, secret);
//	                         token_type: oauth-token-type
//	core.opaque/v1      value: bytes (secret)
//	core.aws-credentials/v1  access_key_id: aws-access-key-id; secret_access_key: aws-secret-access-key (secret);
//	                         session_token: aws-session-token (optional, secret)
//
// Read helpers require the nonempty canonical fields but allow subtype fields.
// They do not determine a material's type, validate cryptographic encodings,
// verify a key pair, or authorize its use. Use the known type and adapter.
//
// Material and the SDK's protected requests and results redact ordinary fmt
// verbs (such as %v, %+v, %#v, %s and %q) and encoding/json output. The
// stock slog handlers and the SDK's hclog backend redact these values in
// rendered text and JSON. Gob encoding is refused.
//
// Rendering is not a confidentiality boundary. %p, invalid operands (such
// as %w on a non-error), and fmt on unexported fields can bypass Format.
// Reflection-based serializers need not honor these methods. Structured log
// sinks receive the live value, not its rendering. Do not send protected
// values to arbitrary loggers or serializers, convert Material to an unnamed
// map for output, or log extracted keys, byte slices, handles or state.
type Material map[string][]byte

const protectedText = "[REDACTED]"

var errProtectedGob = errors.New("cannot gob-encode protected credential data")

// Embed in containers so ordinary fmt and JSON redact the entire value and
// encoding/gob refuses it without inspecting any fields.
// Protected fields also carry json:"-" because JSON flattens anonymous structs
// when a wrapper has conflicting promoted MarshalJSON methods.
type protectedRendering struct{}

func (protectedRendering) String() string   { return protectedText }
func (protectedRendering) GoString() string { return protectedText }

func (protectedRendering) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, protectedText)
}

func (protectedRendering) MarshalJSON() ([]byte, error) {
	return []byte(`"` + protectedText + `"`), nil
}

// GobEncode refuses to serialize protected requests and results.
func (protectedRendering) GobEncode() ([]byte, error) { return nil, errProtectedGob }

// String redacts field names and values.
func (Material) String() string { return protectedText }

// GoString redacts material in Go-syntax diagnostics.
func (Material) GoString() string { return protectedText }

// Format redacts material when fmt calls the formatter for the given verb.
func (Material) Format(s fmt.State, verb rune) { protectedRendering{}.Format(s, verb) }

// MarshalJSON returns only a fixed redaction. JSON is not a material transport.
func (Material) MarshalJSON() ([]byte, error) { return protectedRendering{}.MarshalJSON() }

// GobEncode refuses to serialize material, including field names.
func (Material) GobEncode() ([]byte, error) { return nil, errProtectedGob }

// Wipe clears each visible byte slice in place and removes all map entries.
// Aliases of the map and of those bytes observe the changes. Call only after
// every user has finished. Wipe cannot erase independent copies, strings,
// bytes outside each slice's length, or separately held handles or issuer state.
func (m Material) Wipe() {
	for _, v := range m {
		clear(v)
	}
	clear(m)
}

// Bearer packages bearer text without interpreting it as a JWT.
func Bearer(token []byte) Material { return Material{fieldToken: token} }

// ReadBearer reads the token field, never an OAuth token set's access_token.
func ReadBearer(m Material) ([]byte, error) { return readField(m, fieldToken) }

// Basic packages a username and password. Both values stay protected.
func Basic(username, password []byte) Material {
	return Material{fieldUsername: username, fieldPassword: password}
}

// ReadBasic returns the username first and the password second.
func ReadBasic(m Material) ([]byte, []byte, error) {
	return readFieldPair(m, fieldUsername, fieldPassword)
}

// X509 packages a leaf-first PEM certificate chain and its matching PEM private key.
func X509(certificateChain, privateKey []byte) Material {
	return Material{fieldCertificateChain: certificateChain, fieldPrivateKey: privateKey}
}

// ReadX509 returns the leaf-first certificate chain followed by the private key.
func ReadX509(m Material) ([]byte, []byte, error) {
	return readFieldPair(m, fieldCertificateChain, fieldPrivateKey)
}

// SSHKey packages an OpenSSH private key.
func SSHKey(privateKey []byte) Material { return Material{fieldPrivateKey: privateKey} }

// ReadSSHKey reads the OpenSSH private key.
func ReadSSHKey(m Material) ([]byte, error) { return readField(m, fieldPrivateKey) }

// SSHCert packages an OpenSSH user certificate and its matching private key.
func SSHCert(certificate, privateKey []byte) Material {
	return Material{fieldCertificate: certificate, fieldPrivateKey: privateKey}
}

// ReadSSHCert returns the user certificate followed by the private key.
func ReadSSHCert(m Material) ([]byte, []byte, error) {
	return readFieldPair(m, fieldCertificate, fieldPrivateKey)
}

// OAuthTokenSet packages an access token, optional refresh token, and token
// type. A nil or empty refresh token is omitted. No bearer projection is implied.
func OAuthTokenSet(accessToken, refreshToken, tokenType []byte) Material {
	m := Material{fieldAccessToken: accessToken, fieldTokenType: tokenType}
	if len(refreshToken) != 0 {
		m[fieldRefreshToken] = refreshToken
	}
	return m
}

// ReadOAuthTokenSet returns the access token, refresh token, and token type in
// that order. An absent refresh token is returned as nil.
func ReadOAuthTokenSet(m Material) ([]byte, []byte, []byte, error) {
	accessToken, tokenType, err := readFieldPair(m, fieldAccessToken, fieldTokenType)
	if err != nil {
		return nil, nil, nil, err
	}
	return accessToken, m[fieldRefreshToken], tokenType, nil
}

// Opaque packages uninterpreted bytes. This type is not a wildcard.
func Opaque(value []byte) Material { return Material{fieldValue: value} }

// ReadOpaque reads only the opaque value field, not arbitrary material.
func ReadOpaque(m Material) ([]byte, error) { return readField(m, fieldValue) }

// AWSCredentials packages an AWS access key ID, its secret access key and,
// for temporary credentials, a session token. A nil or empty session token is
// omitted. The material is only an access key pair: it names no region, role
// or signing scheme. The type needs credential.aws-credentials.v1 on both peers.
func AWSCredentials(accessKeyID, secretAccessKey, sessionToken []byte) Material {
	m := Material{fieldAccessKeyID: accessKeyID, fieldSecretAccessKey: secretAccessKey}
	if len(sessionToken) != 0 {
		m[fieldSessionToken] = sessionToken
	}
	return m
}

// ReadAWSCredentials returns the access key ID, the secret access key and the
// session token, in that order. An absent session token is returned as nil.
func ReadAWSCredentials(m Material) ([]byte, []byte, []byte, error) {
	accessKeyID, secretAccessKey, err := readFieldPair(m, fieldAccessKeyID, fieldSecretAccessKey)
	if err != nil {
		return nil, nil, nil, err
	}
	return accessKeyID, secretAccessKey, m[fieldSessionToken], nil
}

func readField(m Material, name string) ([]byte, error) {
	v := m[name]
	if len(v) == 0 {
		return nil, ErrInvalidMaterial
	}
	return v, nil
}

func readFieldPair(m Material, first, second string) ([]byte, []byte, error) {
	a, b := m[first], m[second]
	if len(a) == 0 || len(b) == 0 {
		return nil, nil, ErrInvalidMaterial
	}
	return a, b, nil
}
