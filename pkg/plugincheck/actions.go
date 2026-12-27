package plugincheck

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

// The rules over the offers of the UI and the actions of the backend, read from what this run built. TypeScript is
// never parsed.

const (
	// offersAsset is what the build writes of the offers, as its facts list it, and maxOffers how much of it is read.
	offersAsset = "assets/extensions.v2.json"
	offersFile  = "ui/dist/" + offersAsset
	factsFile   = "ui/dist/ui-facts.json"
	maxOffers   = 1 << 20

	// maxPairs bounds the offers of one name that are compared with each other: the work is the square of their number.
	maxPairs = 10_000
	// maxNotLooked bounds the list of what was not compared.
	maxNotLooked = 20

	// actionsSDK is the first SDK whose binaries list their actions.
	actionsSDK = "v0.82.0"

	// hintDeclared is what to do about a parameter that a host cannot fill, in place of the hint of the rule.
	hintDeclared = "Fill a parameter that the action declares as text."
)

// The facts of a point that name the plugin of what is on the page.
const (
	factPlugin   = "plugin"
	factProvider = "provider"
)

// onePage are the points where offers stand beside each other, with what a person calls them.
//
//nolint:gochecknoglobals // A table.
var onePage = map[string]string{
	"host/resource-tab": "tabs", "host/resource-item": "items", "host/list-column": "columns",
	"host/resource-panel": "panels", "host/connection-panel": "panels",
}

type selector struct {
	Provider string `json:"provider"`
	Type     string `json:"type"`
}

type links struct {
	Of    string   `json:"of"`
	Kind  string   `json:"kind"`
	Kinds []string `json:"kinds"`
}

// offers is what extensions.v2.json holds, as far as the rules read it.
type offers struct {
	Offers []struct {
		ID     string `json:"id"`
		Label  string `json:"label"`
		Linked *links `json:"linked"`
		Value  *struct {
			Label  string `json:"label"`
			Linked *links `json:"linked"`
		} `json:"value"`
		Action *struct {
			Kind string             `json:"kind"`
			ID   string             `json:"id"`
			Fill *map[string]string `json:"fill"`
		} `json:"action"`
	} `json:"offers"`
	Bindings []struct {
		Offer  string      `json:"offer"`
		Target string      `json:"target"`
		When   []condition `json:"when"`
	} `json:"bindings"`
}

// condition is one test of a binding; all of a binding's hold where it is offered.
type condition struct {
	Type   []selector `json:"type"`
	Serves []selector `json:"serves"`
	Label  string     `json:"label"`
	Field  string     `json:"field"`
	Equals any        `json:"equals"`
	Linked string     `json:"linked"`
	Of     string     `json:"of"`
}

// checkWritten runs the rules over what the plugin writes: names that are one letter apart, checks that never run, and,
// with a build, offers with one name and items whose action or parameters the backend does not have.
func (c *checker) checkWritten(ctx context.Context) {
	if c.meta == nil {
		return
	}
	var written names
	c.dataNames(&written)
	c.checkNeverRuns()
	if built, ok := c.builtOffers(); ok {
		c.offerNames(&written, built)
		c.checkSameLabel(built)
		c.checkActions(ctx, built)
	}
	c.checkNames(&written)
}

// builtOffers is what this run's build wrote of the offers: the file that the facts of the build list, as they list it,
// whatever its time is. One that an earlier build left and this one does not list is not read.
func (c *checker) builtOffers() (offers, bool) {
	var built offers
	if !c.meta.HasUICapabilities() {
		return built, false
	}
	if !c.uiBuilt {
		why := "the UI did not build"
		if c.opts.Quick {
			why = "--quick builds no UI"
		}
		c.unlooked("offers (" + why + ")")
		return built, false
	}
	data, unread := c.read(offersFile, maxOffers)
	listed, err := c.listed(offersAsset)
	var why string
	switch {
	case err != nil && !errors.Is(unread, fs.ErrNotExist):
		why = factsFile + " cannot be read"
	case listed == "":
		return built, false
	case unread != nil:
		why = offersFile + " cannot be read"
	case fmt.Sprintf("%x", sha256.Sum256(data)) != listed:
		why = offersFile + " is not the file that the build listed"
	case json.Unmarshal(data, &built) != nil:
		why = offersFile + " cannot be read"
	default:
		return built, true
	}
	c.unlooked("offers (" + why + ")")
	return offers{}, false
}

