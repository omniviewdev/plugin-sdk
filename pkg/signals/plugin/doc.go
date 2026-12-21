// Package signalsplugin is the go-plugin glue of the signals capability: the gRPC server that a plugin runs for its
// signals.Provider, and the client that the host holds of it, which is a signals.Provider too.
//
// A plugin registers one capability, "signals", with RegisterPlugin, and announces it only by doing so: a plugin that
// registers no provider reports no signals capability.
//
// The precondition of the caller: the client does not check the capability. A host makes a Client only for a plugin
// that reported "signals", and sends no field of the wire to a peer that did not announce the feature. A Client of a
// plugin that did not is a caller's bug, which the plugin answers as Unimplemented. A host built before the capability
// refuses a plugin that registers it, so a plugin that registers it needs a host that is upgraded first.
//
// # Server
//
// Each unary request is admitted before the generated decoder reads it: the bytes are checked against the caps of
// pkg/signals (signals.AdmitWire) where they are, with the host's side of the wire read strictly, then decoded, then
// converted with the counts checked and then validated (Validate). Only then does the provider run. A request that
// fails any step reaches the caller as InvalidArgument and no provider code has run. The deadline of a query is the
// provider's context deadline, and the end of the call by its caller ends the provider's context.
//
// What the provider returns is checked before it is sent (Catalog.Validate, QueryResponse.Validate): an answer that
// breaks the contract is the provider's Internal error and never a frame on the wire. A provider's error is read by its
// kind (signals.ProviderErrorKindOf, with the typed constructors signals.Unavailable and the others): the call fails
// with the gRPC code of the kind and the sentence of this SDK, and nothing that the provider wrote about the failure
// is sent. The Open stream and Configure answer Unimplemented, which the host reads as unsupported, until the
// provider serves them.
//
// # Client
//
// Everything that a plugin sends is untrusted. The client receives at most signals.MaxWireMessageBytes in a message,
// admits the bytes against the caps before it decodes them, reads them with the decoders of pkg/signals, which check
// every count before they allocate, and runs Validate on the result, so that a text that holds a control or a format
// character, or a frame that breaks any other rule, is refused whoever sent it. A status that a plugin sends is kept as
// its code with the sentence of the code's kind: the plugin's message and its details are dropped, so that the hub,
// which reads only the code, is never handed a word of the plugin's to show. An error never holds a byte that the
// plugin sent.
package signalsplugin
