package machineclass

// ParseMeminfo exposes parseMeminfo to the external tests.
func ParseMeminfo(content string) (uint64, bool) { return parseMeminfo(content) }

// ParseOSRelease exposes parseOSRelease to the external tests.
func ParseOSRelease(content string) string { return parseOSRelease(content) }
