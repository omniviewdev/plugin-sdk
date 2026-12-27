package contract_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// row is a surface of a build at a revision, with the items it has.
func row(id string, revision int, items ...string) contract.Snapshot {
	slices.Sort(items)
	list := make([]contract.Item, len(items))
	for i, key := range items {
		list[i] = contract.Item{Key: key}
	}
	return contract.Snapshot{
		ID: id, Native: "n", Revision: revision, Kind: []string{"ts"}, Direction: contract.Provided, Items: list,
	}
}

func need(surface string, required int, items ...string) contract.Use {
	slices.Sort(items)
	return contract.Use{Surface: surface, Required: required, Items: append([]string{}, items...)}
}

func fitFacts(uses ...contract.Use) contract.Facts {
	return contract.Facts{
		Format: contract.FactsFormat, Plugin: contract.Plugin{ID: "acme", Version: "1.0.0"},
		ManifestDigest: "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Uses:           uses, Offers: []contract.Offer{}, Binaries: []contract.Binary{},
	}
}

func build(rows ...contract.Snapshot) contract.Index {
	return contract.Index{
		Format: contract.IndexFormat, Build: contract.Build{Owner: "host", Version: "0.37.0"}, Surfaces: rows,
	}
}

func TestFitSaysWhichWay(t *testing.T) {
	app := build(row("host/kit@2", 17, "export:A"), row("host/lib@1", 0), row("host/lib@3", 0))
	var (
		higher   = need("host/kit@2", 19)
		newName  = need("host/kit@2", 19, "export:B")
		gone     = need("host/kit@2", 0, "export:B")
		above    = need("host/lib@4", 0)
		below    = need("host/lib@0", 0)
		between  = need("host/lib@2", 0)
		absent   = need("host/none@0", 0)
		offers   = need("host/kit@2", 17, "export:A")
		tooNew   = contract.FitTooNew
		tooOld   = contract.FitTooOld
		missing  = contract.FitMissing
		newerKit = "host/kit@2 needs 19, has 17"
	)
	for name, c := range map[string]struct {
		uses   []contract.Use
		fit    contract.Fit
		reason string
	}{
		"everything is here":          {[]contract.Use{offers}, contract.FitFits, ""},
		"a higher revision":           {[]contract.Use{higher}, tooNew, newerKit},
		"a new name in a newer form":  {[]contract.Use{newName}, tooNew, newerKit},
		"a later major":               {[]contract.Use{above}, tooNew, "host/lib@4, has host/lib@1 and host/lib@3"},
		"an earlier major":            {[]contract.Use{below}, tooOld, "host/lib@0, has host/lib@1 and host/lib@3"},
		"a major in a gap":            {[]contract.Use{between}, missing, "host/lib@2, has host/lib@1 and host/lib@3"},
		"no such surface":             {[]contract.Use{absent}, missing, "host/none@0 is not here"},
		"a name gone at our revision": {[]contract.Use{gone}, missing, "export:B is not in host/kit@2"},
		"too new and silent":          {[]contract.Use{higher, absent}, tooNew, newerKit},
		"silent and too new":          {[]contract.Use{absent, need("host/z@9", 0), higher}, tooNew, newerKit},
		"too old and silent":          {[]contract.Use{below, absent}, tooOld, "host/lib@0, has host/lib@1 and host/lib@3"},
		"both ways":                   {[]contract.Use{higher, below}, missing, ""},
		"two silent":                  {[]contract.Use{gone, absent}, missing, ""},
	} {
		t.Run(name, func(t *testing.T) {
			report := contract.Check(fitFacts(c.uses...), app)
			require.Equal(t, c.fit, report.Fit)
			require.Equal(t, c.fit != contract.FitFits, report.Fit.Refuses())
			if c.reason != "" {
				require.Equal(t, c.reason, report.Reason)
			}
		})
	}
}

// The verdict on the way is of all the findings, not of the hundred that a report keeps: the one surface that decides
// sorts after a hundred and one that say nothing.
func TestFitIsMadeBeforeTheFindingsAreCut(t *testing.T) {
	uses := []contract.Use{}
	for i := range 101 {
		uses = append(uses, need(fmt.Sprintf("host/a%03d@0", i), 0))
	}
	report := contract.Check(fitFacts(append(uses, need("host/kit@0", 19))...), build(row("host/kit@0", 17)))
	require.Len(t, report.Findings, contract.MaxFindings)
	require.False(t, slices.ContainsFunc(report.Findings, func(f contract.Finding) bool { return f.Rule == "K003" }))
	require.Equal(t, contract.FitTooNew, report.Fit)
}

