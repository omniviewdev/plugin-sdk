package contract_test

import (
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

const (
	rpcA       = "rpc:x.S.A:x.In->x.Out"
	rpcB       = "rpc:x.S.B:x.In->x.Out"
	rpcGone    = "rpc:x.S.Gone:x.In->x.Out"
	traitFeat  = "trait:feat"
	traitGone  = "trait:gone"
	hostRow    = "sdk/x@2"
	hostRev    = 3
	someFacts  = "some-plugin"
	someFactsV = "1.2.3"
)

// hostIndex is the index of a host build with one surface of the given direction: revision 3, a structural item from
// revision 0, one from revision 2, and a trait.
func hostIndex(direction string) contract.Index {
	row := surfaceOf(hostRow, hostRev, item(rpcA, 0), item(rpcB, 2), item(traitFeat, 3))
	row.Direction = direction
	return indexOf(row)
}

func factsOf(uses ...contract.Use) contract.Facts {
	return contract.Facts{
		Format: contract.FactsFormat, Plugin: contract.Plugin{ID: someFacts, Version: someFactsV}, Uses: uses,
	}
}

func use(surface string, required int, items ...string) contract.Use {
	if items == nil {
		items = []string{}
	}
	return contract.Use{Surface: surface, Required: required, Items: items}
}

// rulesOf are the findings of a report as "rule severity" strings, in the order the report has them.
func rulesOf(report contract.VerifyReport) []string {
	var out []string
	for _, finding := range report.Findings {
		out = append(out, finding.Rule+" "+string(finding.Severity))
	}
	return out
}

// For each direction of a surface, the same situations give the same verdicts: the major and the surface decide
// first; then a plugin that is newer than the host (a revision or an item the host lacks) is refused, whatever the
// kind of the item: a prefix such as trait: or capability: says nothing of negotiation, only the index does (see
// TestNegotiationIsDataOfTheIndex); a plugin older than the host, or at the same revision, passes. The direction
// changes only the hint.
func TestCheckPerDirectionAndSituation(t *testing.T) {
	type cell struct {
		use      contract.Use
		findings []string
		verdict  contract.VerifyVerdict
		named    string // the item the first finding names
	}
	cells := map[string]cell{
		"the same revision":      {use(hostRow, 3, rpcA, rpcB, traitFeat), nil, contract.VerifyPass, ""},
		"a host that is newer":   {use(hostRow, 0, rpcA), nil, contract.VerifyPass, ""},
		"a plugin that is newer": {use(hostRow, 5, rpcA), []string{"K003 error"}, contract.VerifyFail, ""},
		"a plugin that is newer, a trait": {
			use(hostRow, 5, traitFeat), []string{"K003 error"}, contract.VerifyFail, "",
		},
		"a plugin that is newer, mixed": {
			use(hostRow, 5, traitFeat, rpcA), []string{"K003 error"}, contract.VerifyFail, "",
		},
		"an item the host lacks": {use(hostRow, 0, rpcGone), []string{"K004 error"}, contract.VerifyFail, rpcGone},
		"a trait the host lacks": {use(hostRow, 0, traitGone), []string{"K004 error"}, contract.VerifyFail, traitGone},
		"a capability the host lacks": {
			use(hostRow, 0, "capability:gone"), []string{"K004 error"}, contract.VerifyFail, "capability:gone",
		},
		"an item and a revision the host lack": {
			use(hostRow, 5, rpcGone), []string{"K003 error", "K004 error"}, contract.VerifyFail, "",
		},
		"another major":                    {use("sdk/x@1", 0), []string{"K002 error"}, contract.VerifyFail, ""},
		"a surface the host does not have": {use("sdk/y@1", 0), []string{"K001 error"}, contract.VerifyFail, ""},
	}
	hints := map[string]string{
		contract.Provided: "This Omniview supplies this surface. Update Omniview.",
		contract.Produced: "The plugin writes what this Omniview reads. Update Omniview, or install a plugin built for it.",
		contract.Both:     "The plugin writes what this Omniview reads. Update Omniview, or install a plugin built for it.",
	}
	for _, direction := range []string{contract.Provided, contract.Produced, contract.Both} {
		for name, c := range cells {
			t.Run(direction+"/"+name, func(t *testing.T) {
				report := contract.Check(factsOf(c.use), hostIndex(direction))
				require.Equal(t, c.findings, rulesOf(report))
				require.Equal(t, c.verdict, report.Verdict)
				require.Equal(t, c.verdict == contract.VerifyFail, report.Refused())
				for _, finding := range report.Findings {
					require.Equal(t, c.use.Surface, finding.Surface)
					require.NotEmpty(t, finding.Message)
					if finding.Rule == "K003" || finding.Rule == "K004" {
						require.Equal(t, hints[direction], finding.Hint)
					}
				}
				if c.named != "" {
					require.Equal(t, c.named, report.Findings[0].Item)
				}
			})
		}
	}
}

// The sentences are the plan's, with the surface, the majors and the revisions filled in.
func TestCheckSentences(t *testing.T) {
	index := indexOf(surfaceOf("sdk/logs@1", 1, item(rpcA, 0)), surfaceOf("sdk/logs@2", 1, item(rpcA, 0)),
		surfaceOf("sdk/resource@5", 1, item(rpcA, 0)), surfaceOf("host/kit@0", 0))
	message := func(u contract.Use) string {
		report := contract.Check(factsOf(u), index)
		require.NotEmpty(t, report.Findings)
		return report.Findings[0].Message
	}
	require.Equal(t, "Needs sdk/y@1, which this Omniview version does not have.", message(use("sdk/y@1", 0)))
	require.Equal(t, "Built for sdk/resource@3; this Omniview has sdk/resource@5. See docs/plugins/MIGRATING.md.",
		message(use("sdk/resource@3", 0)))
	require.Equal(t, "Built for sdk/logs@3; this Omniview has sdk/logs@1 and sdk/logs@2. See docs/plugins/MIGRATING.md.",
		message(use("sdk/logs@3", 0)))
	require.Equal(t, "Built for host/kit@1; this Omniview has host/kit@0. See docs/contract/MIGRATING.md.",
		message(use("host/kit@1", 0)))
	require.Equal(t, "Needs sdk/resource@5 revision 4; this Omniview has 1. Update Omniview.",
		message(use("sdk/resource@5", 4, rpcA)))
	require.Equal(t, "Uses "+rpcGone+" from sdk/resource@5, which this Omniview does not provide.",
		message(use("sdk/resource@5", 0, rpcGone)))
}

// Both majors of sdk/logs are there, and a plugin that uses one of them finds it.
func TestCheckFindsOneOfTwoMajors(t *testing.T) {
	index := indexOf(surfaceOf("sdk/logs@1", 1, item(rpcA, 0)), surfaceOf("sdk/logs@2", 1, item(rpcA, 0)))
	for _, id := range []string{"sdk/logs@1", "sdk/logs@2"} {
		report := contract.Check(factsOf(use(id, 1, rpcA)), index)
		require.Equal(t, contract.VerifyPass, report.Verdict, id)
		require.Empty(t, report.Findings)
	}
}

// The target is the build record of the index that was used, and the subject the plugin; a report names the tier.
func TestCheckReportHeader(t *testing.T) {
	index := hostIndex(contract.Both)
	index.Build = contract.Build{Owner: "host", Version: "0.37.0", Commit: "4e7ded5"}
	report := contract.Check(factsOf(use(hostRow, 0, rpcA)), index)
	require.Equal(t, contract.VerifyFormat, report.Format)
	require.Equal(t, 1, report.Tier)
	require.Equal(t, contract.Plugin{ID: someFacts, Version: someFactsV}, report.Subject)
	require.Equal(t, contract.Target{Owner: "host", Version: "0.37.0", Commit: "4e7ded5"}, report.Target)
	require.NotNil(t, report.Findings, "an empty list, never null")
}

// Facts that are absent are not checked, and that is not a refusal: K007 is information, the verdict is unverified,
// and the plugin is loaded. The same holds for plugins built before facts existed, which is what an installed plugin
// is today.
func TestAbsentFactsAreNotARefusal(t *testing.T) {
	for _, plugin := range []contract.Plugin{
		{ID: "kubernetes", Version: "0.21.2"}, {ID: "aws", Version: "0.4.0"}, {ID: "vault", Version: "0.1.0"},
	} {
		for name, report := range map[string]contract.VerifyReport{
			"NoFacts":  contract.Check(contract.NoFacts(plugin), hostIndex(contract.Both)),
			"no bytes": contract.CheckDocument(plugin, nil, hostIndex(contract.Both)),
		} {
			require.Equal(t, contract.VerifyUnverified, report.Verdict, plugin.ID+" "+name)
			require.False(t, report.Refused(), plugin.ID+" "+name)
			require.Equal(t, []string{"K007 info"}, rulesOf(report))
			require.Equal(t, "Not verified for this Omniview version.", report.Findings[0].Message)
			require.Equal(t, plugin, report.Subject)
		}
	}
	// Absent is not "incompatible": the two never share a verdict.
	incompatible := contract.Check(factsOf(use("sdk/y@1", 0)), hostIndex(contract.Both))
	require.NotEqual(t, incompatible.Verdict, contract.Check(contract.NoFacts(contract.Plugin{ID: "a", Version: "1"}),
		hostIndex(contract.Both)).Verdict)
}

// A facts file that is there and cannot be read is not absent: the archive is defective, the report says so with a
// fixed sentence, and the verdict is a refusal.
func TestUnreadableFactsAreARefusal(t *testing.T) {
	plugin := contract.Plugin{ID: "p", Version: "1"}
	for name, document := range map[string][]byte{
		"not json":      []byte("secret-token-123\x1b[31m"),
		"a bad member":  []byte(`{"format":"omniview.plugin-facts/v1","secret-token-123":1}`),
		"a bad id":      marshal(t, edited(t, factsDocument(), "Secret secret-token-123", "plugin", "id")),
		"a bad surface": marshal(t, edited(t, factsDocument(), "Secret secret-token-123", "uses", "0", "surface")),
	} {
		report := contract.CheckDocument(plugin, document, hostIndex(contract.Both))
		require.Equal(t, contract.VerifyFail, report.Verdict, name)
		require.Equal(t, []string{"contract.facts-invalid error"}, rulesOf(report), name)
		require.Equal(t, plugin, report.Subject, name)
		data, err := contract.MarshalReport(report)
		require.NoError(t, err)
		require.NotContains(t, string(data), "secret-token-123", name)
		require.NotContains(t, string(data), "\x1b", name)
	}
	// A subject that is not fit to print is not printed.
	badSubject := contract.Plugin{ID: "secret-token-123\n", Version: "\x1b[31m"}
	hostile := contract.CheckDocument(badSubject, nil, hostIndex(contract.Both))
	require.Equal(t, contract.Plugin{ID: "unknown", Version: "unknown"}, hostile.Subject)
}

// edited is the document with one member set to a text.
func edited(t *testing.T, document map[string]any, value string, path ...string) map[string]any {
	t.Helper()
	return edit(t, document, path, func(parent map[string]any, name string) { parent[name] = value })
}

// An index that fails its own checks cannot be the reference, and that is the checker's failure and not the plugin's:
// every plugin with facts would otherwise be refused for a defect of the build. The report says so with one visible
// finding and the verdict is unverified, as it is for a plugin with no facts; it is never a pass, and never a refusal.
// A defect of the plugin's own facts is still the plugin's, whatever the index is.
func TestAnIndexThatFailsItsChecksIsNotAPluginRefusal(t *testing.T) {
	bad := hostIndex(contract.Both)
	bad.Surfaces[0].Items = []contract.Item{item("has space", 0)}
	report := contract.Check(factsOf(use(hostRow, 0, rpcA)), bad)
	require.Equal(t, []string{"contract.index-invalid warning"}, rulesOf(report))
	require.Equal(t, contract.VerifyUnverified, report.Verdict)
	require.False(t, report.Refused())

	twice := indexOf(surfaceOf(hostRow, hostRev, item(rpcA, 0)), surfaceOf(hostRow, hostRev, item(rpcA, 0)))
	report = contract.Check(factsOf(use(hostRow, 0, rpcA)), twice)
	require.Equal(t, []string{"contract.index-invalid warning"}, rulesOf(report), "a row twice cannot be believed")
	require.False(t, report.Refused())

	header := hostIndex(contract.Both)
	header.Build.Owner = "secret-token-123"
	report = contract.Check(factsOf(use(hostRow, 0, rpcA)), header)
	require.Equal(t, []string{"contract.index-invalid warning"}, rulesOf(report))
	require.Equal(t, contract.VerifyUnverified, report.Verdict)
	require.Equal(t, contract.Target{Owner: "host", Version: "unknown"}, report.Target)
	data, err := contract.MarshalReport(report)
	require.NoError(t, err)
	require.NotContains(t, string(data), "secret-token-123")

	// The facts are judged first: a plugin whose facts cannot be read is refused whatever the index is.
	defective := contract.CheckDocument(contract.Plugin{ID: "p", Version: "1"}, []byte("{"), header)
	require.Equal(t, []string{"contract.facts-invalid error"}, rulesOf(defective))
	require.True(t, defective.Refused())

	// A row that no fact uses is not read, so a defect in it costs nothing here.
	unused := indexOf(surfaceOf(hostRow, hostRev, item(rpcA, 0)), surfaceOf("sdk/z@1", 0, item("has space", 0)))
	require.Equal(t, contract.VerifyPass, contract.Check(factsOf(use(hostRow, 0, rpcA)), unused).Verdict)
}

// The report does not depend on the order of the facts.
func TestCheckIsDeterministic(t *testing.T) {
	index := indexOf(surfaceOf("sdk/a@1", 1, item(rpcA, 0)), surfaceOf("sdk/b@1", 1, item(rpcA, 0)),
		surfaceOf("sdk/c@1", 1, item(rpcA, 0)))
	uses := []contract.Use{
		use("sdk/c@1", 4, rpcA, rpcGone), use("sdk/a@1", 0, rpcGone, rpcB), use("sdk/b@2", 0), use("sdk/d@1", 0),
	}
	want := contract.Check(factsOf(uses...), index)
	rng := rand.New(rand.NewPCG(1, 2))
	for range 20 {
		shuffled := make([]contract.Use, len(uses))
		for i, u := range uses {
			u.Items = append([]string{}, u.Items...)
			rng.Shuffle(len(u.Items), func(a, b int) { u.Items[a], u.Items[b] = u.Items[b], u.Items[a] })
			shuffled[i] = u
		}
		rng.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
		require.Equal(t, want, contract.Check(factsOf(shuffled...), index))
	}
}

// Findings are bounded, and the bound never hides a refusal: a plugin that uses many items the host lacks gets at
// most MaxFindings findings and one that says more were left out, errors first, and the verdict is still fail.
func TestCheckBoundsItsFindings(t *testing.T) {
	items := make([]string, 0, contract.MaxFactItems)
	for i := range 4000 {
		items = append(items, "rpc:x.S.M"+strconv.Itoa(i)+":x.In->x.Out") // errors
	}
	report := contract.Check(factsOf(use(hostRow, 0, items...)), hostIndex(contract.Both))
	require.Equal(t, contract.VerifyFail, report.Verdict)
	require.Len(t, report.Findings, contract.MaxFindings, "one cap for all of it, the notice included")
	last := report.Findings[len(report.Findings)-1]
	require.Equal(t, "contract.findings-truncated", last.Rule)
	require.Equal(t, contract.SeverityInfo, last.Severity)
	require.Equal(t, "3901 more findings were left out.", last.Message)
	for _, finding := range report.Findings[:contract.MaxFindings-1] {
		require.Equal(t, contract.SeverityError, finding.Severity, "errors come first")
	}

	// Errors come before warnings whatever the order of the keys: trait:actionAccess is negotiated against an older
	// host and sorts before trait:connections, which is not.
	older := indexOf(surfaceOf("sdk/resource@5", 0), surfaceOf("sdk/capabilities@1", 0))
	mixed := contract.Check(factsOf(use("sdk/resource@5", 0, "trait:actionAccess", "trait:connections")), older)
	require.Equal(t, []string{"K004 error", "K004 warning"}, rulesOf(mixed))
}

// Add keeps the same bound: one cap over what the report had and what is added, the notice included, errors first,
// the counts of what was left out added together, and a verdict that is over all of it. A manifest refusal added to
// a report that already holds the most warnings it can is not lost behind them.
func TestAddKeepsOneBoundAndErrorsFirst(t *testing.T) {
	warn := func(n int) []contract.Finding {
		out := make([]contract.Finding, n)
		for i := range out {
			out[i] = contract.Finding{
				Stage: "x", Rule: "x.warn", Severity: contract.SeverityWarning, Message: "w" + strconv.Itoa(i),
			}
		}
		return out
	}
	base := contract.Check(factsOf(use(hostRow, 0, rpcA)), hostIndex(contract.Both)).Add(warn(150)...)
	require.Len(t, base.Findings, contract.MaxFindings)
	require.Equal(t, contract.VerifyPass, base.Verdict)
	require.Equal(t, "51 more findings were left out.", base.Findings[len(base.Findings)-1].Message)

	manifest := contract.ManifestFindings([]contract.ManifestProblem{{Key: "theme", Line: 3, Sentence: "gone"}})
	refused := base.Add(manifest...)
	require.Len(t, refused.Findings, contract.MaxFindings)
	require.Equal(t, "K009", refused.Findings[0].Rule, "an error is not behind the warnings")
	require.Equal(t, contract.VerifyFail, refused.Verdict)
	notices := 0
	for _, finding := range refused.Findings {
		if finding.Rule == contract.RuleTruncated {
			notices++
			require.Equal(t, "52 more findings were left out.", finding.Message)
		}
	}
	require.Equal(t, 1, notices, "one notice, with the counts added")

	// A verdict over all of it: what is left out still counts. An unverifying finding that falls off the end keeps the
	// verdict unverified.
	unverified := contract.Check(contract.NoFacts(contract.Plugin{ID: "p", Version: "1"}), hostIndex(contract.Both))
	crowded := unverified.Add(warn(300)...)
	require.Equal(t, contract.VerifyUnverified, crowded.Verdict)
	require.Equal(t, contract.VerifyUnverified, crowded.Add(warn(5)...).Verdict)
	require.LessOrEqual(t, len(crowded.Add(warn(500)...).Findings), contract.MaxFindings)
}

// What a report says of the plugin's input is escaped: an item with characters that are not printable ASCII is shown
// quoted and escaped, never raw, and the same item stays in its field.
func TestCheckEscapesWhatItShows(t *testing.T) {
	key := "rpc:x.S.\u00e9\u00fc"
	report := contract.Check(factsOf(use(hostRow, 0, key)), hostIndex(contract.Both))
	require.Equal(t, []string{"K004 error"}, rulesOf(report))
	require.Equal(t, key, report.Findings[0].Item)
	require.NotContains(t, report.Findings[0].Message, "\u00e9")
	require.Contains(t, report.Findings[0].Message, `"rpc:x.S.\u00e9\u00fc"`)

	long := "rpc:" + strings.Repeat("a", 400)
	report = contract.Check(factsOf(use(hostRow, 0, long)), hostIndex(contract.Both))
	require.LessOrEqual(t, len(report.Findings[0].Message), 400)
}

// Add joins findings from another stage to a report, and the verdict follows the findings: an error refuses, and
// unverified stays only while there is none.
func TestReportAddRecomputesTheVerdict(t *testing.T) {
	absent := contract.Check(contract.NoFacts(contract.Plugin{ID: "a", Version: "1"}), hostIndex(contract.Both))
	warning := contract.Finding{Stage: "x", Rule: "x.y", Severity: contract.SeverityWarning, Message: "w"}
	failure := contract.Finding{Stage: "x", Rule: "x.z", Severity: contract.SeverityError, Message: "e"}
	require.Equal(t, contract.VerifyUnverified, absent.Add(warning).Verdict)
	require.Equal(t, contract.VerifyFail, absent.Add(failure).Verdict)
	passing := contract.Check(factsOf(use(hostRow, 0, rpcA)), hostIndex(contract.Both))
	require.Equal(t, contract.VerifyPass, passing.Add(warning).Verdict)
	require.Equal(t, contract.VerifyFail, passing.Add(warning, failure).Verdict)
	require.Empty(t, passing.Findings, "Add does not change the report it is called on")
}
