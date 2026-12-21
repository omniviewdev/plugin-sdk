package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

const (
	manifestName = "plugin.yaml"
	// maxManifestBytes bounds the plugin.yaml that ov reads.
	maxManifestBytes = 1 << 20
	// maxShownBytes bounds the text of a manifest error that ov prints.
	maxShownBytes = 512
	// yamlIndent is the indent of the plugin.yaml that ov writes.
	yamlIndent = 2
	yamlString = "!!str"

	codeInvalidManifest = "invalid_manifest"
	codeNewFailed       = "agent_new_failed"
	codeLintFailed      = "agent_lint_failed"
)

// shown returns message on one line with every byte outside printable ASCII escaped, cut at maxShownBytes.
// An error of the manifest decoder can hold text of the manifest, which is not trusted.
func shown(message string) string {
	message = strings.Join(strings.Fields(message), " ")
	suffix := ""
	if len(message) > maxShownBytes {
		message, suffix = message[:maxShownBytes], "..."
	}
	quoted := strconv.QuoteToASCII(message)
	return quoted[1:len(quoted)-1] + suffix
}

// readManifest reads plugin.yaml from root: a regular file, not a link, of at most maxManifestBytes.
func readManifest(root *os.Root, code string) ([]byte, os.FileInfo, error) {
	info, err := root.Lstat(manifestName)
	if err != nil {
		return nil, nil, cliexit.Fail(cliexit.StatusFailure, code, "plugin.yaml cannot be read")
	}
	if !info.Mode().IsRegular() || info.Size() > maxManifestBytes {
		return nil, nil, cliexit.Fail(cliexit.StatusFailure, code,
			fmt.Sprintf("plugin.yaml must be a regular file of at most %d bytes, not a link", maxManifestBytes))
	}
	// A file replaced with a FIFO must not block before the identity check.
	file, err := root.OpenFile(manifestName, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, cliexit.Fail(cliexit.StatusFailure, code, "plugin.yaml cannot be read")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return nil, nil, cliexit.Fail(cliexit.StatusFailure, code, "plugin.yaml changed while it was read")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxManifestBytes+1))
	if err != nil || len(data) > maxManifestBytes {
		return nil, nil, cliexit.Fail(cliexit.StatusFailure, code, "plugin.yaml cannot be read")
	}
	return data, info, nil
}

// decodeManifest decodes plugin.yaml with the strict decoder of the plugin manifest.
func decodeManifest(data []byte) (config.PluginMeta, error) {
	var meta config.PluginMeta
	if err := meta.Load(bytes.NewReader(data)); err != nil {
		return config.PluginMeta{}, cliexit.Fail(cliexit.StatusInvalid, codeInvalidManifest, shown(err.Error()))
	}
	return meta, nil
}

// addAgentKey returns data with the agent capability and the agent key added, by editing the YAML nodes: comments,
// the order of the keys and the style of the capability list are kept.
func addAgentKey(data []byte, spec config.AgentSpec) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil || len(document.Content) != 1 ||
		document.Content[0].Kind != yaml.MappingNode {
		return nil, cliexit.Fail(cliexit.StatusInvalid, codeInvalidManifest, "plugin.yaml must be a mapping")
	}
	root := document.Content[0]
	agentCapability := &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlString, Value: string(capability.Agent)}
	if list := mappingValue(root, "capabilities"); list != nil {
		if list.Kind != yaml.SequenceNode {
			return nil, cliexit.Fail(cliexit.StatusInvalid, codeInvalidManifest, "capabilities must be a list")
		}
		list.Content = append(list.Content, agentCapability)
	} else {
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: yamlString, Value: "capabilities"},
			&yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle, Content: []*yaml.Node{agentCapability}})
	}
	var key yaml.Node
	if err := key.Encode(spec); err != nil {
		return nil, cliexit.Fail(cliexit.StatusFailure, codeNewFailed, "the agent key cannot be written")
	}
	root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlString, Value: "agent"}, &key)

	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(yamlIndent)
	if err := errors.Join(encoder.Encode(&document), encoder.Close()); err != nil {
		return nil, cliexit.Fail(cliexit.StatusFailure, codeNewFailed, "plugin.yaml cannot be written")
	}
	return out.Bytes(), nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}
