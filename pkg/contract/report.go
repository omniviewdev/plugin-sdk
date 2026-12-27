package contract

import (
	"slices"
	"strconv"
	"strings"
)

// VerifyFormat is the format name of a verify report, as schema/contract/verify-report/v1.json spells it.
const VerifyFormat = "omniview.verify-report/v1"

// MaxFindings bounds the findings of one report, the notice that says how many were left out included. Errors come
// first, and the verdict is made from all the findings before the bound, so the bound never hides a refusal.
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
	// Path is the place in File as an RFC 6901 pointer, where the rules of the file say one, such as
	// /sections/1/rows/1/label.
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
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
	// Fit is which way the plugin does not fit, as the check of the surfaces found it. A report of another kind, or
	// of an older build, holds none.
	Fit Fit `json:"fit,omitempty"`
	// Reason is the one surface or item that decided a Fit that is not fits or unknown, for a line of text. It is not
	// part of the format.
	Reason string `json:"-"`
}

// Refused is whether the verdict is fail, which is what `ov plugin verify` and `ov plugin pack` go by: there the
// author can fix what is wrong. A host goes by Fit.Refuses, which never refuses for a file it cannot read.
func (r VerifyReport) Refused() bool { return r.Verdict == VerifyFail }

// Add is the report with more findings, from another stage (the manifest's K009, for one). The findings are bounded
// together as one list: errors first, at most MaxFindings with the one notice that counts what was left out (the
// counts of earlier notices added). The verdict follows from the report's own and from the added findings, before the
// bound, so a finding that falls off the end still counts. The report it is called on is not changed.
func (r VerifyReport) Add(findings ...Finding) VerifyReport {
	verdict := r.Verdict
	if verdict == "" {
		verdict = verdictOf(r.Findings)
	}
	r.Verdict = mergeVerdict(verdict, verdictOf(findings))
	all := append(slices.Clone(r.Findings), findings...)
	r.Findings = bound(all)
	return r
}

// unverifying is whether a finding of the rule leaves the plugin not checked, which is not the plugin's fault: facts
// that are absent, an index that cannot be believed, an item that cannot be resolved, and no host to check against.
func unverifying(rule string) bool {
	return rule == "K007" || rule == RuleIndexInvalid || rule == RuleDetailUnverifiable || rule == RuleNoHost
}

// verdictOf is fail when any finding is an error, else unverified when any finding leaves the plugin not checked,
// else pass.
func verdictOf(findings []Finding) VerifyVerdict {
	verdict := VerifyPass
	for _, finding := range findings {
		if finding.Severity == SeverityError {
			return VerifyFail
		}
		if unverifying(finding.Rule) {
			verdict = VerifyUnverified
		}
	}
	return verdict
}

// mergeVerdict is the worse of two verdicts: fail, then unverified, then pass.
func mergeVerdict(a, b VerifyVerdict) VerifyVerdict {
	switch {
	case a == VerifyFail || b == VerifyFail:
		return VerifyFail
	case a == VerifyUnverified || b == VerifyUnverified:
		return VerifyUnverified
	}
	return VerifyPass
}

// truncation is the information finding that says how many findings were left out.
func truncation(n int) Finding {
	notice := stageFinding(RuleTruncated)
	notice.Message = sentence(RuleTruncated, "n", strconv.Itoa(n))
	return notice
}

// noticeCount is the number that a notice of truncation holds.
func noticeCount(notice Finding) int {
	count, err := strconv.Atoi(strings.Fields(notice.Message + " ")[0])
	if err != nil || count < 1 {
		return 1
	}
	return count
}

// bound puts findings within the one bound of a report: the notices of truncation among them are taken out and
// counted, errors come first (the order within errors and within the rest is the order given), at most MaxFindings
// are kept, and when any were left out, the last place is the one notice of how many.
func bound(findings []Finding) []Finding {
	dropped := 0
	ordered := make([]Finding, 0, len(findings))
	var rest []Finding
	for _, finding := range findings {
		switch {
		case finding.Rule == RuleTruncated:
			dropped += noticeCount(finding)
		case finding.Severity == SeverityError:
			ordered = append(ordered, finding)
		default:
			rest = append(rest, finding)
		}
	}
	ordered = append(ordered, rest...)
	if dropped == 0 && len(ordered) <= MaxFindings {
		return ordered
	}
	if len(ordered) > MaxFindings-1 {
		dropped += len(ordered) - (MaxFindings - 1)
		ordered = ordered[:MaxFindings-1]
	}
	return append(ordered, truncation(dropped))
}

// MarshalReport writes a report as the format has it: two-space indentation, no escaped markup, a final newline, and
// a list of findings that is empty written as [] and never null.
func MarshalReport(report VerifyReport) ([]byte, error) {
	if report.Findings == nil {
		report.Findings = []Finding{}
	}
	return marshal(report)
}
