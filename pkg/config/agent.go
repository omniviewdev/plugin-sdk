package config

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

const (
	// AgentDir is the folder of the bundle that holds agent content. Every path
	// of the agent key is under it.
	AgentDir = "agent"
	// MaxAgentPrompts bounds the prompt files a plugin may declare.
	MaxAgentPrompts = 32
	// MaxAgentSkills bounds the skill folders a plugin may declare.
	MaxAgentSkills = 64
	// MaxAgentPathBytes bounds one declared path.
	MaxAgentPathBytes = 256

	// AgentInstructionsFile is the file name of the plugin's instructions.
	AgentInstructionsFile = "instructions.md"
	// AgentPromptSuffix ends the file name of every prompt.
	AgentPromptSuffix = ".prompt.md"

	agentPromptsDir = AgentDir + "/prompts"
	agentSkillsDir  = AgentDir + "/skills"
	agentGlobBytes  = "*?[]{}"
	yamlStrTag      = "!!str"
)

// AgentSpec lists the agent content a plugin ships, by explicit path relative to
// the bundle root. The paths are checked here; the files are checked by pkg/agent.
type AgentSpec struct {
	// Instructions is the one instructions file, agent/.../instructions.md.
	Instructions string `json:"instructions,omitempty" yaml:"instructions,omitempty"`
	// Prompts are prompt files directly in agent/prompts/, named <name>.prompt.md.
	Prompts []string `json:"prompts,omitempty" yaml:"prompts,omitempty"`
	// Skills are skill folders directly in agent/skills/.
	Skills []string `json:"skills,omitempty" yaml:"skills,omitempty"`
}

var (
	errAgentPair = errors.New("agent capability requires an agent key and the key requires the capability")
	errAgentKey  = errors.New("agent key must name instructions, prompts or skills")
)

// checkAgentShape checks the nodes of the agent key. yaml.v3 turns a null into an
// empty string and a number into its text when it fills a string, so the shape is
// checked on the node: a mapping of one string and two lists of strings.
func checkAgentShape(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("agent must contain only instructions, prompts and skills")
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		value := node.Content[i+1]
		switch node.Content[i].Value {
		case "instructions":
			if value.Kind != yaml.ScalarNode || value.ShortTag() != yamlStrTag {
				return errors.New("agent.instructions must be a path")
			}
		case "prompts":
			if !yamlStringList(value) {
				return errors.New("agent.prompts must be a list of paths")
			}
		case "skills":
			if !yamlStringList(value) {
				return errors.New("agent.skills must be a list of paths")
			}
		}
	}
	return nil
}

func (s *AgentSpec) validate(hasCapability bool, pluginID string) error {
	if hasCapability != (s != nil) {
		return errAgentPair
	}
	if s == nil {
		return nil
	}
	// <plugin>_skill_<name> and <plugin>_<prompt> are MCP names, so the id must
	// be one that makes a valid MCP name (AC0: ident.CheckPluginID).
	if err := ident.CheckPluginID(pluginID); err != nil {
		return fmt.Errorf("agent capability: %w", err)
	}
	if s.Instructions == "" && len(s.Prompts) == 0 && len(s.Skills) == 0 {
		return errAgentKey
	}
	if len(s.Prompts) > MaxAgentPrompts {
		return fmt.Errorf("agent.prompts must hold at most %d prompts", MaxAgentPrompts)
	}
	if len(s.Skills) > MaxAgentSkills {
		return fmt.Errorf("agent.skills must hold at most %d skills", MaxAgentSkills)
	}
	return s.validatePaths()
}

// validatePaths checks every path of the key: the path rules, the rule of its
// member, and that no two paths are the same after case folding.
func (s *AgentSpec) validatePaths() error {
	seen := make(map[string]struct{}, len(s.Prompts)+len(s.Skills)+1)
	one := func(p string, member func(string) error) error {
		if err := checkAgentPath(p); err != nil {
			return err
		}
		if err := member(p); err != nil {
			return err
		}
		folded := strings.ToLower(p)
		if _, dup := seen[folded]; dup {
			return errors.New("duplicate agent path: two entries differ only in case or not at all")
		}
		seen[folded] = struct{}{}
		return nil
	}
	if s.Instructions != "" {
		if err := one(s.Instructions, checkInstructionsPath); err != nil {
			return err
		}
	}
	for _, p := range s.Prompts {
		if err := one(p, checkPromptPath); err != nil {
			return err
		}
	}
	for _, p := range s.Skills {
		if err := one(p, checkSkillPath); err != nil {
			return err
		}
	}
	return nil
}

func checkInstructionsPath(p string) error {
	if path.Base(p) != AgentInstructionsFile {
		return fmt.Errorf("agent.instructions must be a file named %s under %s/", AgentInstructionsFile, AgentDir)
	}
	return nil
}

func checkPromptPath(p string) error {
	stem, ok := strings.CutSuffix(path.Base(p), AgentPromptSuffix)
	if path.Dir(p) != agentPromptsDir || !ok || stem == "" {
		return fmt.Errorf("agent.prompts entries must be files named <name>%s directly in %s/",
			AgentPromptSuffix, agentPromptsDir)
	}
	return nil
}

func checkSkillPath(p string) error {
	if path.Dir(p) != agentSkillsDir {
		return fmt.Errorf("agent.skills entries must be folders directly in %s/", agentSkillsDir)
	}
	return nil
}

// checkAgentPath refuses a path that is not a plain, bounded name under agent/.
// Its errors never hold the path text.
func checkAgentPath(p string) error {
	switch {
	case len(p) > MaxAgentPathBytes:
		return fmt.Errorf("agent path must be at most %d bytes", MaxAgentPathBytes)
	case !utf8.ValidString(p) || strings.ContainsAny(p, agentGlobBytes) || !ValidCheckPackPath(p):
		return errors.New("invalid agent path: it must be a canonical relative path with no glob or control character")
	case !strings.HasPrefix(p, AgentDir+"/"):
		return fmt.Errorf("agent path must be under %s/", AgentDir)
	}
	return nil
}
