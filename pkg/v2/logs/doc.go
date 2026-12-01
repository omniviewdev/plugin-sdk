// Package logsv2 is the log capability for a set of sources (contract v2).
//
// A plugin describes the resources it can show logs for (LogResource), how to
// list, and watch, the sources of one resource (SourceResolver) and how to open
// one source's stream (SourceKind). A session shows the sources of a resource. The
// SDK keeps the catalog of the session's sources, applies its selection and its limit
// and runs the streams: one goroutine per session, the scheduler, owns the catalog,
// the selection, the state of every source, the resume points and the slots, and is
// the only writer of the session's output.
//
// v1 (package pkg/v1/logs) stays as it is and keeps serving old plugins. A plugin
// registers one of the two; the host asks for v2 first. A v1 message is never decoded
// as a v2 message.
package logsv2
