package checktest

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
)

// links returns the declared links between the findings that fire in a fixture.
func (h *harness) links(w *world, found []result) ([]eval.Link, error) {
	findings, err := w.findings(found)
	if err != nil {
		return nil, err
	}
	return eval.DeclaredLinks(h.lib, findings)
}

// findings returns the findings that links are read of, those that fire. Each has the related keys of the
// bindings that its check declares, made once for a subject and a check, and only for findings that are few enough
// to be read.
func (w *world) findings(found []result) ([]eval.LinkedFinding, error) {
	firing := 0
	for i := range found {
		if found[i].found.Result.Outcome == check.OutcomeFire {
			firing++
		}
	}
	if firing > eval.MaxLinkFindings {
		return nil, eval.ErrTooManyLinks
	}
	type owner struct {
		subject *judged
		check   *eval.Check
	}
	reached := map[owner]map[string][]string{}
	findings := make([]eval.LinkedFinding, 0, firing)
	for i := range found {
		r := &found[i]
		if r.found.Result.Outcome != check.OutcomeFire {
			continue
		}
		of := owner{subject: r.at, check: r.check}
		if reached[of] == nil {
			var err error
			if reached[of], err = w.related(r.at, r.check.Data().Bind); err != nil {
				return nil, err
			}
		}
		findings = append(findings, eval.LinkedFinding{
			Check: r.found.Check, Class: "", Subject: r.at.key, Part: r.found.Part, Fingerprint: r.fingerprint,
			Related: reached[of],
		})
	}
	return findings, nil
}

// related returns the keys of the subjects that the declared bindings of a subject reach, by binding. A fixture
// gives a binding no more objects than the max that its check sets.
func (w *world) related(s *judged, declared map[string]check.Binding) (map[string][]string, error) {
	out := map[string][]string{}
	for name, given := range s.given.Bindings {
		binding, ok := declared[name]
		if !ok || given.Status != "" {
			continue
		}
		if related := binding.Related; related != nil && related.Max > 0 && len(given.Related) > related.Max {
			return nil, fmt.Errorf("subject %s, bindings.%s.related: the binding gives at most %d",
				s.given.ID, name, related.Max)
		}
		for _, node := range given.Related {
			if at, ok := w.byID[node.Subject]; ok {
				out[name] = append(out[name], w.subjects[at].key)
			}
		}
	}
	return out, nil
}

// linksHeld compares the links of one finding: those from it, and the duplicates of it.
func (h *harness) linksHeld(
	w *world, at place, want []expectedLink, got *result, links []eval.Link, found []result,
) {
	places := make(map[string]place, len(found))
	for i := range found {
		places[found[i].fingerprint] = placeOf(&found[i])
	}
	var is []expectedLink
	add := func(kind eval.LinkKind, other string) {
		end := places[other]
		is = append(is, expectedLink{Kind: string(kind), Subject: end.subject, Check: end.check, Part: end.part})
	}
	for _, link := range links {
		switch {
		case link.From == got.fingerprint:
			add(link.Kind, link.To)
		case link.Kind == eval.LinkDuplicate && link.To == got.fingerprint:
			add(link.Kind, link.From)
		}
	}
	wants := slices.Clone(want)
	slices.SortFunc(is, compareLinks)
	slices.SortFunc(wants, compareLinks)
	if !slices.Equal(is, wants) {
		h.failf("fixture %s: %v: links: got %q, want %q", w.path, at, is, wants)
	}
}

func compareLinks(a, b expectedLink) int {
	return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Subject, b.Subject),
		strings.Compare(a.Check, b.Check), strings.Compare(a.Part, b.Part))
}
