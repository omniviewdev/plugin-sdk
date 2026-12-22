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
// # Packs
//
// A pack is data that a plugin ships and that nothing trusts. DecodePack is the one reader of a pack file, in YAML or
// in JSON: it bounds the size, the depth and the members of the file before it allocates a value, refuses what could
// hide or expand a member (an alias, an anchor, an explicit tag, a merge key, a key that is not a string), refuses a
// repeated key, a member that no type has, a node of the wrong kind, an integer member that is not written as an
// integer and a second document, and gives a refusal that names a line and a field of the format, and never quotes the
// file. The tag ! with no name is dropped by the YAML parser and changes no value, so it is not refused. A host and a
// test harness both read a pack through it, with the limits MaxPackBytes, MaxChecksPerPack, MaxPackDepth and
// MaxPackChildren.
//
// Besides the facts and the body of its subject, a check reads named inputs, its bindings (Check.Bind). A Binding
// declares one of six kinds: Related, History, Metric, Events, Findings or Detector. The engine that runs the check
// computes the value of each binding, within its limits, and the expressions read it as a variable. The shapes of those
// values are the types in values.go, RelatedNode, HistoryChange, HistoryVersion, MetricValue, EventValue and
// FindingValue, and their JSON names are the names an expression reads.
//
// A check also has fixes (Fix), the links that say which findings it explains (Explain) and which classes mean the same
// problem (Check.SameAs), the controls it maps to, a skill and a docs page, and the fixtures that prove it (Tests):
// one in which it fires, one in which it clears and one in which it cannot tell.
//
// # Validation
//
// Validate checks a set of packs that one owner ships and returns every problem at once, so that an author fixes a pack
// in one pass. It holds every rule that needs no CEL: the identity, the classification and the bounds of each check,
// its params, bindings, fixes and links, and the rules that join the checks of a set, such as unique ids, links of
// cause that form no cycle and findings that are read one level deep. It never parses an expression, reads a file or
// knows the types of a provider.
//
// A check that has a refusal does not hold its id: a later check with the same id is judged on its own, as the host's
// loader leaves a refused check out of what it loads. A pack must have between one and MaxChecksPerPack checks, and
// Validate with no pack at all is valid, which is what a host gives it to unload a plugin.
//
// The issues come in a fixed order, at most MaxIssues of them and a last one that counts the rest, and an Issue never
// holds text that a pack chose: a name that the pack chose shows as *. An Issue with AuthorOnly set is a rule that is
// newer than the member it is about, such as the length of a title. A host that admits the packs of an installed plugin
// ignores those, so that a plugin that was built before the rule is not refused, and the tool that an author runs shows
// them.
//
// SurfaceCheckPack and SurfaceCheckFacts name the surfaces that the packs of a plugin use, and Use is what a set of
// packs asks of one of them.
//
// # Writing a pack
//
// Start from templates/checks, a sample pack with one check for each thing a check can do.
//
//  1. Write. A pack is one YAML file, such as checks/example.yaml. Each check says in when what is wrong, with a
//     title and a message that a person understands.
//  2. Prove. Name fixtures under tests: one in which the check fires, one in which it clears and one in which it
//     cannot tell. A fixture holds the subjects, what they are and what is expected of each.
//  3. Test. One Go test calls checktest.Run with the pack. It validates, compiles and runs the pack with the
//     evaluator that the host runs. Go does not inherit a dependency's replace line, so a plugin that evaluates
//     checks adds the SDK's to its own go.mod, and checktest.Run refuses to run without it:
//     replace cel.dev/cel-go => github.com/omniviewdev/cel-go v0.33.2-0.20261028172556-d7bb038d8c7b
//
// # Growth
//
// The package grows in phases. This one holds what an engine runs or stores, the whole of what a pack can say and the
// rules of a pack that need no CEL. Package check/eval compiles a pack, adding its rules through ValidateWith, and
// package check/checktest runs a pack against its fixtures.
package check
