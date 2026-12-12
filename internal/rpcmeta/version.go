package rpcmeta

// ProtocolVersionKey is the gRPC metadata header for the plugin context format.
const ProtocolVersionKey = "omniview-protocol-version"

// ProtocolVersion identifies the plugin context format independently of the
// go-plugin handshake and capability wire versions.
const ProtocolVersion = "2"
