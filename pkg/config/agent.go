package config

import (
	"bytes"
	"encoding/json"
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

var (
	errAgentShape        = errors.New("agent must contain only instructions, prompts and skills")
	errAgentInstructions = errors.New("agent.instructions must be a path")
)

func errTooManyPrompts() error {
	return fmt.Errorf("agent.prompts must hold at most %d prompts", MaxAgentPrompts)
}

func errTooManySkills() error {
	return fmt.Errorf("agent.skills must hold at most %d skills", MaxAgentSkills)
}

// checkAgentShape checks the nodes of the agent key. yaml.v3 turns a null into an
// empty string and a number into its text when it fills a string, so the shape is
// checked on the node: a mapping of one string and two lists of strings. The
// length of a list is checked before its entries, and before the typed decode
// allocates a slice for them.
func checkAgentShape(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errAgentShape
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		value := node.Content[i+1]
		switch node.Content[i].Value {
		case "instructions":
			if value.Kind != yaml.ScalarNode || value.ShortTag() != yamlStrTag || value.Value == "" {
				return errAgentInstructions
			}
		case "prompts":
			if err := checkAgentList(value, "prompts", MaxAgentPrompts, errTooManyPrompts); err != nil {
				return err
			}
		case "skills":
			if err := checkAgentList(value, "skills", MaxAgentSkills, errTooManySkills); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkAgentList(value *yaml.Node, name string, limit int, tooMany func() error) error {
	if value.Kind == yaml.SequenceNode && len(value.Content) > limit {
		return tooMany()
	}
	if !yamlStringList(value) {
		return fmt.Errorf("agent.%s must be a list of paths", name)
	}
	return nil
}

// agentJSONField sees an explicit null and a repeated key, which decoding straight
// into PluginMeta.Agent would turn into an absent key.
type agentJSONField struct {
	value *AgentSpec
}

func (f *agentJSONField) UnmarshalJSON(data []byte) error {
	if f.value != nil {
		return errors.New("duplicate agent declaration")
	}
	if string(data) == jsonNull {
		return errors.New("agent declaration must not be null")
	}
	f.value = new(AgentSpec)
	return f.value.UnmarshalJSON(data)
}

// UnmarshalJSON reads the key as tokens: a member is exactly one of the three
// names, once, with the type it has in YAML, and a list is cut off at its limit
// before any entry past it is read or kept. Unlike the lenient JSON form of the
// rest of PluginMeta, an unknown member is refused, as in checks.
func (s *AgentSpec) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errAgentShape
	}
	var next AgentSpec
	seen := make(map[string]bool)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return errAgentShape
		}
		key, _ := tok.(string)
		if seen[key] {
			return errors.New("duplicate agent member")
		}
		seen[key] = true
		switch key {
		case "instructions":
			text, ok := jsonToken(dec).(string)
			if !ok || text == "" {
				return errAgentInstructions
			}
			next.Instructions = text
		case "prompts":
			if next.Prompts, err = jsonPaths(dec, "prompts", MaxAgentPrompts, errTooManyPrompts); err != nil {
				return err
			}
		case "skills":
			if next.Skills, err = jsonPaths(dec, "skills", MaxAgentSkills, errTooManySkills); err != nil {
				return err
			}
		default:
			return errors.New("unknown agent member: only instructions, prompts and skills are supported")
		}
	}
	if _, err := dec.Token(); err != nil {
		return errAgentShape
	}
	*s = next
	return nil
}

func jsonToken(dec *json.Decoder) json.Token {
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	return tok
}

// jsonPaths reads one list of strings and stops at the first entry past limit.
func jsonPaths(dec *json.Decoder, name string, limit int, tooMany func() error) ([]string, error) {
	notList := fmt.Errorf("agent.%s must be a list of paths", name)
	if jsonToken(dec) != json.Delim('[') {
		return nil, notList
	}
	var out []string
	for dec.More() {
		if len(out) == limit {
			return nil, tooMany()
		}
		text, ok := jsonToken(dec).(string)
		if !ok {
			return nil, notList
		}
		out = append(out, text)
	}
	if jsonToken(dec) != json.Delim(']') {
		return nil, notList
	}
	return out, nil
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
	return s.Validate()
}

// Validate checks the key on its own: that it names a member, the bounds, the
// path rules and the rule of each member. Its errors never hold path text.
// pkg/agent checks a key with it before it opens a file.
func (s *AgentSpec) Validate() error {
	if s.Instructions == "" && len(s.Prompts) == 0 && len(s.Skills) == 0 {
		return errAgentKey
	}
	if len(s.Prompts) > MaxAgentPrompts {
		return errTooManyPrompts()
	}
	if len(s.Skills) > MaxAgentSkills {
		return errTooManySkills()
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

// isASCII reports whether every byte of s is below utf8.RuneSelf. An ASCII path
// has one case fold, so two paths that differ only in case are found by
// lower-casing.
func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// checkAgentPath refuses a path that is not a plain, bounded name under agent/.
// Its errors never hold the path text.
func checkAgentPath(p string) error {
	switch {
	case len(p) > MaxAgentPathBytes:
		return fmt.Errorf("agent path must be at most %d bytes", MaxAgentPathBytes)
	case !isASCII(p) || strings.ContainsAny(p, agentGlobBytes) || !ValidCheckPackPath(p):
		return errors.New("invalid agent path: it must be a canonical relative ASCII path " +
			"with no glob or control character")
	case !strings.HasPrefix(p, AgentDir+"/"):
		return fmt.Errorf("agent path must be under %s/", AgentDir)
	}
	return nil
}