// listed is the digest that the facts of the build list for a file, "" when they do not list it.
func (c *checker) listed(asset string) (string, error) {
	data, err := c.read(factsFile, contract.MaxUIFactsBytes)
	if err != nil {
		return "", err
	}
	facts, err := contract.ParseUIFacts(data)
	if err != nil {
		return "", err
	}
	for _, file := range facts.Files {
		if file.Path == asset {
			return file.SHA256, nil
		}
	}
	return "", nil
}

func (c *checker) unlooked(what string) {
	what = oneLine(what)
	switch {
	case slices.Contains(c.notLooked, what) || len(c.notLooked) > maxNotLooked:
	case len(c.notLooked) == maxNotLooked:
		c.notLooked = append(c.notLooked, "more that is not listed")
	default:
		c.notLooked = append(c.notLooked, what)
	}
}

// offerNames takes the names that the offers write.
func (c *checker) offerNames(written *names, built offers) {
	for _, offer := range built.Offers {
		at := origin{offer: offer.ID}
		c.linkNames(written, offer.Linked, at)
		if offer.Value != nil {
			c.linkNames(written, offer.Value.Linked, at)
			written.add(kindLabel, "", offer.Value.Label, false, at)
		}
	}
	for _, binding := range built.Bindings {
		at := origin{offer: binding.Offer}
		for _, when := range binding.When {
			for _, one := range slices.Concat(when.Type, when.Serves) {
				written.selected(one.Provider, one.Type, false, at)
			}
			written.add(kindLabel, "", when.Label, false, at)
			if when.Linked != "" {
				c.linkNames(written, &links{Of: when.Of, Kind: when.Linked, Kinds: nil}, at)
			}
		}
	}
}

// linkNames takes the names of what a link is to; one with no plugin is to the plugin's own.
func (c *checker) linkNames(written *names, l *links, at origin) {
	if l == nil {
		return
	}
	of := cmp.Or(l.Of, c.meta.ID)
	for _, kind := range append(slices.Clip(l.Kinds), l.Kind) {
		if kind != "" {
			written.selected(of, kind, false, at)
		}
	}
}

// standing is what has to hold for one offer to be at one point.
type standing struct {
	offer string
	// equal are the values that a label or a fact has to have.
	equal map[string]any
	// Each list of providers and of types has to hold with one of its entries.
	providers [][]string
	types     [][]selector
}

func stands(offer string, when []condition) standing {
	s := standing{offer: offer, equal: map[string]any{}, providers: nil, types: nil}
	providers := func(of []selector) {
		if len(of) == 0 {
			return
		}
		named := make([]string, len(of))
		for i, one := range of {
			named[i] = one.Provider
		}
		s.providers = append(s.providers, named)
	}
	for _, test := range when {
		providers(test.Type)
		providers(test.Serves)
		if len(test.Type) > 0 {
			s.types = append(s.types, test.Type)
		}
		switch test.Equals.(type) {
		case string, bool, float64:
		default:
			continue
		}
		if test.Label != "" {
			s.equal["label:"+test.Label] = test.Equals
		}
		if test.Field == "" {
			continue
		}
		s.equal["field:"+test.Field] = test.Equals
		value, text := test.Equals.(string)
		switch {
		case text && (test.Field == factProvider || test.Field == factPlugin):
			s.providers = append(s.providers, []string{value})
		case text && test.Field == "type":
			s.types = append(s.types, []selector{{Provider: "", Type: value}})
		}
	}
	return s
}

// checkSameLabel says two offers of one name that can stand on one page.
func (c *checker) checkSameLabel(built offers) {
	labels := map[string]string{}
	for _, offer := range built.Offers {
		labels[offer.ID] = offer.Label
	}
	type spot struct{ point, label string }
	at := map[spot][]standing{}
	said := map[[2]string]bool{}
	pairs := 0
	for _, binding := range built.Bindings {
		point, _, _ := strings.Cut(binding.Target, "@")
		noun, label := onePage[point], labels[binding.Offer]
		if noun == "" || label == "" {
			continue
		}
		here, key := stands(binding.Offer, binding.When), spot{point, label}
		// Both bounds are asked before the pairs are made: the work, and what the report holds.
		if pairs += len(at[key]); pairs > maxPairs || c.full(StageUI) {
			c.unlooked("offers of one name (too many to compare)")
			return
		}
		for _, other := range at[key] {
			pair := [2]string{other.offer, here.offer}
			if other.offer != here.offer && !said[pair] && together(other, here) {
				said[pair] = true
				c.sameLabel(noun, label, other.offer, here.offer)
			}
		}
		at[key] = append(at[key], here)
	}
}

