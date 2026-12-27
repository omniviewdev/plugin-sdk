package contract

import (
	"errors"
	"io/fs"
	"strings"
)

// The findings of the stages that read an archive. What each takes from a file is checked before it is written, as
// ManifestFindings does it, and anything unfit leaves a fixed sentence.

const (
	stageData = "data"

	maxCapabilityBytes = 64
	maxFieldPathBytes  = 128
	// maxPointerBytes is the most bytes of the pointer of a finding.
	maxPointerBytes = 256
)

// FactsMismatch is K005: the archive disagrees with its contract.json. field names the member of the facts that does,
// as built.sdk or plugin.version spell it.
func FactsMismatch(field string) Finding {
	finding := stageFinding("K005")
	finding.File = FactsFile
	if validFieldPath(field) {
		finding.Hint = field + " disagrees with the archive."
	}
	return finding
}

// AppTooOld is app.too-old: asked is the plugin's min_ide_version and comparesAs the release that the app compares
// itself as. Both are releases, such as 0.37.0.
func AppTooOld(asked, comparesAs string) Finding {
	finding := stageFinding(RuleAppTooOld)
	finding.File = manifestFile
	finding.Message = sentence(RuleAppTooOld, "app", comparesAs, "asked", asked)
	return finding
}

// CapabilityMismatch is K006: a capability that the manifest declares and the binary does not serve, or the reverse.
func CapabilityMismatch(capability string) Finding {
	finding := stageFinding("K006")
	finding.File = manifestFile
	name := "a capability"
	if validCapability(capability) {
		name, finding.Item = capability, "capability:"+capability
	}
	finding.Message = sentence("K006", "capability", name)
	return finding
}

// pointed is what a value-free problem has in addition where it names its place by an RFC 6901 pointer and says what
// to write there: view.Issue does.
type pointed interface {
	// Place returns the pointer, or "", and the fix, or "".
	Place() (string, string)
}

// valueFree is what a problem of a validator has when it declares that its path and sentence hold nothing that the
// file chose: check.Issue, the refusals of check.DecodePack and agent.Finding do.
type valueFree interface {
	// ValueFreeProblem returns the path of the field, the line or zero, and the sentence.
	ValueFreeProblem() (string, int, string)
}

func valueFreeOf(problem any) (valueFree, bool) {
	if declared, ok := problem.(valueFree); ok {
		return declared, true
	}
	var declared valueFree
	if err, ok := problem.(error); ok && errors.As(err, &declared) {
		return declared, true
	}
	return nil, false
}

// DataFileInvalid is K010: a data file of the archive that its validator refused. file is its path in the archive and
// problem what the validator returned, an error or an issue. Its sentence is written only when its type declares it
// value-free (see valueFree), because the message of any other error can quote the file.
func DataFileInvalid(file string, problem any) Finding {
	finding := stageFinding("K010")
	finding.Stage = stageData
	if len(file) > maxPathBytes || !fs.ValidPath(file) || !printableASCII(file, maxPathBytes) {
		finding.Message = "A data file does not match its format."
		return finding
	}
	finding.File = file
	name := shown(file)
	finding.Message = name + ": the file does not match its format."
	declared, ok := valueFreeOf(problem)
	if !ok {
		return finding
	}
	path, line, message := declared.ValueFreeProblem()
	if !printableASCII(message, maxSentenceBytes) || path != "" && !validFieldPath(path) {
		return finding
	}
	finding.Line = max(line, 0)
	if at, placed := declared.(pointed); placed {
		pointer, fix := at.Place()
		if strings.HasPrefix(pointer, "/") && printableASCII(pointer, maxPointerBytes) {
			finding.Path, path = pointer, pointer
		}
		if printableASCII(fix, maxSentenceBytes) {
			finding.Hint = fix
		}
	}
	if path == "" {
		finding.Message = name + ": " + message
	} else {
		finding.Message = sentence("K010", "file", name, "path", path, "message", message)
	}
	return finding
}

// NameNotPortable is K010 for a name of the archive that not every disk holds, an error where the plugin cannot be
// installed with it.
func NameNotPortable(file string, severity Severity) Finding {
	finding := stageFinding("K010")
	finding.Stage, finding.Severity = stageData, severity
	finding.Message = "The archive has a name that not every disk holds."
	if len(file) <= maxPathBytes && printableASCII(file, maxPathBytes) {
		finding.File = file
	}
	return finding
}

// IndexInvalid is the finding of a check whose index could not be believed: nothing was judged, so the verdict is
// unverified.
func IndexInvalid() Finding { return stageFinding(RuleIndexInvalid) }

// NoHost is the information finding of a check that was given no host: the surfaces were not judged, so the verdict is
// unverified.
func NoHost() Finding { return stageFinding(RuleNoHost) }

// validFieldPath is a path to a member of a document: names, dots and list indexes.
func validFieldPath(path string) bool {
	return path != "" && len(path) <= maxFieldPathBytes && !strings.ContainsFunc(path, func(r rune) bool {
		return !isNameRune(r) && r != '[' && r != ']' && r != '*'
	})
}

func validCapability(name string) bool {
	return name != "" && len(name) <= maxCapabilityBytes &&
		!strings.ContainsFunc(name, func(r rune) bool { return !isNameRune(r) })
}

func isNameRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
}
