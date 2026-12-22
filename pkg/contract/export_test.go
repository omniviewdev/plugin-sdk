package contract

// IndexParses is how many times this process has parsed the embedded index.
func IndexParses() int64 { return indexParses.Load() }