// negotiated:additions on a row of the index: the build leaves out what it does not know of that surface.
func TestAMarkedSurfaceTakesLaterAdditions(t *testing.T) {
	const marker = "negotiated:additions"
	later := fitFacts(need("host/extension-manifest@2", 9, "key:later"))
	report := contract.Check(later, build(row("host/extension-manifest@2", 4, "key:id", marker)))
	require.Equal(t, contract.VerifyPass, report.Verdict, report.Findings)
	require.Equal(t, contract.FitFits, report.Fit)
	require.Len(t, report.Findings, 2)
	for _, finding := range report.Findings {
		require.Equal(t, contract.SeverityWarning, finding.Severity, finding.Rule)
	}

	unmarked := contract.Check(later, build(row("host/extension-manifest@2", 4, "key:id")))
	require.Equal(t, contract.VerifyFail, unmarked.Verdict)
	require.Equal(t, contract.FitTooNew, unmarked.Fit)

	// The marker is of its own surface and of additions only: another surface and another major stay errors.
	app := build(row("host/extension-manifest@2", 4, marker), row("host/kit@0", 17))
	other := contract.Check(fitFacts(need("host/extension-manifest@3", 0), need("host/kit@0", 17)), app)
	require.Equal(t, contract.VerifyFail, other.Verdict)
	require.Equal(t, contract.FitTooNew, other.Fit)
	mixed := contract.Check(
		fitFacts(need("host/extension-manifest@2", 9, "key:later"), need("host/kit@0", 17, "export:B")), app)
	require.Equal(t, contract.FitMissing, mixed.Fit)
}

func TestFitIsUnknownWhenNothingWasJudged(t *testing.T) {
	app := build(row("host/kit@0", 17))
	subject := contract.Plugin{ID: "acme", Version: "1.0.0"}
	good := string(marshalFacts(t, fitFacts(need("host/kit@0", 19))))
	member := `{"later":true,` + good[1:]
	format := `{"format":"omniview.plugin-facts/v2"}`
	// The marker is an index's: a plugin that states it has facts that cannot be used.
	marked := string(marshalFacts(t, fitFacts(need("host/kit@0", 19, "negotiated:additions"))))
	for name, c := range map[string]struct {
		document []byte
		verdict  contract.VerifyVerdict
	}{
		"no facts":          {nil, contract.VerifyUnverified},
		"an empty file":     {[]byte{}, contract.VerifyFail},
		"a foreign file":    {[]byte(`{"name":"contract"}`), contract.VerifyFail},
		"a later format":    {[]byte(format), contract.VerifyFail},
		"an unknown member": {[]byte(member), contract.VerifyFail},
		"the marker":        {[]byte(marked), contract.VerifyFail},
		"too large":         {make([]byte, contract.MaxIndexBytes+1), contract.VerifyFail},
	} {
		t.Run(name, func(t *testing.T) {
			report := contract.CheckDocument(subject, c.document, app)
			require.Equal(t, c.verdict, report.Verdict)
			require.Equal(t, contract.FitUnknown, report.Fit)
			require.False(t, report.Fit.Refuses())
		})
	}
	require.Equal(t, contract.FitUnknown, contract.Check(fitFacts(), contract.Index{}).Fit, "no index")
	bad := row("host/kit@0", 17)
	bad.Kind = nil
	require.Equal(t, contract.FitUnknown, contract.Check(fitFacts(need("host/kit@0", 19)), build(bad)).Fit, "a bad row")
	unverifiable := contract.Check(fitFacts(need("host/kit@0", 17, "member:A.b")), app)
	require.Equal(t, contract.VerifyUnverified, unverifiable.Verdict)
	require.Equal(t, contract.FitUnknown, unverifiable.Fit)
}

func TestAReportKeepsItsFitThroughLaterStagesAndJSON(t *testing.T) {
	report := contract.Check(fitFacts(need("host/kit@0", 19)), build(row("host/kit@0", 17))).Add(contract.NoHost())
	require.Equal(t, contract.FitTooNew, report.Fit)
	data, err := contract.MarshalReport(report)
	require.NoError(t, err)
	require.Contains(t, string(data), `"fit": "too-new"`)
	var old contract.VerifyReport
	require.NoError(t, json.Unmarshal([]byte(`{"format":"omniview.verify-report/v1","verdict":"pass"}`), &old))
	require.Empty(t, old.Fit)
}

// A surface that another plugin owns is in no index of the app, whether or not that plugin is there: it says nothing
// about the app. The finding stays, for the author.
func TestAnotherPluginsSurfaceSaysNothingAboutTheApp(t *testing.T) {
	app := build(row("host/kit@0", 17))
	other := need("kubernetes/extension-points@1", 0)

	alone := contract.Check(fitFacts(other, need("host/kit@0", 17)), app)
	require.Equal(t, contract.VerifyFail, alone.Verdict)
	require.Equal(t, contract.FitUnknown, alone.Fit)
	require.Empty(t, alone.Reason)

	require.Equal(t, contract.FitTooNew, contract.Check(fitFacts(other, need("host/kit@0", 19)), app).Fit)
	require.Equal(t, contract.FitMissing, contract.Check(fitFacts(other, need("sdk/none@1", 0)), app).Fit)
}
