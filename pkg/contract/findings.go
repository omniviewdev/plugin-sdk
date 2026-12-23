package contract

import (
	"io/fs"
	"strings"
)

// The findings of the stages that read an archive. What each takes from a file is checked before it is written, as
// ManifestFindings does it, and anything unfit leaves a fixed sentence.

const (
	stageData = "data"

	maxCapabilityBytes = 64
	maxFieldPathBytes  = 128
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

// DataFileInvalid is K010: a data file of the archive that its validator refused. file is its path in the archive, path
// the field in it, empty for the file as a whole, and message the validator's own sentence. The sentence is written
// only when it is printable ASCII and the path is a field path, because the message of a decoder can quote the file.
func DataFileInvalid(file, path, message string) Finding {
	finding := stageFinding("K010")
	finding.Stage = stageData
	if len(file) > maxPathBytes || !fs.ValidPath(file) || !printableASCII(file, maxPathBytes) {
		finding.Message = "A data file does not match its format."
		return finding
	}
	finding.File = file
	switch {
	case !printableASCII(message, maxSentenceBytes) || path != "" && !validFieldPath(path):
		finding.Message = file + ": the file does not match its format."
	case path == "":
		finding.Message = file + ": " + message
	default:
		finding.Message = sentence("K010", "file", file, "path", path, "message", message)
	}
	return finding
}

// NoHost is the information finding of a check that was given no host: the surfaces were not judged, so the verdict is
// unverified.
func NoHost() Finding { return stageFinding(RuleNoHost) }

// validFieldPath is a path to a member of a document: names, dots and list indexes.
func validFieldPath(path string) bool {
	return path != "" && len(path) <= maxFieldPathBytes && !strings.ContainsFunc(path, func(r rune) bool {
		return !isNameRune(r) && r != '[' && r != ']'
	})
}

func validCapability(name string) bool {
	return name != "" && len(name) <= maxCapabilityBytes &&
		!strings.ContainsFunc(name, func(r rune) bool { return !isNameRune(r) })
}

func isNameRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
}
