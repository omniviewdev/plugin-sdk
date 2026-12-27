package plugincheck

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

// The rules over the offers of the UI and the actions of the backend, read from what this run built. TypeScript is
// never parsed.

const (
	// offersFile is what the build writes of the offers, and maxOffers how much of it is read.
	offersFile = "ui/dist/assets/extensions.v2.json"
	maxOffers  = 1 << 20

	// actionsSDK is the first SDK whose binaries list their actions.
	actionsSDK = "v0.82.0"

	// hintDeclared is what to do about a parameter that a host cannot fill, in place of the hint of the rule.
	hintDeclared = "Fill a parameter that the action declares as text."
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
		Offer  string `json:"offer"`
		Target string `json:"target"`
		When   []struct {
			Type   []selector `json:"type"`
			Serves []selector `json:"serves"`
			Label  string     `json:"label"`
		} `json:"when"`
	} `json:"bindings"`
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

// builtOffers is what this run's build wrote of the offers. What an earlier build left is not read.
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
	info, err := os.Stat(filepath.Join(c.dir, filepath.FromSlash(offersFile)))
	if err != nil || info.ModTime().Before(c.builtAt) {
		return built, false
	}
	data, err := c.read(offersFile, maxOffers)
	if err != nil || json.Unmarshal(data, &built) != nil {
		c.unlooked("offers (" + offersFile + " cannot be read)")
		return built, false
	}
	return built, true
}

func (c *checker) unlooked(what string) {
	if what = oneLine(what); !slices.Contains(c.notLooked, what) {
		c.notLooked = append(c.notLooked, what)
	}
}

// offerNames takes the names that the offers write.
func (c *checker) offerNames(written *names, built offers) {
	linked := func(l *links, at origin) {
		if l == nil {
			return
		}
		// A link with no plugin is to the plugin's own.
		of := l.Of
		if of == "" {
			of = c.meta.ID
		}
		for _, kind := range append(slices.Clip(l.Kinds), l.Kind) {
			if kind != "" {
				written.selected(of, kind, false, at)
			}
		}
	}
	for _, offer := range built.Offers {
		at := origin{offer: offer.ID}
		linked(offer.Linked, at)
		if offer.Value != nil {
			linked(offer.Value.Linked, at)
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
		}
	}
}

// standing is one offer at one point, with the types it is offered on; none is every type.
type standing struct {
	offer string
	types []selector
}

// checkSameLabel says two offers of one name that can stand on one page.
func (c *checker) checkSameLabel(built offers) {
	labels := map[string]string{}
	for _, offer := range built.Offers {
		labels[offer.ID] = offer.Label
	}
	type spot struct{ point, label string }
	at := map[spot][]standing{}
	for _, binding := range built.Bindings {
		point, _, _ := strings.Cut(binding.Target, "@")
		noun, label := onePage[point], labels[binding.Offer]
		if noun == "" || label == "" {
			continue
		}
		var types []selector
		for _, when := range binding.When {
			types = append(types, when.Type...)
		}
		key := spot{noun, label}
		for _, other := range at[key] {
			if other.offer != binding.Offer && overlap(other.types, types) {
				c.sameLabel(noun, label, other.offer, binding.Offer)
			}
		}
		at[key] = append(at[key], standing{binding.Offer, types})
	}
}

// overlap is whether there may be an object that both are offered on.
func overlap(a, b []selector) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	return slices.ContainsFunc(a, func(x selector) bool {
		return slices.ContainsFunc(b, func(y selector) bool {
			return x.Provider == y.Provider && typeselect.Overlaps(x.Type, y.Type)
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
	declared, listed, err := pack.DescribedActions(ctx, filepath.Join(c.binaries, runtime.GOOS+"_"+runtime.GOARCH, name))
	switch {
	case err != nil:
		c.unlooked("actions (the backend could not describe itself)")
	case !listed:
		c.unlooked("actions (the plugin's SDK does not list them; " + actionsSDK + " or newer does)")
	}
	return declared, err == nil && listed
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
		if !listed {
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
		if _, filled := fill[name]; !filled {
			// The person is asked for what is not filled, so this may be meant.
			c.actionFinding(RuleActionParameter, contract.SeverityWarning, action.ID, item+" does not fill "+
				strconv.Quote(clipped(name))+", which "+of+" requires.", "")
		}
	}
}

// actionFinding reports of an item; hint, when set, stands in place of the rule's.
func (c *checker) actionFinding(rule string, severity contract.Severity, action, message, hint string) {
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

// checkNeverRuns says the checks that are of a type of a plugin that this one requires.
func (c *checker) checkNeverRuns() {
	if c.meta.Requires == nil {
		return
	}
	required := map[string]bool{}
	for _, connection := range c.meta.Requires.Connections {
		required[connection.Plugin] = true
	}
	for file, held := range c.checkPacks() {
		data, err := c.read(file, maxSourceBytes)
		if err != nil {
			continue
		}
		for _, declared := range held.Checks {
			if provider := declared.Target.Provider; provider != c.meta.ID && required[provider] {
				c.report(StageManifest, RuleNeverRuns, contract.SeverityWarning, file, lineOfName(data, declared.ID, false),
					oneLine(strconv.Quote(clipped(declared.ID))+" checks a type of "+clipped(provider)+". Omniview runs a "+
						"plugin's checks on its own connections only, so this one never runs."))
			}
		}
	}
}
