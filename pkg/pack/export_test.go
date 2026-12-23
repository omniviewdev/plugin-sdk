package pack

// CheckDataOnly is the rule of the members of a plugin of data only.
var CheckDataOnly = checkDataOnly //nolint:gochecknoglobals // A test's name for it.

// SetLink replaces the hard link that Write makes, and returns what puts it back.
func SetLink(link func(from, to string) error) func() {
	earlier := hardLink
	hardLink = link
	return func() { hardLink = earlier }
}
