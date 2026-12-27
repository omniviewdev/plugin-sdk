package contract

import (
	"strconv"
	"strings"
)

// Severity is on the one scale of the verify report.
type Severity string

// The severities of a finding. An error refuses; a warning and information never do.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// Rule ids that are not rows of the K table: what Check says when it cannot read what it was given, and when it left
// findings out. They share the namespace of the dotted ids of the other stages.
const (
	RuleFactsInvalid       = "contract.facts-invalid"
	RuleIndexInvalid       = "contract.index-invalid"
	RuleDetailUnverifiable = "contract.detail-unverifiable"
	RuleTruncated          = "contract.findings-truncated"
	RuleNoHost             = "contract.no-host"
	// RuleAppTooOld is an app that is older than the plugin's min_ide_version.
	RuleAppTooOld = "app.too-old"
)

// Rule is one rule of the checker: an id, a name, a severity and the one sentence that the host, the CLI and the
// registry print. A sentence names what it fills in with {braces}.
type Rule struct {
	ID       string
	Name     string
	Severity Severity
	Sentence string
	// Emitted is whether this package emits the rule. The rows of later phases exist so that their wording has one
	// home, and nothing emits them yet.
	Emitted bool
}

// The rows are in the order of the plan.
var rules = []Rule{ //nolint:gochecknoglobals // The one table of the rules.
	{"K001", "surface-missing", SeverityError, "Needs {surface}, which this Omniview version does not have.", true},
	{"K002", "major-mismatch", SeverityError, "Built for {surface}; this Omniview has {host}. See {migrating}.", true},
	{"K003", "revision-too-old", SeverityError,
		"Needs {surface} revision {n}; this Omniview has {m}. Update Omniview.", true},
	{"K004", "item-missing", SeverityError, "Uses {item} from {surface}, which this Omniview does not provide.", true},
	{"K005", "facts-mismatch", SeverityError, "The plugin's files do not match its build record.", true},
	{"K006", "capability-mismatch", SeverityError, "Declares {capability} but does not serve it, or the reverse.", true},
	{"K007", "facts-absent", SeverityInfo, "Not verified for this Omniview version.", true},
	{"K008", "owner-waiting", SeverityError, "Waiting for {owner} {surface}.", false},
	{"K009", "manifest-invalid", SeverityError, "{path}: {message}", true},
	{"K010", "data-file-invalid", SeverityError, "{file}: {path}: {message}", true},
	{"K011", "type-error", SeverityError, "{file}: {diagnostic}", false},
	{"K012", "probe-failed", SeverityError, "Probe {probe} failed: {diff}", false},
}

var stageRules = []Rule{ //nolint:gochecknoglobals // The rows that are not of the K table.
	{RuleFactsInvalid, "facts-invalid", SeverityError,
		"The plugin's contract file cannot be read, or is not of the plugin facts format.", true},
	{RuleIndexInvalid, "index-invalid", SeverityWarning,
		"This Omniview's contract index cannot be read, so the plugin was not checked.", true},
	{RuleDetailUnverifiable, "detail-unverifiable", SeverityInfo,
		"{count} of {surface} cannot be checked: this index holds no detail and no snapshot stands in for it.", true},
	{RuleTruncated, "findings-truncated", SeverityInfo, "{n} more findings were left out.", true},
	{RuleNoHost, "no-host", SeverityInfo, "No host was given, so the surfaces were not checked.", true},
	{RuleAppTooOld, "app-too-old", SeverityError,
		"The app compares itself as {app} and plugin.yaml asks for {asked}, so it would refuse the plugin.", true},
}

// Rules are the rows of the K table, K001 to K012, in order. The caller must not change the result.
func Rules() []Rule { return append([]Rule(nil), rules...) }

// LookupRule is the row of a rule id: a K row, or one of the ids that Check adds.
func LookupRule(id string) (Rule, bool) {
	for _, table := range [][]Rule{rules, stageRules} {
		for _, rule := range table {
			if rule.ID == id {
				return rule, true
			}
		}
	}
	return Rule{}, false
}

// sentence is the sentence of a rule with each {name} replaced by the text that follows it in pairs.
func sentence(id string, pairs ...string) string {
	rule, _ := LookupRule(id)
	args := make([]string, len(pairs))
	for i, text := range pairs {
		args[i] = text
		if i%2 == 0 {
			args[i] = "{" + text + "}"
		}
	}
	return strings.NewReplacer(args...).Replace(rule.Sentence)
}

// maxShown bounds what is written of a name that came from a document.
const maxShown = 128

// shown is text as a message writes it: cut at maxShown bytes, and, unless it is printable ASCII, in quotes with every
// other character escaped, so nothing that a document holds can move a cursor, end a line or hide text.
func shown(text string) string {
	text = clip(text, maxShown)
	for i := range len(text) {
		if text[i] < ' ' || text[i] > '~' || text[i] == '"' || text[i] == '\\' {
			return strconv.QuoteToASCII(text)
		}
	}
	return text
}