// together is whether there may be a page on which both stand.
func together(a, b standing) bool {
	for key, value := range a.equal {
		if other, both := b.equal[key]; both && other != value {
			return false
		}
	}
	for _, x := range a.providers {
		for _, y := range b.providers {
			if !slices.ContainsFunc(x, func(provider string) bool { return slices.Contains(y, provider) }) {
				return false
			}
		}
	}
	for _, x := range a.types {
		for _, y := range b.types {
			if !overlap(x, y) {
				return false
			}
		}
	}
	return true
}

// overlap is whether there may be a type that both lists match; a selector with no provider is of any.
func overlap(a, b []selector) bool {
	return slices.ContainsFunc(a, func(x selector) bool {
		return slices.ContainsFunc(b, func(y selector) bool {
			return (x.Provider == y.Provider || x.Provider == "" || y.Provider == "") && typeselect.Overlaps(x.Type, y.Type)
		})
	})
}

func (c *checker) sameLabel(noun, label, first, second string) {
	message := "The " + noun + " " + strconv.Quote(clipped(first)) + " and " + strconv.Quote(clipped(second)) +
		" are both called " + strconv.Quote(clipped(label)) + " and can stand on one page."
	file, line := c.declared(second)
	c.report(StageUI, RuleSameLabel, contract.SeverityWarning, file, line, oneLine(message))
}

// declared is where the sources of the UI declare the offer of that name, if it shows.
func (c *checker) declared(offer string) (string, int) {
	pattern := regexp.MustCompile(`\bconst\s+` + regexp.QuoteMeta(offer) + `\b`)
	sources := c.uiSources()
	for _, file := range slices.Sorted(maps.Keys(sources)) {
		if at := pattern.FindStringIndex(sources[file]); at != nil {
			return file, strings.Count(sources[file][:at[0]], "\n") + 1
		}
	}
	return "", 0
}

// actions are the declared actions of the plugin's own connections; listed is false when they cannot be known, and why
// is said.
func (c *checker) actions(ctx context.Context) ([]contract.DescribedAction, bool) {
	switch {
	case !c.meta.HasBackendCapabilities():
		return nil, true
	case c.binaries == "":
		c.unlooked("actions (the Go code did not build)")
		return nil, false
	}
	name := "plugin"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	notListed := "actions (the plugin's SDK does not list them; " + actionsSDK + " or newer does)"
	// Only a binary that pack would run is run: one from before describe mode would start as a plugin.
	out, err := pack.DescribeWithActions(ctx, pack.Options{Dir: c.dir, GoEnv: goEnv()},
		filepath.Join(c.binaries, runtime.GOOS+"_"+runtime.GOARCH, name))
	var notRun *pack.NotRunError
	switch {
	case errors.As(err, &notRun):
		c.unlooked(notListed)
		return nil, false
	case err != nil:
		c.unlooked("actions (the backend could not describe itself)")
		return nil, false
	}
	described, err := contract.ParseDescribe(out)
	switch {
	case err != nil || described.ID != c.meta.ID:
		c.unlooked("actions (the backend's description of itself cannot be used)")
	case described.ActionsUnlisted:
		c.unlooked("actions (the backend did not provide a list)")
	case described.Actions == nil:
		c.unlooked(notListed)
	default:
		return *described.Actions, true
	}
	return nil, false
}

