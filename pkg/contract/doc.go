// Package contract is the one table of the wire versions of the SDK.
//
// A surface is a contract between a host and a plugin that carries a major version: the process handshake, a gRPC
// service, a header, a frame, a file format. The table below names each one by an id (owner/name@major) and holds its
// major as a constant. A package that puts a version on a wire reads the constant here, so the number is written once
// and a change to it is a change to this package.
//
// The index (index.json, embedded, see EmbeddedIndex) lists every surface of the table with its revision and the
// items it provides, and snapshots/ holds one file for each surface. Both are generated from the table and the code,
// never typed: `go test ./internal/contractgen -update` writes them, and the same test fails when a committed file
// differs from a fresh generation. An item keeps the revision that introduced it, a regeneration that adds items
// moves the revision of its surface by one, and an item never leaves a surface of the same major. A snapshot holds
// every item, the field numbers, labels and types of the protos and the properties of the JSON types among them; the
// index holds the structure (see IsDetail), so it stays under MaxIndexBytes, and a snapshot may be larger, up to
// MaxSnapshotBytes. The working tree cannot say that about itself (a snapshot file deleted before -update starts its
// history again, and two branches that each add an item take the same revision), so `go test ./internal/contractgen
// -run TestCommittedSnapshotsAgainstTheBaseline -against origin/main -against-required` compares the snapshots with the
// ones the ref holds. When two parallel additions have merged at one revision, that check names the surface on the next
// change, or on the base with `-against HEAD^`; the fix is to rebase and run -update, which moves the surface on.
//
// Compare answers whether this build is compatible with that one, from two indexes, two index documents or two folders
// of snapshots: per surface compatible, newer, older, incompatible with the item named, or unreadable, and for the two
// builds one verdict. An index holds the structure of a surface, so it carries a digest of the whole item set: two
// builds at one revision with different detail are incompatible, and where a side has no digest (and no snapshot file)
// the verdict is partial, never compatible. What it reads is untrusted, so it is read through the strict reader and
// the size cap, with every required member present and none null, checked before it is compared, and never echoed;
// a folder on disk is read with CompareDirectories, as regular files inside its root, to a bound of MaxFolderBytes.
//
// The build version in an index is not compared. Change control, which compares this tree with its last release, is
// TestContractChanges in internal/contractgen: no item leaves a major, no required property is added to an object a
// plugin writes, and a major that ends needs a heading in docs/plugins/MIGRATING.md and no shim in the code.
//
// A plugin's facts are written by MarshalFacts, as the file FactsFile of its archive, and a UI build's own facts
// (omniview.ui-facts/v1) are read by ParseUIFacts. FactsMismatch, CapabilityMismatch, DataFileInvalid and NoHost are
// the findings of the stages that read an archive.
//
// Check is tier 1 of the compatibility checker: a plugin's facts (contract.json, read by ParseFacts) against an index
// (the SDK's, from SDKIndex, parsed once per process, or a host's), giving a VerifyReport of omniview.verify-report/v1.
// An entry of uses says what the plugin requires of one surface: the items without which it does not work as built,
// and Required, the highest revision that brought one of them. A feature that is announced before it is stated (a
// trait that the index marks negotiated) is not listed, whatever the plugin states of it: a build without it serves the
// plugin, which loses the feature and nothing else, and a build that was released before the feature was made can learn
// that only from this file.
//
// It reads nothing but its arguments, so a host calls it on every plugin load. Per surface the plugin uses:
//
//	K001  no surface of that name in the index           error
//	K002  the surface at other majors only               error
//	K003  the plugin needs a revision above the index's  error; warning if every item it lists is negotiated and absent
//	K004  an item the plugin lists is not in the index   error; warning for a trait that the index marks negotiated
//	K007  no facts                                       information, verdict unverified, never a refusal
//
// The direction of a surface does not change a verdict, only the hint: a build that is older than the plugin can
// neither serve what the plugin uses nor read what it writes, and a build that is newer is compatible, since additions
// never break. A trait that the index marks (an item negotiated:trait:<name>, written by the generator from the code
// that knows) is the exception, because a host announces it and a plugin states it only in answer, so the plugin
// loses the feature and loads; a capability is never marked, and the prefix of a key decides nothing. A detail item
// is looked up in the snapshot of the build that the row describes (the embedded one or a host's folder given to
// CheckWithFolder or CheckDocumentWithFolder, or a directory given to CheckWithSnapshots, which looks in the directory
// only); without one it is unverifiable, a finding of its own, never a pass. A plugin built before facts existed
// (Kubernetes and AWS today) has no document, which is K007 and unverified: not the same as incompatible. A file that
// is there and cannot be read, empty included, fails the verdict and leaves the fit unknown; an index
// that cannot be believed is the
// checker's failure, a warning with the verdict unverified. Nothing that could not be read is a pass.
// ManifestFindings adds K009 for what the manifest loader refused. A host acts on VerifyReport.Fit (Fit.Refuses); the
// verdict, and VerifyReport.Refused, are what an author's tools act on.
//
// The Fit is of the surfaces alone. It does not know that the facts are of another plugin, another version or another
// manifest than the archive's (K005, which only the verdict of a report that holds it shows): a host that reads an
// archive must find that out first, and takes such facts as unknown without reading the Fit.
//
// The package imports only the standard library, so every package of the SDK can import it, and a tool that checks a
// plugin against a host can import it without carrying gRPC. What reads the code and the table together, to say that
// they agree, is in the tests of this package.
//
// # Trait names
//
// A trait is a name a host and a plugin negotiate within a surface. A resource feature is camelCase
// (connectionReadiness); a credential transport feature is credential.<name>.v<N> (credential.material.v1), its name in
// lower case with hyphens. The two spellings stay: a trait name is on the wire and a peer refuses, or ignores, one it
// does not know, so renaming one would cost an installed plugin the feature or the provider.
package contract
