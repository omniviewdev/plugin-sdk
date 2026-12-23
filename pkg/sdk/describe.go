package sdk

import (
	"context"
	"io"
	"maps"
	"os"
	"slices"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/errclass"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// DescribeEnvironment names the variable that asks a plugin binary to describe itself. With the value "1", NewPlugin
// opens no state and reads no manifest, and Serve writes one omniview.plugin-describe/v1 document to standard output
// (see contract.Describe) and returns, having started nothing. A packaging tool reads from it what the binary serves. A
// plugin's main does nothing for it, but must not write to standard output itself.
const DescribeEnvironment = "OMNIVIEW_DESCRIBE"

func describeRequested() bool { return os.Getenv(DescribeEnvironment) == "1" }

// describeTo writes what was registered: the plugin's id, the capabilities of the plugin map and the traits of its
// resource provider. No handler of the plugin is called and no connection is loaded.
func (p *Plugin) describeTo(ctx context.Context, out io.Writer) {
	described := contract.Describe{
		Format:       contract.DescribeFormat,
		ID:           p.meta.ID,
		Capabilities: slices.Sorted(maps.Keys(p.pluginMap)),
		Traits:       contract.DescribeTraits{Resource: nil},
	}
	if resource, managed := p.pluginMap[capability.Resource.String()].(*rp.GRPCPlugin); managed {
		features, err := resource.Features(ctx)
		if err != nil {
			p.describeFailed(ctx, "describe: the resource provider's features cannot be read", err)
			return
		}
		for _, trait := range features.Traits {
			described.Traits.Resource = append(described.Traits.Resource, string(trait))
		}
		slices.Sort(described.Traits.Resource)
		described.Traits.Resource = slices.Compact(described.Traits.Resource)
	}
	document, err := contract.MarshalDescribe(described)
	if err == nil {
		_, err = out.Write(document)
	}
	if err != nil {
		p.describeFailed(ctx, "describe: the document cannot be written", err)
	}
}

// describeFailed logs a failure by its class: nothing is on standard output, which the caller reads as a failed run.
func (p *Plugin) describeFailed(ctx context.Context, message string, err error) {
	p.Log.Error(ctx, message, logging.String("error_type", errclass.Classify(err).ErrorType))
}
