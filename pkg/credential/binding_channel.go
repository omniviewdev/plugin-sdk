package credential

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

// A certificate identifies a peer, not a connection. TLS exporters distinguish
// even two sockets between the same pair of processes using the same keys.
// Neither certificate bytes nor exporters go into RPC metadata or diagnostics.
type tlsChannel struct {
	leaf     *x509.Certificate
	key      []byte
	observer *dialObserver // only the client transport that actually selected Bind can supply this tag
}

func verifiedPeer(auth credentials.AuthInfo) bool {
	info, ok := auth.(credentials.TLSInfo)
	return ok && verifiedTLS(&info.State)
}

func verifiedTLS(s *tls.ConnectionState) bool {
	// A server-authenticated TLS client can have a verified chain without
	// presenting any certificate. Do not assert mutual TLS on that basis.
	// A resumed handshake that cannot attest its local certificate fails closed.
	return s.HandshakeComplete && len(s.LocalCertificate) != 0 && len(s.PeerCertificates) != 0 &&
		len(s.VerifiedChains) != 0 && len(s.VerifiedChains[0]) != 0 && s.PeerCertificates[0] != nil &&
		s.PeerCertificates[0].Equal(s.VerifiedChains[0][0])
}

func authenticatedChannel(auth credentials.AuthInfo) (tlsChannel, bool) {
	info, ok := auth.(credentials.TLSInfo)
	if !ok || !verifiedTLS(&info.State) {
		return tlsChannel{}, false
	}
	s := &info.State
	key, err := s.ExportKeyingMaterial("EXPORTER-Omniview-Credential-Binding-v1", nil, sha256.Size)
	if err != nil {
		return tlsChannel{}, false
	}
	return tlsChannel{leaf: s.PeerCertificates[0], key: key}, true
}

func incomingChannel(ctx context.Context) (tlsChannel, bool) {
	p, ok := peer.FromContext(ctx)
	if !ok || p == nil {
		return tlsChannel{}, false
	}
	return authenticatedChannel(p.AuthInfo)
}

func (c tlsChannel) matches(actual tlsChannel) bool {
	return c.leaf != nil && actual.leaf != nil && len(c.key) == sha256.Size && hmac.Equal(c.key, actual.key)
}

// gRPC calls this on the actual selected subchannel before sending headers
// or a body, including on reconnects and transparent retries.
type channelCheck func(tlsChannel) (map[string]string, error)

func (channelCheck) RequireTransportSecurity() bool { return true }

func (check channelCheck) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	info, ok := credentials.RequestInfoFromContext(ctx)
	if ok {
		if channel, verified := authenticatedChannel(info.AuthInfo); verified {
			channel.observer, _ = ctx.Value(dialObserverKey{}).(*dialObserver)
			return check(channel)
		}
	}
	return nil, classError(codes.Unauthenticated)
}

type channelPair struct{ primary, callback tlsChannel }

// Both endpoints must know both TLS exporters. Distinct labels prevent a
// broker from reflecting the plugin's proof as the host's acknowledgement.
func (p channelPair) proof(label string) []byte {
	mac := hmac.New(sha256.New, p.primary.key)
	mac.Write([]byte(label))
	mac.Write(p.callback.key)
	return mac.Sum(nil)
}

const (
	pluginProof = "omniview.sdk.credential.v1/plugin"
	hostProof   = "omniview.sdk.credential.v1/host"
	proofHeader = "omniview-credential-binding-proof-bin"
)

func (p channelPair) verifies(label string, values []string) bool {
	return len(values) == 1 && len(values[0]) == sha256.Size && hmac.Equal([]byte(values[0]), p.proof(label))
}
