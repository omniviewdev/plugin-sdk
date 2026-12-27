// Package plugincheck says all that is wrong with the folder of a plugin, in one run, before anyone else sees it: the
// manifest, the versions, the Go code, the UI, the archive and the publishing data. It is what ov plugin check runs.
//
// A stage that cannot run says so and is never a pass. An app is compared with as far as its contract index is at hand;
// what could not be compared is named, and the verdict is then unverified.
package plugincheck

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

// Format is the format name of a report, as schema/contract/check-report/v1.json spells it.
const Format = "omniview.check-report/v1"

// The stages, in the order a report lists them.
const (
	StageManifest = "manifest"
	StageVersions = "versions"
	StageGo       = "go"
	StageUI       = "ui"
	StageArchive  = "archive"
	StageContract = "contract"
	StagePublish  = "publish"
)

// The states of a stage.
const (
	StatePassed = "passed"
	StateFailed = "failed"
	StateNotRun = "not-run"
)

// The rules of this package. Findings of an archive and of an app carry the rules of pkg/contract (K001 to K010).
const (
	RuleManifest        = "manifest.invalid"
	RuleNotExported     = "connections.not-exported"
	RuleEntry           = "entry.missing"
	RuleGoReplace       = "go.replace"
	RuleUIVersions      = "ui.versions"
	RuleUILock          = "ui.lock"
	RuleVersionMismatch = "version.mismatch"
	RuleGoBuild         = "go.build"
	RuleGoVet           = "go.vet"
	RuleGoTest          = "go.test"
	RuleUIType          = "ui.type"
	RuleUITest          = "ui.test"
	RuleUIBuild         = "ui.build"
	RuleNoAdmission     = "ui.no-admission"
	RuleArchive         = "archive.failed"
	RuleChanged         = "archive.changed"
	RuleMissing         = "publish.missing"
	RuleRepository      = "publish.repository"
	RuleReadme          = "publish.readme"
	RuleLicence         = "publish.licence"
	RuleIcon            = "publish.icon"
	RulePlaceholder     = "publish.placeholder"
	RuleNoBackend       = "publish.no-backend"
	RuleTypesNear       = "types.near"
	RuleActionUnknown   = "action.unknown"
	RuleActionParameter = "action.parameter"
	RuleSameLabel       = "offers.same-label"
	RuleNeverRuns       = "check.not-run"
	RuleViewUnnamed     = "views.unnamed"
	RuleViewMinimum     = "views.min-version"
	RuleViewProvider    = "views.provider"
)

// hints says, for every rule of this package and of the K table, what to do about its finding. hintOf knows the rest.
//
//nolint:gochecknoglobals // A table.
var hints = map[string]string{
	RuleManifest:        "Correct plugin.yaml; docs/plugins/layout.md lists its keys.",
	RuleNotExported:     "Ask for what the owner exports, or show \"not shared\" where the plugin would use it.",
	RuleEntry:           "Add the plugin's main package in pkg/, or take the backend capability out of plugin.yaml.",
	RuleGoReplace:       "Put the replace line in go.mod as written here, then run go mod tidy.",
	RuleUIVersions:      "Set the three @omniviewdev packages in ui/package.json to one version, then run pnpm install.",
	RuleUILock:          "Run pnpm install in ui/ and commit ui/pnpm-lock.yaml.",
	RuleVersionMismatch: "Give ui/package.json the version of plugin.yaml, or take the version out of package.json.",
	RuleGoBuild:         "Run go build ./pkg until it is clean.",
	RuleGoVet:           "Run go vet ./... until it is clean.",
	RuleGoTest:          "Run go test ./... until it passes.",
	RuleUIType:          "Run pnpm run typecheck in ui/.",
	RuleUITest:          "Run pnpm test in ui/.",
	RuleUIBuild:         "Run pnpm run build in ui/.",
	RuleNoAdmission: "Add a test that calls admit of @omniviewdev/runtime/ui/testing, as src/entry.test.ts of the " +
		"template does.",
	RuleArchive:         "ov plugin pack stops at the same: correct what it names.",
	RuleChanged:         "Run the check again, without editing while it runs.",
	RuleMissing:         "Add the keys to plugin.yaml.",
	RuleRepository:      "Write the repository as https://github.com/<owner>/<name>.",
	RuleReadme:          "Write a README.md of at most 256 KiB of UTF-8 text: the listing shows it.",
	RuleLicence:         "Add a LICENSE file with the licence you publish under.",
	RuleIcon:            "Add an image to the plugin and name it with icon_url.",
	RulePlaceholder:     "Say what your plugin does in the description of plugin.yaml and in README.md.",
	RuleNoBackend:       "The marketplace takes no plugin without a backend yet: share the archive as a file.",
	RuleTypesNear:       "If both mean the same, write them the same.",
	RuleActionUnknown:   "Name an action that the backend declares.",
	RuleActionParameter: "Fill every parameter that the action requires and that no person types.",
	RuleSameLabel:       "Give each its own label.",
	RuleNeverRuns:       "Ask to enumerate the type under requires.connections, or take the check out.",
	RuleViewUnnamed:     "Name it under views.files, or take it out of views/.",
	RuleViewMinimum: "Write min_ide_version: " + view.FirstRelease +
		", the first release of Omniview that reads view files.",
	RuleViewProvider: "Remove provider for a type of your own plugin.",
	"K001":           "The app has no such part: update the app, or do without the part.",
	"K002":           "The app has another major of this part: build against the app's version of the packages.",
	"K003":           "The plugin needs a newer app than this: say so with min_ide_version, or use an older package.",
	"K004":           "The app lacks this item: update the app, or do without it.",
	"K005":           "Build again and pack again: the facts must be of this build.",
	"K006":           "Declare in plugin.yaml what the binary serves, and nothing more.",
	"K007":           "Build the UI with omniviewBundleV1() and pack with ov plugin pack.",
	"K008":           "Publish the plugin that owns this part first.",
	"K009":           "Correct plugin.yaml.",
	"K010":           "Correct the data file named.",
	"K011":           "Correct the type error named.",
	"K012":           "Correct what the probe names.",
}

