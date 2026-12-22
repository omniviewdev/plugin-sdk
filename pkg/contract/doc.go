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
// moves the revision of its surface by one, and an item never leaves a surface of the same major.
//
// The package imports only the standard library, so every package of the SDK can import it, and a tool that checks a
// plugin against a host can import it without carrying gRPC. What reads the code and the table together, to say that
// they agree, is in the tests of this package.
package contract
