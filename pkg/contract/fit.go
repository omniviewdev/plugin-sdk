package contract

// Fit says which way a plugin does not fit a build, or that it does, or that nothing can be said. It is made from all
// the findings of a check, before they are cut to MaxFindings. A host refuses on the Fit (Refuses) and not on the
// verdict: a facts file that cannot be used has the verdict fail, and the Fit unknown.
type Fit string

// The fits.
const (
	// FitFits: everything the plugin uses is in the build.
	FitFits Fit = "fits"
	// FitTooNew: the build has the parts, one of them in an older form than the plugin needs.
	FitTooNew Fit = "too-new"
	// FitTooOld: the build has the parts, one of them in a newer form that replaced the one the plugin was built for.
	FitTooOld Fit = "too-old"
	// FitMissing: the build lacks a part and nothing says whether it is older or newer, or the parts point both ways.
	FitMissing Fit = "missing"
	// FitUnknown: the plugin was not judged: no facts, facts or an index that cannot be used, an item that cannot be
	// looked up, or nothing wrong but a surface that another plugin owns.
	FitUnknown Fit = "unknown"
)

// Refuses is whether a host is to refuse the plugin: it is too new, too old or misses a part. A plugin that was not
// judged is not refused, nor is a value that this build does not know.
func (f Fit) Refuses() bool { return f == FitTooNew || f == FitTooOld || f == FitMissing }

// Words is what follows the name of a plugin that does not fit, the same wherever it is said. It is empty for a plugin
// that fits and for one that was not judged.
func (f Fit) Words() string {
	switch f {
	case FitTooNew:
		return "needs a newer Omniview"
	case FitTooOld:
		return "is for an older Omniview"
	case FitMissing:
		return "uses something this Omniview does not have"
	case FitFits, FitUnknown:
	}
	return ""
}
