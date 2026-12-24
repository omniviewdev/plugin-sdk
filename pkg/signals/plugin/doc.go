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
// is sent. Configure answers Unimplemented, which the host reads as unsupported, for a provider that is not a
// signals.Configurer, and so does Open for a provider that is not a signals.Streamer.
//
// # Settings
//
// Configure is one operation on the datasources of a connection, admitted as the other unary requests are. No message
// of it holds a secret. It runs under the admission of its connection (resourcev2.ConnectionContextProvider), the
// registry that the SDK binds or the provider's own, and a plugin with none does not serve it. A datasource is saved or
// tested only after the plugin's server has read the provider's form and the form accepts its values
// (signals.Form.Check), so that a value that the form does not declare, or a URL with a user or a query, never reaches
// the operation. The form names only slots that the plugin declared to the credential service, a datasource of a slot
// with pinned origins is saved only with URLs of them (CheckPins), and a test of values that are not saved reaches the
// provider with no id and no slot, unless it is one with a sign-in. The answer loses the values of settings that the
// form no longer has (signals.Form.Conform) and is held to the request (ConfigureResponse.Validate).
//
// FindSources is what a connection holds that looks like a data source (signals.SourceFinder), admitted as Configure
// is. A plugin that does not serve it, and one built before the call, answer Unimplemented, so no catalog says it.
//
// The plugin's server says in each catalog whether it serves Configure (signals.Catalog.Configure), and the client
// sends none to a plugin whose catalog does not say it: such a call is answered Unimplemented here. When the catalog
// cannot be read the client sends the request, which a plugin that does not know the method answers Unimplemented.
// The client reads an answer Redacted, so that one text that looks like a credential is left out and counted and does
// not fail the list. Configure is told to no session: a session keeps the settings that it was opened with.
//
// # The stream
//
// Open serves every live session of the plugin on one stream, which the host opens with its first session. The host
// sends the opening of a session, its calls (an update of the selection, a page of sources, a page of the values of a
// facet), its acknowledgements and its close; the plugin sends the opening or the refusal, the frames and the reports.
// Everything that the host sends is admitted with signals.AdmitWire, strictly, before it is decoded, and the stream
// has the receive limit of signals.MaxWireMessageBytes: a message that is refused ends the stream with a sentence of
// this SDK that holds nothing of it. Session numbers are the host's and only go up. A request for a session or a call
// that does not pass its own checks is refused for that session or call, and the provider does not hear of it. A
// plugin serves at most two streams at once (the host's stream, and the one that it opens again while the first is
// ending), and refuses another with ResourceExhausted.
//
// A session is opened before it ends: an end that the provider reports before the plugin has said that the session is
// open, from inside Open itself, is sent after Opened. A panic of provider code (Open, a call, Close) fails what
// panicked with Internal and ends nothing else: the session is refused, the call fails, or the session ends as if
// Close had returned. It is logged by the type of its value and the frames of its stack, never by its value. The
// provider's own end does not wait for the calls in flight, which it may end from inside: their answers may follow it.
// The host takes nothing of a session before its Open has returned, so a frame that a provider sends before that, and
// that does not fit in the first credit, is refused at once rather than left to wait for ever.
//
// Flow is explicit and bounded. A frame costs the bytes of its message (at least a small floor) against the credit of
// its session, signals.FlowBudgetBytes, and Send waits for credit; the host releases it with an acknowledgement, and an
// acknowledgement of more than was sent is clamped to what was sent. A session that has no credit sends nothing and
// loses nothing: the provider's own sender waits in Send, and the plugin keeps at most signals.OutputBuffer messages
// ahead of the writer of the stream. Reports are not gated by credit. There is no heartbeat, timer or idle rule in
// the stream: a stream and its sessions end by the host's close, the end of the provider, or the end of the
// connection. When the host cancels the stream every session ends and every goroutine of it returns.
//
// An acknowledgement is the host's and ends in the plugin: it never reaches the provider.
//
// The numbers of the frames are checked as they come: a session's frames carry Seq 1, 2, 3 and so on, and the entries
// of the tables are numbered in the order of first use.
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
//
// Open opens a session on the one stream that the client holds for the plugin, and returns the signals.Session of it
// once the plugin has said that it is open. The sink that it is given is the host's own and is only a receiver: the
// client calls its Send for each frame and its Report for each report, and never Next. The client checks every message
// of the plugin as it comes in (its bytes against the caps before it is decoded, then its numbering and tables: a gap,
// a repeat, a frame after the end, a frame that goes beyond the credit it was given), acknowledges a frame once the
// sink has taken it, and ends a session whose plugin breaks a rule: the plugin is told to close, and the sink is
// given one report of the end, with the cause EndFailed and a sentence that holds nothing that the plugin sent. A
// message that cannot be told to any session (it does not decode, or names a session that is not live) ends the
// stream and every session on it, and so does a message for a session whose open the client has not yet sent. An
// answer to a call that crossed the end of its session is no such message: the call fails at the end, and the stream
// waits for its answer, for at most a bounded number of such answers, past which it is retired. A sink is called only
// once the plugin has said that its session is open, and the last item that it is given is always exactly one report
// that the session ended: the plugin's own, or the client's, with the cause EndFailed or EndConnectionLost. A sink
// whose open failed is given nothing. A plugin that sends past its credit is ended and not buffered for: the client's
// queue of a session is bounded by its credit and by a cap on the reports that are not yet taken, and a session holds
// one of the client's places until its sink has had the last of it, so that sessions that the plugin ends while their
// sinks are slow are bounded too. The opens are sent in the order of their numbers, and an open that was never sent
// is dropped without a word to the plugin. The stream is opened with a
// context of the client's own, and carries nothing of the caller's: no deadline, no metadata and no trace; the
// caller's context decides only how long Open waits. Close ends the stream, and every session on it, cancels what
// every sink is in, and waits for every goroutine of the client until its context ends; then it cancels the last
// reports too, and returns once every goroutine of the client has returned or is held in a sink's own code.
package signalsplugin
