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
// index holds the structure (see IsDetail), so it stays under MaxIndexBytes. The working tree cannot say that about
// itself (a snapshot file deleted before -update starts its history again, and two branches that
// each add an item take the same revision), so `go test ./internal/contractgen -run
// TestCommittedSnapshotsAgainstTheBaseline -against origin/main -against-required` compares the snapshots with the ones
// the ref holds. When two parallel additions have merged at one revision, that check names the surface on the next
// change, or on the base with `-against HEAD^`; the fix is to rebase and run -update, which moves the surface on.
//
// Compare answers whether this build is compatible with that one, from two indexes, two index documents or two folders
// of snapshots: per surface compatible, newer, older, incompatible with the item named, or unreadable, and for the two
// builds one verdict. An index holds the structure of a surface, so it carries a digest of the whole item set: two
// builds at one revision with different detail are incompatible, and where a side has no digest (and no snapshot file)
// the verdict is partial, never compatible. What it reads is untrusted, so it is read through the strict reader and
// the size cap, with every required member present and none null, checked before it is compared, and never echoed;
// a folder on disk is read with CompareDirectories, as regular files inside its root, to a bound of MaxFolderBytes.
// The build version in an index is not compared. Change control, which compares this tree with its last release, is
// TestContractChanges in internal/contractgen: no item leaves a major, no required property is added to an object a
// plugin writes, and a major that ends needs a heading in docs/plugins/MIGRATING.md and no shim in the code.
//
// The package imports only the standard library, so every package of the SDK can import it, and a tool that checks a
// plugin against a host can import it without carrying gRPC. What reads the code and the table together, to say that
// they agree, is in the tests of this package.
package contract
