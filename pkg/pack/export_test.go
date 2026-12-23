package pack

// SetLink replaces the hard link that Write makes, and returns what puts it back.
func SetLink(link func(from, to string) error) func() {
	earlier := hardLink
	hardLink = link
	return func() { hardLink = earlier }
}
