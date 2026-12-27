package eval

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The bounds of DeclaredLinks.
const (
	// MaxLinkFindings is the most findings that DeclaredLinks reads at once.
	MaxLinkFindings = 10000
	// MaxLinks is the most links that it gives.
	MaxLinks = 10000
	// maxLinkWork is the most pairs of findings that it compares.
	maxLinkWork = 1 << 22
)

// ErrTooManyLinks refuses findings, or the links between them, past the bounds of DeclaredLinks. No link is given
// then, so that what is shown never depends on where the work stopped.
var ErrTooManyLinks = errors.New("too many findings or links")

// LinkKind is what a link says of two findings.
type LinkKind string

const (
	// LinkCauses says that the finding From is the cause of the finding To: they show as one group.
	LinkCauses LinkKind = "causes"
	// LinkDuplicate says that two findings mean one problem.
	LinkDuplicate LinkKind = "duplicate"
)

// Checks gives the compiled check of an id, as a Library does. A host that holds the checks of several libraries
// is one too. It takes on two things that the rules of one set hold and DeclaredLinks does not: a class is
// matched whoever owns its check, so the explains of one library reaches the findings of another, and causes
// that run in a circle through two libraries are refused by neither, so their links come back both ways.
type Checks interface {
	Check(id string) (*Check, bool)
}

// LinkedFinding is one open finding as DeclaredLinks reads it. Its texts are identities and are compared as they
// are.
type LinkedFinding struct {
	// Check is the id of the check, or of whatever else made the finding.
	Check string
	// Class is the class of a finding whose check is not in the library, such as an alert of a plugin.
	Class string
	// Subject is the durable key of the object.
	Subject string
	// Part is the part of the object that the finding is about, or nil.
	Part *resourcev2.Part
	// Fingerprint names the finding.
	Fingerprint string
	// Related holds, by the name of a related binding of the check, the subject keys of the objects that it
	// reached, however many they are. A binding that could not be read is left out, and with it the links that
	// need it.
	Related map[string][]string
}

// Link is one declared link between two findings, by their fingerprints.
type Link struct {
	Kind     LinkKind
	From, To string
	// Check is the id of the check that declares the link.
	Check string
	// Reason is the sentence of explains as the pack wrote it, with its placeholders unfilled. It is empty for a
	// duplicate.
	Reason string
}

// DeclaredLinks returns the links that checks declare between findings: a finding of a check
// with explains causes the findings of the classes it names on the objects that the binding it names reached, and
// a finding of a check with same_as is a duplicate of a finding of such a class on the same object, and on the
// same part where both are about one. The links are ordered by kind, then From, then To, with no repeat. A
// duplicate is given once, From the lesser fingerprint.
func DeclaredLinks(checks Checks, findings []LinkedFinding) ([]Link, error) {
	if len(findings) > MaxLinkFindings {
		return nil, ErrTooManyLinks
	}
	for i := range findings {
		if len(findings[i].Related) > check.MaxBindings {
			return nil, ErrTooManyLinks
		}
	}
	l := linker{
		findings: findings, classes: make([]string, len(findings)), declared: make([]check.Check, len(findings)),
		subjects: make(map[string][]int), links: make(map[Link]Link), work: maxLinkWork, over: false,
	}
	for i := range findings {
		l.classes[i] = findings[i].Class
		if c, ok := checks.Check(findings[i].Check); ok {
			l.declared[i] = c.data
			l.classes[i] = c.data.Class
		}
		l.subjects[findings[i].Subject] = append(l.subjects[findings[i].Subject], i)
	}
	for i := range findings {
		l.causes(i)
		l.duplicates(i)
		if l.over {
			return nil, ErrTooManyLinks
		}
	}
	return slices.SortedFunc(maps.Values(l.links), func(a, b Link) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), strings.Compare(a.From, b.From), strings.Compare(a.To, b.To))
	}), nil
}

// linker gathers the links of one call. links holds each under its kind and ends.
type linker struct {
	findings []LinkedFinding
	classes  []string
	declared []check.Check
	subjects map[string][]int
	links    map[Link]Link
	work     int
	over     bool
}

// spend takes one unit of the work of the call, and reports whether there was one left.
func (l *linker) spend() bool {
	if l.work--; l.work < 0 {
		l.over = true
	}
	return !l.over
}

// each calls fn for every other finding on a subject, while the work lasts.
func (l *linker) each(subject string, of int, fn func(other int)) {
	for _, other := range l.subjects[subject] {
		if !l.spend() {
			return
		}
		if l.findings[other].Fingerprint != l.findings[of].Fingerprint {
			fn(other)
		}
	}
}

func (l *linker) causes(i int) {
	for _, explain := range l.declared[i].Explains {
		for _, subject := range l.findings[i].Related[explain.Via] {
			// A subject with no finding costs work too: a reach is as long as whoever gives it makes it.
			if !l.spend() {
				return
			}
			l.each(subject, i, func(other int) {
				if classMatches(explain.Class, l.classes[other]) {
					l.add(Link{
						Kind: LinkCauses, From: l.findings[i].Fingerprint, To: l.findings[other].Fingerprint,
						Check: l.declared[i].ID, Reason: explain.Reason,
					})
				}
			})
		}
	}
}

func (l *linker) duplicates(i int) {
	if len(l.declared[i].SameAs) == 0 {
		return
	}
	mine := l.findings[i]
	l.each(mine.Subject, i, func(other int) {
		theirs := l.findings[other]
		if mine.Part != nil && theirs.Part != nil && *mine.Part != *theirs.Part {
			return
		}
		same := func(pattern string) bool { return classMatches(pattern, l.classes[other]) }
		if slices.ContainsFunc(l.declared[i].SameAs, same) {
			from, to := mine.Fingerprint, theirs.Fingerprint
			l.add(Link{
				Kind: LinkDuplicate, From: min(from, to), To: max(from, to), Check: l.declared[i].ID, Reason: "",
			})
		}
	})
}

// add keeps a link. Of two that say the same of the same findings, the one of the lesser check id stays.
func (l *linker) add(link Link) {
	key := Link{Kind: link.Kind, From: link.From, To: link.To, Check: "", Reason: ""}
	held, ok := l.links[key]
	if ok && held.Check <= link.Check {
		return
	}
	if !ok && len(l.links) == MaxLinks {
		l.over = true
		return
	}
	l.links[key] = link
}

// LinkTargets returns the ids of the checks of the library a finding of which can be linked to a finding of the
// check with the id: those of a class that its explains or same_as names, and those whose same_as names its class,
// since a duplicate is declared by either end. They are in the order of their ids.
func (l *Library) LinkTargets(id string) []string {
	of, ok := l.Check(id)
	if !ok {
		return nil
	}
	var out []string
	for _, other := range l.checks {
		reaches := func(pattern string) bool { return classMatches(pattern, other.data.Class) }
		if slices.ContainsFunc(of.data.Explains, func(e check.Explain) bool { return reaches(e.Class) }) ||
			slices.ContainsFunc(of.data.SameAs, reaches) ||
			slices.ContainsFunc(other.data.SameAs, func(p string) bool { return classMatches(p, of.data.Class) }) {
			out = append(out, other.data.ID)
		}
	}
	return out
}

// classMatches reports whether a class is the one a pattern names: itself, or one under the prefix of a pattern
// that ends in .*.
func classMatches(pattern, class string) bool {
	if prefix, glob := strings.CutSuffix(pattern, ".*"); glob {
		return strings.HasPrefix(class, prefix+".")
	}
	return class != "" && class == pattern
}
