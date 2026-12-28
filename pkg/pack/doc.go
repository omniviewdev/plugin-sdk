// Package pack makes a plugin archive.
//
// Collect says what an archive holds: the manifest, the README and licence files, the files that the manifest
// declares, the docs and steps files that its check packs name, the agent folder, the files that the UI build listed
// and the binary. Members come from those declarations and never from a directory glob; agent/ is the one folder that
// is walked, because its loader refuses what the manifest does not declare. Each data file is read once, validated
// from memory and written from the same bytes. A UI file and a binary are hashed where they are listed and the hash
// is checked as they are written.
//
// Write writes the members as a tar.gz whose bytes depend only on the members: no time, no owner, fixed modes and one
// order, for one Go version. It never replaces a file.
//
// Build packs a plugin from its source, its binaries and its built UI: it computes the facts, writes them as
// contract.json and writes one archive per binary. It runs the Go command to find the SDK module of the source, and the
// binary of this platform in describe mode; Collect and Write run nothing. Nothing is read from the network by the
// package itself.
package pack
