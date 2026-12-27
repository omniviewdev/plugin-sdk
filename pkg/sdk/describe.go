package sdk

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	logging "github.com/omniviewdev/plugin-sdk/log"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/errclass"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// DescribeEnvironment names the variable that asks a plugin binary to describe itself. With the value "1", in a run
// that no host started (go-plugin's cookie is not set), NewPlugin opens no state and reads no manifest, and Serve
// writes one omniview.plugin-describe/v1 document to standard output (see contract.Describe) and returns, having
// started nothing. When the description cannot be made or written, Serve ends the process with status 1. A packaging
// tool reads from it what the binary serves. A plugin's main does nothing for it, but must not write to standard
// output itself.
const DescribeEnvironment = "OMNIVIEW_DESCRIBE"

// DescribeActionsEnvironment names the variable that, with the value "1" beside DescribeEnvironment, asks for the
// declared actions of the plugin's connections too. A reader that does not set it is sent the document without them.
const DescribeActionsEnvironment = "OMNIVIEW_DESCRIBE_ACTIONS"

// magicCookieKey is the variable that a host sets when it starts a plugin (see HandshakeConfig): its presence says that
// the run is a plugin's and not a description, whatever else the host's environment holds.
const magicCookieKey = "OMNIVIEW"

func describeRequested() bool {
	return os.Getenv(DescribeEnvironment) == "1" && os.Getenv(magicCookieKey) == ""
}

// describeAndReturn is Serve in describe mode. A failure ends the process with status 1, so that the tool that runs it
// does not read a failed run as an answer; it is logged by its class, on standard error.
func (p *Plugin) describeAndReturn() {
	ctx := context.Background()
	if err := p.describeTo(ctx, os.Stdout); err != nil {
		p.Log.Error(ctx, "the plugin cannot be described",
			logging.String("error_type", errclass.Classify(err).ErrorType))
		os.Exit(1)
	}
}

// declaredActions are the actions of the plugin's connections as they are declared, with no handler called; nil when
// the resource provider does not say them.
func (p *Plugin) declaredActions() *[]contract.DescribedAction {
	listed := []contract.DescribedAction{}
	served, has := p.pluginMap[capability.Resource.String()]
	if !has {
		return &listed
	}
	resource, managed := served.(*rp.GRPCPlugin)
	if !managed {
		return nil
	}
	declarer, declares := resource.Impl.(interface{ DeclaredConnectionActions() []sdkaction.Descriptor })
	if !declares {
		return nil
	}
	for _, descriptor := range declarer.DeclaredConnectionActions() {
		described := contract.DescribedAction{ID: descriptor.ID, Params: nil, Text: nil, Required: nil}
		if schema := descriptor.ParamsSchema; schema != nil {
			described.Params = slices.Sorted(maps.Keys(schema.Properties))
			for _, name := range described.Params {
				if schema.Properties[name].Type == sdkaction.SchemaString {
					described.Text = append(described.Text, name)
				}
			}
			described.Required = schema.Required
		}
		if accepts := descriptor.Accepts; accepts != nil {
			described.Accepts, described.Selection = accepts.Types, string(accepts.Selection)
		}
		listed = append(listed, described)
	}
	return &listed
}

// describeTo writes what was registered: the plugin's id, the capabilities of the plugin map and the traits of its
// resource provider that the SDK knows. No handler of the plugin is called and no connection is loaded.
func (p *Plugin) describeTo(ctx context.Context, out io.Writer) error {
	described := contract.Describe{
		Format:       contract.DescribeFormat,
		ID:           p.meta.ID,
		Capabilities: slices.Sorted(maps.Keys(p.pluginMap)),
		Traits:       contract.DescribeTraits{Resource: nil},
	}
	if resource, managed := p.pluginMap[capability.Resource.String()].(*rp.GRPCPlugin); managed {
		features, err := resource.Features(ctx)
		if err != nil {
			return fmt.Errorf("describe: the resource provider's features cannot be read: %w", err)
		}
		// A trait that the index cannot name, such as a legacy one that grants nothing, is not written.
		known := resourcev2.KnownFeatures()
		for _, trait := range features.Traits {
			if slices.Contains(known, trait) {
				described.Traits.Resource = append(described.Traits.Resource, string(trait))
			}
		}
		slices.Sort(described.Traits.Resource)
		described.Traits.Resource = slices.Compact(described.Traits.Resource)
	}
	if os.Getenv(DescribeActionsEnvironment) == "1" {
		described.Actions = p.declaredActions()
		described.ActionsUnlisted = described.Actions == nil
	}
	document, err := contract.MarshalDescribe(described)
	if described.Actions != nil && (err != nil || len(document) > contract.MaxDescribeBytes) {
		// Actions that no description can hold are said to be unlisted, and the rest is described as before.
		described.Actions, described.ActionsUnlisted = nil, true
		document, err = contract.MarshalDescribe(described)
	}
	if err != nil {
		return err
	}
	// What is written is what a reader takes.
	if _, err = contract.ParseDescribe(document); err != nil {
		return fmt.Errorf("describe: what was registered cannot be described: %w", err)
	}
	if _, err = out.Write(document); err != nil {
		return fmt.Errorf("describe: the document cannot be written: %w", err)
	}
	return nil
}
