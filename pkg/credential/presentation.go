package credential

import (
	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

// The closed list of categories which a [Type] or an [Issuer] may name in Category. A host
// groups credentials by them, so any other value is refused: a host never meets a category it
// does not know. A category needs a host that negotiated credential.presentation.v1.
const (
	// CategoryToken groups bearer and OAuth tokens and other single secret strings.
	CategoryToken = cw.CategoryToken
	// CategoryLogin groups a user name and password.
	CategoryLogin = cw.CategoryLogin
	// CategoryCertificate groups certificates and their keys.
	CategoryCertificate = cw.CategoryCertificate
	// CategorySSH groups SSH keys and certificates.
	CategorySSH = cw.CategorySSH
	// CategoryCloud groups the credentials of a cloud provider.
	CategoryCloud = cw.CategoryCloud
	// CategoryKubernetes groups the credentials of a Kubernetes cluster.
	CategoryKubernetes = cw.CategoryKubernetes
	// CategoryDatabase groups the credentials of a database or a message broker.
	CategoryDatabase = cw.CategoryDatabase
	// CategorySourceControl groups the credentials of a code host or registry.
	CategorySourceControl = cw.CategorySourceControl
	// CategoryOther groups what no other category fits.
	CategoryOther = cw.CategoryOther
)

// The format vocabulary: the spellings a [Field] may name in Format which a host knows, to draw
// the right control and to check what a person types. A host treats a format as a hint. One it
// does not know, including any a plugin invents, is plain text, so the SDK admits any format
// which is one line of printable text. A host's own check of the material and a plugin's
// Validate have the last word: a format promises no more than its description. The canonical
// types use the first twelve.
const (
	// FormatText is one line of text with no further structure.
	FormatText = "text"
	// FormatBytes is an uninterpreted value which may span lines.
	FormatBytes = "bytes"
	// FormatBearerToken is a bearer token: one line, no whitespace.
	FormatBearerToken = "bearer-token"
	// FormatOAuthToken is an OAuth access or refresh token.
	FormatOAuthToken = "oauth-token"
	// FormatOAuthTokenType is the type of an OAuth token, usually Bearer.
	FormatOAuthTokenType = "oauth-token-type"
	// FormatPEMCertificateChain is PEM certificates, the leaf first.
	FormatPEMCertificateChain = "pem-certificate-chain"
	// FormatPEMPrivateKey is a PEM private key.
	FormatPEMPrivateKey = "pem-private-key"
	// FormatOpenSSHPrivateKey is an OpenSSH private key.
	FormatOpenSSHPrivateKey = "openssh-private-key"
	// FormatOpenSSHUserCertificate is an OpenSSH user certificate on one line.
	FormatOpenSSHUserCertificate = "openssh-user-certificate"
	// FormatAWSAccessKeyID is the ID of an AWS access key: 20 characters, AKIA for a long-lived
	// key and ASIA for a temporary one.
	FormatAWSAccessKeyID = "aws-access-key-id"
	// FormatAWSSecretAccessKey is the secret of an AWS access key: 40 characters.
	FormatAWSSecretAccessKey = "aws-secret-access-key"
	// FormatAWSSessionToken is the session token of temporary AWS credentials.
	FormatAWSSessionToken = "aws-session-token"

	// FormatURL is an http or https URL.
	FormatURL = "url"
	// FormatURI is a URI of any scheme, such as a connection string. It may carry a secret, so
	// a host never echoes one.
	FormatURI = "uri"
	// FormatHost is a host name or an IP address, without a scheme, a port or a path.
	FormatHost = "host"
	// FormatPort is a TCP or UDP port number, 1 to 65535.
	FormatPort = "port"
	// FormatEmail is an email address.
	FormatEmail = "email"
	// FormatUUID is a UUID in its 8-4-4-4-12 hexadecimal form.
	FormatUUID = "uuid"
	// FormatDuration is a length of time, such as 15m or 1h, or a number of seconds.
	FormatDuration = "duration"
	// FormatJSON is a JSON document.
	FormatJSON = "json"
	// FormatPEMCertificate is one PEM certificate.
	FormatPEMCertificate = "pem-certificate"
	// FormatOpenSSHPublicKey is an OpenSSH public key on one line.
	FormatOpenSSHPublicKey = "openssh-public-key"
	// FormatAWSARN is an Amazon Resource Name.
	FormatAWSARN = "aws-arn"
	// FormatAWSRegion is the name of an AWS region, such as us-east-1.
	FormatAWSRegion = "aws-region"
	// FormatAWSAccountID is an AWS account ID: 12 digits.
	FormatAWSAccountID = "aws-account-id"
)

// FieldGroup names a section of the form of a [Type]. A [Field] names it in its Group. Name is
// lowercase letters and digits with single interior hyphens, at most 64 bytes, and unique within
// the type. Title is the section's heading: presentation text of at most 64 bytes, required,
// since a group exists to show it (see [Field] for the rules of presentation text). Collapsed
// hints that a form shows the section folded.
type FieldGroup struct {
	Name      string
	Title     string
	Collapsed bool
}

// Choice is one value a person may pick for a [Field], with the name which a form shows for it.
// Both are presentation text, required: a Value of at most 128 bytes, unique within the field,
// and a Label of at most 64.
type Choice struct {
	Value string
	Label string
}
