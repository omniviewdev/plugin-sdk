package rpcmeta

// ProtocolVersionKey is the gRPC metadata header for the plugin context format. Its value is
// contract.RPCMetaProtocol, which names the format independently of the go-plugin handshake and the capability wire
// versions.
const ProtocolVersionKey = "omniview-protocol-version"
