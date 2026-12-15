// Package check is the plain data of a check and the vocabulary of an evaluation.
//
// A check is data, not code: a versioned record that names a problem, says where it applies (Target), tests a subject
// with one CEL expression (Check.When), explains a finding with named values and a sentence (Check.Evidence and
// Check.Message) and says how serious it is (Check.Severity). A Pack is a file of checks in the schema PackSchema,
// shipped by a plugin or written by a person. The types carry yaml and json tags and import no host code: a host
// decodes a pack into them, and the engine runs and stores what they describe. The package holds no evaluator, so it
// needs no CEL.
//
// # Evaluations
//
// Evaluating a check on one subject ends in an Outcome: the check fires, it clears, or it cannot tell. When it cannot
// tell, the Result carries a Reason from a closed set of five and a short Detail. Unknown never reads as healthy: only
// a clear resolves a finding, and a finding that was open stays open when its next evaluation is unknown.
//
// # Severity
//
// A check's severity is a step of the one scale in package severity, and ValidSeverity is the one rule on it: info,
// warning, error or fatal. Trace and debug are steps of the scale for logs and events, and a finding is not a log
// line, so a check cannot have either.
//
// # Findings and their fingerprints
//
// A finding is one check firing on one subject, and on one part of it when the check names parts with Check.Each. Its
// fingerprint is Fingerprint: the SHA-256 of the JSON array
// [FingerprintVersion, plugin, check, major, subject, part]. It is a pure function of identity. It holds no
// connection id and no incarnation, so a resource that is deleted and recreated at the same address keeps its
// finding, and the fingerprint is the same on every restart and in every process that evaluates the same check. A new
// major version of a check, Check.Major, gives every finding of it a new fingerprint.
//
// The subject is an opaque key that the code which observes the object supplies. A type that declares a strong
// environment has a durable identity, and its key is DurableSubjectKey: the DurableAddress without the host-issued
// authority, under the strong fingerprints of the environment. The authority changes when the host retires it, at
// every connection stop, connection start, endpoint or credential edit and restart, and every connection has its own,
// so a key that holds it cannot give a stable fingerprint. Two connections that declare the same strong environment
// share a key and so share findings, and the key survives a restart. Connections that declare different strong sets of
// one cluster, such as an administrator and a reader of one namespace, have different keys and separate findings,
// because resourcev2.SameEnvironment is not transitive and a key cannot join what no declaration shares.
//
// A type that declares no strong environment has no durable identity and must not be given one: its subjects use
// resourcev2.AddressKey, the key that holds the authority. Its findings are connection-local, and a consumer that
// exports or persists by fingerprint must know that they are not stable. The two forms of key cannot collide, because
// their first elements, DurableSubjectKeyVersion and resourcev2.AddressKeyVersion, differ.
//
// The fingerprint and the durable subject key are a contract. Findings, suppressions and exports outlive a process
// and a release, so a change to what either one hashes or encodes is a new version tag, FingerprintVersion or
// DurableSubjectKeyVersion, and never a change in place. A golden file pins the exact bytes of both.
//
// # Growth
//
// The package grows in phases. This one holds what an engine runs or stores. A later phase adds, in place, the rest
// of a pack: the binding kinds, fixes, causes and duplicates, the tests of a check, the validation of a whole pack, its
// compilation and the harness that runs a pack against fixtures.
package check
