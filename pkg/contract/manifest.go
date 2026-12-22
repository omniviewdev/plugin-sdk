package contract

import (
	"errors"
	"strconv"
)

// ManifestProblem is what a manifest check found, in the words of the loader: the top-level key that it refused, if it
// refused one, the line, and the loader's own sentence for it. K009 reports it. The contract package does not read
// manifests, so the loader hands the problem over (pkg/config.ContractProblem).
type ManifestProblem struct {
	Key      string
	Line     int
	Sentence string
}

// retiredKey is what an error of the manifest loader has when it refused a retired key (config.RetiredKeyError). The
// contract package does not import the loader, so it reads the error through this method.
type retiredKey interface {
	RetiredKey() (key string, line int, sentence string)
}

// ManifestProblemOf is the problem of an error that the manifest loader returned: the key, line and sentence of a
// retired key; for any other error an empty problem, which K009 reports with a fixed sentence, because the message
// of the loader can quote the manifest.
func ManifestProblemOf(err error) ManifestProblem {
	var retired retiredKey
	if errors.As(err, &retired) {
		key, line, sentence := retired.RetiredKey()
		return ManifestProblem{Key: key, Line: line, Sentence: sentence}
	}
	return ManifestProblem{}
}

const (
	manifestFile     = "plugin.yaml"
	maxManifestKey   = 64
	maxSentenceBytes = 200
	genericManifest  = "plugin.yaml does not match the manifest schema."
)

// ManifestFindings are the K009 findings of manifest problems. The sentence of a problem is written only when the
// problem names a key that is fit to be written and a sentence that is printable ASCII; anything else is a fixed
// sentence, because the message of a schema failure can quote the manifest. At most MaxFindings come back, the last
// being the information finding that says how many were left out.
func ManifestFindings(problems []ManifestProblem) []Finding {
	if len(problems) == 0 {
		return nil
	}
	shownProblems := problems
	if len(problems) > MaxFindings {
		shownProblems = problems[:MaxFindings-1]
	}
	findings := make([]Finding, 0, len(shownProblems)+1)
	for _, problem := range shownProblems {
		finding := Finding{
			Stage: "manifest", Rule: "K009", Severity: SeverityError, File: manifestFile, Message: genericManifest,
		}
		if validManifestKey(problem.Key) && printableASCII(problem.Sentence, maxSentenceBytes) {
			finding.Message = manifestFile + ": " + problem.Key + ": " + problem.Sentence
			if problem.Line > 0 {
				finding.Line = problem.Line
			}
		}
		findings = append(findings, finding)
	}
	if left := len(problems) - len(shownProblems); left > 0 {
		truncated := stageFinding(RuleTruncated)
		truncated.Message = sentence(RuleTruncated, "n", strconv.Itoa(left))
		findings = append(findings, truncated)
	}
	return findings
}

// validManifestKey is a top-level key of a manifest as the loader's table spells one: lower-case letters, digits and
// underscores, starting with a letter.
func validManifestKey(key string) bool {
	if key == "" || len(key) > maxManifestKey || key[0] < 'a' || key[0] > 'z' {
		return false
	}
	for i := range len(key) {
		c := key[i]
		if (c < 'a' || c > 'z') && !isDigit(c) && c != '_' {
			return false
		}
	}
	return true
}
