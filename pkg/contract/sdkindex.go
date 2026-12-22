package contract

import (
	"sync"
	"sync/atomic"
)

// indexParses counts the parses of the embedded index, for the test that says it is parsed once.
var indexParses atomic.Int64 //nolint:gochecknoglobals // A counter that a test reads.

// sdkIndex parses the embedded index on first use.
var sdkIndex = sync.OnceValues(func() (Index, error) { //nolint:gochecknoglobals // The once of the embedded index.
	indexParses.Add(1)
	return ParseIndex([]byte(embeddedIndex))
})

// SDKIndex is the index of this build of the SDK, parsed from the embedded document once per process, however many
// plugins are checked and from however many goroutines. Callers share the result and must not change it.
func SDKIndex() (Index, error) { return sdkIndex() }