// hintOf is what to do about a finding of the rule.
func hintOf(rule string) string {
	switch rule {
	case contract.RuleFactsInvalid:
		return "Pack again with ov plugin pack."
	case contract.RuleIndexInvalid:
		return "The app's contract index in ui/node_modules cannot be read: run pnpm install again."
	case contract.RuleAppTooOld:
		return "Lower min_ide_version if the plugin runs on that app; else it needs a newer one."
	case contract.RuleDetailUnverifiable:
		return "This item could not be compared with the app."
	case contract.RuleTruncated:
		return "Correct what is listed and run the check again."
	}
	return hints[rule]
}

// Report is the result of a check: omniview.check-report/v1.
type Report struct {
	Format   string                 `json:"format"`
	Subject  contract.Plugin        `json:"subject"`
	Verdict  contract.VerifyVerdict `json:"verdict"`
	Stages   []Stage                `json:"stages"`
	Targets  []Target               `json:"targets"`
	Asks     Asks                   `json:"asks"`
	Sizes    []Size                 `json:"sizes"`
	Findings []contract.Finding     `json:"findings"`
	// NotCompared names what the rules of what says nothing could not look at.
	NotCompared []string `json:"notCompared,omitempty"`
}

// Stage is one stage of a check.
type Stage struct {
	Stage  string `json:"stage"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Seconds is how long the stage ran.
	Seconds float64 `json:"seconds,omitempty"`
	// blocked is a stage that was asked for and could not run: a missing program, no network, out of time. absent is
	// one that had nothing to look at, such as the Go stage of a plugin with no Go code.
	blocked, absent bool
}

// Absent is whether the stage had nothing to look at.
func (s Stage) Absent() bool { return s.absent }

// Target is an app build that the plugin was compared with.
type Target struct {
	// App names the package that holds the index of the app build, with its version.
	App string `json:"app"`
	// From says where the index was read.
	From string       `json:"from"`
	Fit  contract.Fit `json:"fit"`
	// NotCompared names what the plugin uses that the index says nothing about.
	NotCompared []string `json:"notCompared"`
}

// Asks is what a person is told that the plugin asks for.
type Asks struct {
	Capabilities []string     `json:"capabilities"`
	Connections  []Connection `json:"connections"`
}

// Connection is one grant of a connection that the plugin borrows from another: a plugin with several grants of one
// owner has an entry for each.
type Connection struct {
	Plugin     string   `json:"plugin"`
	Operations []string `json:"operations"`
	// ResourceTypes is how many types it asks for.
	ResourceTypes int  `json:"resourceTypes"`
	Optional      bool `json:"optional"`
}

// Size is the size of the archive or of the built UI, in bytes.
type Size struct {
	Name     string `json:"name"`
	Packed   int64  `json:"packed"`
	Unpacked int64  `json:"unpacked"`
}

// Errors counts the findings of error severity.
func (r Report) Errors() int { return r.count(contract.SeverityError) }

// Warnings counts the findings of warning severity.
func (r Report) Warnings() int { return r.count(contract.SeverityWarning) }

func (r Report) count(severity contract.Severity) int {
	n := 0
	for _, f := range r.Findings {
		if f.Severity == severity {
			n++
		}
	}
	return n
}

// Incomplete is whether a stage that was asked for could not run, so that nothing can be said of what it looks at.
func (r Report) Incomplete() bool {
	return slices.ContainsFunc(r.Stages, func(s Stage) bool { return s.blocked })
}

const (
	maxFindings = 100
	// A message is cut in its middle: the end of a compiler's sentence often holds what to do.
	maxMessage  = 600
	messageHead = 440
	messageTail = 140
)

// finding is a finding in the shape every reader can show: one path, no control characters, a hint.
func finding(stage, rule string, severity contract.Severity, file string, line int, message string) contract.Finding {
	return contract.Finding{
		Stage: stage, Rule: rule, Severity: severity, File: oneLine(file), Line: line, Message: clean(message),
		Hint: hintOf(rule),
	}
}

// forward takes a finding of the archive's own rules into a stage. A refused data file may say its own fix.
func (c *checker) forward(stage string, severity contract.Severity, f contract.Finding) {
	found := finding(stage, f.Rule, severity, f.File, f.Line, f.Message)
	found.Path = clean(f.Path)
	if f.Rule == "K010" && f.Hint != "" {
		found.Hint = clean(f.Hint)
	}
	c.add(found)
}

// clean is a message that cannot drive a terminal or a CI runner: printable characters and line breaks, no command of
// a workflow, and not without end.
func clean(message string) string {
	message = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || unicode.IsPrint(r):
			return r
		case r == '\t':
			return ' '
		}
		return -1
	}, escapes.ReplaceAllString(message, ""))
	message = defuse(strings.TrimSpace(message))
	if runes := []rune(message); len(runes) > maxMessage {
		message = string(runes[:messageHead]) + " … " + string(runes[len(runes)-messageTail:])
	}
	return message
}

// oneLine is clean for a value that is printed within a line of the report.
func oneLine(value string) string { return strings.ReplaceAll(clean(value), "\n", " ") }

// marker is the start of a command that Azure Pipelines and TeamCity read anywhere in a line, such as "##vso[".
var marker = regexp.MustCompile(`##([A-Za-z0-9_.]*\[)`)

// defuse breaks what a CI runner would read as a command: "::" at the start of a line and "##…[" anywhere.
func defuse(text string) string {
	text = marker.ReplaceAllString(text, "## $1")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimLeft(line, " "), "::"); ok {
			lines[i] = ": :" + rest
		}
	}
	return strings.Join(lines, "\n")
}

