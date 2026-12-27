package plugincheck

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// checkOwners warns of what the manifest asks of an owner that the owner does not export. Without the owner's
// manifest nothing can be said, so only the owners that the options name are compared.
func (c *checker) checkOwners() {
	for _, path := range c.opts.Owners {
		c.checkOwner(path)
	}
}

func (c *checker) checkOwner(path string) {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, manifestName)
	}
	refused := func(message string) { c.fail(StageManifest, RuleNotExported, oneLine(path), 0, message) }
	data, err := readRegular(path, maxManifest)
	if err != nil {
		refused("The owner's plugin.yaml cannot be read: " + reason(err))
		return
	}
	var owner config.PluginMeta
	if err = owner.Load(bytes.NewReader(data)); err != nil || owner.Validate() != nil {
		refused("The owner's plugin.yaml is not a valid manifest.")
		return
	}
	warn := func(message string) {
		c.report(StageManifest, RuleNotExported, contract.SeverityWarning, manifestName, 0, message)
	}
	var requirement config.ConnectionRequirement
	if c.meta.Requires != nil {
		for _, r := range c.meta.Requires.Connections {
			if r.Plugin == owner.ID {
				requirement = r
			}
		}
	}
	if requirement.Plugin == "" {
		warn("The manifest requires no connection of " + oneLine(owner.ID) + ".")
		return
	}
	// The app counts an export of every type, as it holds back what may not be lent.
	grant, err := config.GrantConnections(*c.meta, owner, config.LendEveryType())
	if err != nil {
		then := "the plugin does not start"
		if requirement.Optional {
			then = "the plugin runs without it"
		}
		warn(oneLine(owner.ID) + " exports nothing of what the plugin asks: " + then + ".")
		return
	}
	for _, line := range leftOut(grant.Missing()) {
		warn(oneLine(owner.ID) + " does not export " + line + ": the plugin runs without it.")
	}
}

// leftOut is one phrase for each type of the pairs, with its operations, in the order asked.
func leftOut(pairs []config.ConnectionPair) []string {
	var types []string
	operations := map[string][]string{}
	for _, pair := range pairs {
		if !slices.Contains(types, pair.ResourceType) {
			types = append(types, pair.ResourceType)
		}
		operations[pair.ResourceType] = append(operations[pair.ResourceType], pair.Operation)
	}
	phrases := make([]string, 0, len(types))
	for _, typ := range types {
		what := oneLine(typ)
		if strings.HasSuffix(typ, "/*") {
			what = "all of " + what
		}
		phrases = append(phrases, what+" for "+strings.Join(operations[typ], ", "))
	}
	return phrases
}
