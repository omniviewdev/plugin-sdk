package contract

import "slices"

// VerifyFormat is the format name of a verify report, as schema/contract/verify-report/v1.json spells it.
const VerifyFormat = "omniview.verify-report/v1"

// MaxFindings bounds the findings of one report. Past it the report says how many were left out. Errors come first, so
// the bound never hides a refusal.
const MaxFindings = 100

// VerifyVerdict is the verdict of a report.
type VerifyVerdict string

// The verdicts. Fail is any finding of error severity. Unverified is a plugin with no facts: it is not checked, which
// is not the same as incompatible, and a host does not refuse it.
const (
	VerifyPass       VerifyVerdict = "pass"
	VerifyFail       VerifyVerdict = "fail"
	VerifyUnverified VerifyVerdict = "unverified"
)

// Finding is one result of a check, in the one shape that every stage of the checker uses.
type Finding struct {
	Stage    string   `json:"stage"`
	Rule     string   `json:"rule"`
	Severity Severity `json:"severity"`
	Surface  string   `json:"surface,omitempty"`
	Item     string   `json:"item,omitempty"`
	File     string   `json:"file,omitempty"`
	Line     int      `json:"line,omitempty"`
	Message  string   `json:"message"`
	Hint     string   `json:"hint,omitempty"`
}

// Target is the build that the plugin was checked against: the build record of the index that was used.
type Target struct {
	Owner   string `json:"owner"`
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
}

// VerifyReport is the result of checking a plugin against a build: omniview.verify-report/v1.
type VerifyReport struct {
	Format   string        `json:"format"`
	Subject  Plugin        `json:"subject"`
	Target   Target        `json:"target"`
	Tier     int           `json:"tier"`
	Verdict  VerifyVerdict `json:"verdict"`
	Findings []Finding     `json:"findings"`
}

// Refused is whether a host is to refuse the plugin: the verdict is fail. An unverified plugin is not refused.
func (r VerifyReport) Refused() bool { return r.Verdict == VerifyFail }

// Add is the report with more findings, from another stage (the manifest's K009, for one), and the verdict that
// follows from all of them. The report it is called on is not changed.
func (r VerifyReport) Add(findings ...Finding) VerifyReport {
	r.Findings = append(slices.Clone(r.Findings), findings...)
	r.Verdict = verdictOf(r.Findings)
	return r
}

// verdictOf is fail when any finding is an error, else unverified when the facts are absent (K007), else pass.
func verdictOf(findings []Finding) VerifyVerdict {
	absent := false
	for _, finding := range findings {
		if finding.Severity == SeverityError {
			return VerifyFail
		}
		absent = absent || finding.Rule == "K007"
	}
	if absent {
		return VerifyUnverified
	}
	return VerifyPass
}

// MarshalReport writes a report as the format has it: two-space indentation, no escaped markup, a final newline, and
// a list of findings that is empty written as [] and never null.
func MarshalReport(report VerifyReport) ([]byte, error) {
	if report.Findings == nil {
		report.Findings = []Finding{}
	}
	return marshal(report)
}