// order sorts the findings, errors first, then by stage, file and line, drops what is said twice and keeps the list
// short, with one line that says so.
func order(findings []contract.Finding, flooded bool) []contract.Finding {
	stages := []string{StageManifest, StageVersions, StageGo, StageUI, StageArchive, StageContract, StagePublish}
	ranks := []contract.Severity{contract.SeverityError, contract.SeverityWarning, contract.SeverityInfo}
	sorted := slices.Clone(findings)
	slices.SortStableFunc(sorted, func(a, b contract.Finding) int {
		return cmp.Or(
			cmp.Compare(slices.Index(ranks, a.Severity), slices.Index(ranks, b.Severity)),
			cmp.Compare(slices.Index(stages, a.Stage), slices.Index(stages, b.Stage)),
			cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line),
		)
	})
	seen := map[string]bool{}
	// Never nil: a report with nothing to say holds an empty list.
	kept := make([]contract.Finding, 0, len(sorted))
	for _, f := range sorted {
		key := f.Rule + "\x00" + f.File + "\x00" + strconv.Itoa(f.Line) + "\x00" + f.Path + "\x00" + f.Message
		if !seen[key] {
			seen[key], kept = true, append(kept, f)
		}
	}
	if len(kept) > maxFindings {
		left := strconv.Itoa(len(kept)-maxFindings+1) + " more findings are not listed."
		if flooded {
			left = "At least " + left
		}
		kept = append(kept[:maxFindings-1], finding(kept[maxFindings-1].Stage, contract.RuleTruncated,
			contract.SeverityInfo, "", 0, left))
	}
	return kept
}
