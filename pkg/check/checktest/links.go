package checktest

import (
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
)

// links returns the declared links between the findings that fire in a fixture.
func (h *harness) links(w *world, found []result) ([]eval.Link, error) {
	var findings []eval.LinkedFinding
	for i := range found {
		r := &found[i]
		if r.found.Result.Outcome != check.OutcomeFire {
			continue
		}
		related := map[string][]string{}
		for name, given := range r.at.given.Bindings {
			if given.Status != "" {
				continue
			}
			for _, node := range given.Related {
				if at, ok := w.byID[node.Subject]; ok {
					related[name] = append(related[name], w.subjects[at].key)
				}
			}
		}
		findings = append(findings, eval.LinkedFinding{
			Check: r.found.Check, Class: "", Subject: r.at.key, Part: r.found.Part, Fingerprint: r.fingerprint,
			Related: related,
		})
	}
	return eval.DeclaredLinks(h.lib, findings)
}

// linksHeld compares the links of one finding: those from it, and the duplicates of it.
func (h *harness) linksHeld(
	w *world, at place, want []expectedLink, got *result, links []eval.Link, found []result,
) {
	ends := func(fingerprint string) string {
		for i := range found {
			if found[i].fingerprint == fingerprint {
				return found[i].subject + " " + found[i].found.Check + " " + found[i].part()
			}
		}
		return fingerprint
	}
	var is, wants []string
	for _, link := range links {
		switch {
		case link.From == got.fingerprint:
			is = append(is, string(link.Kind)+" "+ends(link.To))
		case link.Kind == eval.LinkDuplicate && link.To == got.fingerprint:
			is = append(is, string(link.Kind)+" "+ends(link.From))
		}
	}
	for _, link := range want {
		wants = append(wants, link.Kind+" "+link.Subject+" "+link.Check+" "+link.Part)
	}
	slices.Sort(is)
	slices.Sort(wants)
	if !slices.Equal(is, wants) {
		h.failf("fixture %s: %v: links: got [%s], want [%s]", w.path, at,
			strings.Join(is, ", "), strings.Join(wants, ", "))
	}
}
