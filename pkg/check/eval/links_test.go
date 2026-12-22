package eval_test

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func linkLibrary(t *testing.T) *eval.Library {
	t.Helper()
	cause := boundCheck("owners", related(), "true")
	cause.ID, cause.Class = owner+"/widget.cause", "widget.cause"
	cause.SameAs = []string{"alert.down"}
	cause.Explains = []check.Explain{{Class: "widget.effect.*", Via: "owners", Reason: "it owns them"}}
	effect := when("true")
	effect.ID, effect.Class = owner+"/widget.effect", "widget.effect.slow"
	lib, issues := eval.Compile(owner, pack(cause, effect))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	return lib
}

func TestDeclaredLinksAreThoseOfThePacks(t *testing.T) {
	lib := linkLibrary(t)
	part := &resourcev2.Part{Kind: "container", Name: "a\u202eb"}
	findings := []eval.LinkedFinding{
		{Check: owner + "/widget.cause", Subject: "s1", Fingerprint: "c", Related: map[string][]string{
			"owners": {"s2", "s2", "s3", "s1"},
		}},
		{Check: owner + "/widget.effect", Subject: "s2", Fingerprint: "e2", Part: part},
		{Check: owner + "/widget.effect", Subject: "s4", Fingerprint: "e4"},
		{Check: "other/alert", Class: "alert.down", Subject: "s1", Fingerprint: "a1"},
		{Check: "other/alert", Class: "alert.down", Subject: "s9", Fingerprint: "a9"},
	}
	want := []eval.Link{
		{Kind: eval.LinkCauses, From: "c", To: "e2", Check: owner + "/widget.cause", Reason: "it owns them"},
		{Kind: eval.LinkDuplicate, From: "a1", To: "c", Check: owner + "/widget.cause", Reason: ""},
	}
	got, err := eval.DeclaredLinks(lib, findings)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%+v, %v", got, err)
	}
	slices.Reverse(findings)
	if again, _ := eval.DeclaredLinks(lib, findings); !slices.Equal(again, want) {
		t.Errorf("another order: %+v", again)
	}
}

// A finding of one part and one of another are not one problem.
func TestFindingsOfTwoPartsAreNoDuplicates(t *testing.T) {
	findings := []eval.LinkedFinding{
		{Check: owner + "/widget.cause", Subject: "s", Fingerprint: "c", Part: &resourcev2.Part{Kind: "k", Name: "a"}},
		{Check: "x/y", Class: "alert.down", Subject: "s", Fingerprint: "a", Part: &resourcev2.Part{Kind: "k", Name: "b"}},
	}
	if got, err := eval.DeclaredLinks(linkLibrary(t), findings); err != nil || len(got) != 0 {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestDeclaredLinksAreBounded(t *testing.T) {
	lib := linkLibrary(t)
	many := make([]eval.LinkedFinding, eval.MaxLinkFindings+1)
	// Every effect on one subject that two hundred causes reach: more links than are held.
	var dense []eval.LinkedFinding
	for i := range 200 {
		dense = append(dense, eval.LinkedFinding{
			Check: owner + "/widget.cause", Subject: "c" + strconv.Itoa(i), Fingerprint: "c" + strconv.Itoa(i),
			Related: map[string][]string{"owners": {"s"}},
		}, eval.LinkedFinding{Check: owner + "/widget.effect", Subject: "s", Fingerprint: "e" + strconv.Itoa(i)})
	}
	crowded := []eval.LinkedFinding{{
		Check: owner + "/widget.cause", Subject: "secret-subject", Fingerprint: "c",
		Related: map[string][]string{"owners": make([]string, check.MaxRelatedNodes+1)},
	}}
	wide := map[string][]string{}
	for i := range check.MaxBindings + 1 {
		wide["b"+strconv.Itoa(i)] = nil
	}
	bound := []eval.LinkedFinding{{Check: owner + "/widget.cause", Subject: "s", Fingerprint: "c", Related: wide}}
	for name, findings := range map[string][]eval.LinkedFinding{
		"findings": many, "links": dense, "related": crowded, "bindings": bound,
	} {
		got, err := eval.DeclaredLinks(lib, findings)
		if got != nil || !errors.Is(err, eval.ErrTooManyLinks) {
			t.Errorf("%s: %d links, %v", name, len(got), err)
		}
	}
}