// checkActions says the items that name an action, or fill a parameter, that the backend does not have. An item that
// fills runs the plugin's own action; one that does not may run that of the plugin of the page.
func (c *checker) checkActions(ctx context.Context, built offers) {
	var declared []contract.DescribedAction
	var listed, asked bool
	for _, offer := range built.Offers {
		action := offer.Action
		if action == nil || action.Kind != "action" {
			continue
		}
		if !asked {
			declared, listed = c.actions(ctx)
			asked = true
		}
		if !listed || c.full(StageUI) {
			// A stage that is full says in the report that it counted no more.
			return
		}
		at := slices.IndexFunc(declared, func(a contract.DescribedAction) bool { return a.ID == action.ID })
		switch {
		case action.Fill == nil && at < 0:
			c.unlooked("action " + strconv.Quote(clipped(action.ID)) + " of " + strconv.Quote(clipped(offer.ID)) +
				" (it may belong to the plugin of the page)")
		case action.Fill == nil:
		case at < 0:
			ids := make([]string, len(declared))
			for i, a := range declared {
				ids[i] = a.ID
			}
			c.actionFinding(RuleActionUnknown, contract.SeverityError, action.ID, "The item "+
				strconv.Quote(clipped(offer.ID))+" runs "+strconv.Quote(clipped(action.ID))+
				", which the backend does not have. It has "+listOf(ids)+".", "")
		default:
			c.checkFill(offer.ID, declared[at], *action.Fill)
		}
	}
}

// checkFill says what an item fills that the action does not take, or cannot be filled, and what it leaves out.
func (c *checker) checkFill(offer string, action contract.DescribedAction, fill map[string]string) {
	item, of := "The item "+strconv.Quote(clipped(offer)), strconv.Quote(clipped(action.ID))
	for _, name := range slices.Sorted(maps.Keys(fill)) {
		switch {
		case !slices.Contains(action.Params, name):
			c.actionFinding(RuleActionParameter, contract.SeverityError, action.ID, item+" fills "+
				strconv.Quote(clipped(name))+", which "+of+" does not take. It takes "+listOf(action.Params)+".",
				hintDeclared)
		case !slices.Contains(action.Text, name):
			c.actionFinding(RuleActionParameter, contract.SeverityError, action.ID, item+" fills "+
				strconv.Quote(clipped(name))+" of "+of+", which is not text, so the item is never offered.",
				hintDeclared)
		}
	}
	for _, name := range action.Required {
		// What is not text cannot be filled: the person is asked for it, and that is as it has to be.
		if _, filled := fill[name]; !filled && slices.Contains(action.Text, name) {
			// The person is asked for what is not filled, so this may be meant.
			c.actionFinding(RuleActionParameter, contract.SeverityWarning, action.ID, item+" does not fill "+
				strconv.Quote(clipped(name))+", which "+of+" requires.", "")
		}
	}
}

// actionFinding reports of an item; hint, when set, stands in place of the rule's.
func (c *checker) actionFinding(rule string, severity contract.Severity, action, message, hint string) {
	// One item can fill any number of parameters, and each finding is looked up in the sources.
	if c.full(StageUI) {
		return
	}
	file, line := c.inSources(action, false)
	found := finding(StageUI, rule, severity, file, line, oneLine(message))
	if hint != "" {
		found.Hint = hint
	}
	c.add(found)
}

func listOf(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// checkNeverRuns says the checks of a type of another plugin that this one does not ask to enumerate: Omniview runs a
// check on the connection of another plugin where the type is lent for that.
func (c *checker) checkNeverRuns() {
	required := map[string]config.ConnectionRequirement{}
	if c.meta.Requires != nil {
		for _, connection := range c.meta.Requires.Connections {
			required[connection.Plugin] = connection
		}
	}
	for file, held := range c.checkPacks() {
		data, err := c.read(file, maxSourceBytes)
		if err != nil {
			continue
		}
		for _, declared := range held.Checks {
			provider, typ := declared.Target.Provider, declared.Target.Type
			// A target without a provider is refused as the pack is, which says it once.
			if provider == "" || provider == c.meta.ID || enumerates(required[provider], typ) {
				continue
			}
			c.report(StageManifest, RuleNeverRuns, contract.SeverityWarning, file, lineOfName(data, declared.ID, false),
				oneLine(strconv.Quote(clipped(declared.ID))+" checks a type of "+clipped(provider)+
					" that requires.connections does not ask to enumerate, so it never runs."))
		}
	}
}

// enumerates reports whether the requirement asks to enumerate something of a check's target: a literal type as a grant
// reads it, where "a/*" holds no type "a/", and of a pattern a type that both cover.
func enumerates(requirement config.ConnectionRequirement, target string) bool {
	if !strings.Contains(target, "*") {
		return requirement.Asks("enumerate", target)
	}
	return slices.ContainsFunc(requirement.Pairs(), func(pair config.ConnectionPair) bool {
		return pair.Operation == "enumerate" && typeselect.Overlaps(pair.ResourceType, target)
	})
}
