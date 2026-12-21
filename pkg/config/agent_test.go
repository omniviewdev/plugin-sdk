package config_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const agentKey = `agent:
  instructions: agent/instructions.md
  prompts: [agent/prompts/explain_resource.prompt.md]
  skills: [agent/skills/crashloop]
`

func loadAgent(manifest string) (config.PluginMeta, error) {
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader(manifest))
	return meta, err
}

func TestAgentManifestLoads(t *testing.T) {
	meta, err := loadAgent("id: acme-widgets\ncapabilities: [agent]\n" + agentKey)
	require.NoError(t, err)
	require.Equal(t, &config.AgentSpec{
		Instructions: "agent/instructions.md",
		Prompts:      []string{"agent/prompts/explain_resource.prompt.md"},
		Skills:       []string{"agent/skills/crashloop"},
	}, meta.Agent)
	require.True(t, meta.IsDataOnly())
	require.False(t, meta.HasBackendCapabilities())
	require.False(t, meta.HasUICapabilities())
	require.NoError(t, meta.Validate())
}

func TestAgentMembersAreOptionalOneAtATime(t *testing.T) {
	for name, key := range map[string]string{
		"instructions only": "agent:\n  instructions: agent/instructions.md\n",
		"prompts only":      "agent:\n  prompts: [agent/prompts/a.prompt.md]\n",
		"skills only":       "agent:\n  skills: [agent/skills/a-b]\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadAgent("id: acme\ncapabilities: [agent]\n" + key)
			require.NoError(t, err)
		})
	}
}

func TestAgentJoinsTheOtherDataCapabilities(t *testing.T) {
	meta, err := loadAgent("id: acme\ncapabilities: [agent, themes, visuals, checks]\n" + agentKey +
		"themes: {families: [themes/a.theme.json]}\nchecks: {packs: [checks/a.yaml]}\n")
	require.NoError(t, err)
	require.True(t, meta.IsDataOnly())

	meta, err = loadAgent("id: acme\ncapabilities: [agent, ui]\n" + agentKey)
	require.NoError(t, err)
	require.False(t, meta.IsDataOnly())
	require.False(t, meta.HasBackendCapabilities())
}

func TestAgentPairRule(t *testing.T) {
	const pair = "agent capability requires an agent key and the key requires the capability"
	for name, tc := range map[string]struct{ manifest, want string }{
		"capability without key": {"id: acme\ncapabilities: [agent]\n", pair},
		"capability with other capabilities, no key": {
			"id: acme\ncapabilities: [resource, agent]\n", pair,
		},
		"key without capability":   {"id: acme\ncapabilities: [resource]\n" + agentKey, pair},
		"key with no capabilities": {"id: acme\n" + agentKey, pair},
		"empty key": {
			"id: acme\ncapabilities: [agent]\nagent: {}\n",
			"agent key must name instructions, prompts or skills",
		},
		"empty lists": {
			"id: acme\ncapabilities: [agent]\nagent:\n  prompts: []\n  skills: []\n",
			"agent key must name instructions, prompts or skills",
		},
		"empty instructions": {
			"id: acme\ncapabilities: [agent]\nagent:\n  instructions: \"\"\n",
			"agent.instructions must be a path",
		},
	} {
		t.Run(name, func(t *testing.T) {
			meta, err := loadAgent(tc.manifest)
			require.ErrorContains(t, err, tc.want)
			require.Empty(t, meta.ID, "a refused manifest changes nothing")
		})
	}
}

func TestAgentKeyShape(t *testing.T) {
	for name, key := range map[string]string{
		"null":              "agent:\n",
		"explicit null":     "agent: null\n",
		"list":              "agent: [agent/instructions.md]\n",
		"scalar":            "agent: agent/instructions.md\n",
		"prompts scalar":    "agent:\n  prompts: agent/prompts/a.prompt.md\n",
		"instructions list": "agent:\n  instructions: [agent/instructions.md]\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadAgent("id: acme\ncapabilities: [agent]\n" + key)
			require.Error(t, err)
		})
	}
	// A null key with no capability is not a way to skip the pair rule.
	_, err := loadAgent("id: acme\ncapabilities: [resource]\nagent:\n")
	require.Error(t, err)
}

func TestAgentUnknownKeyNamesItsPathAndLine(t *testing.T) {
	_, err := loadAgent("id: acme\ncapabilities: [agent]\nagent:\n  instructions: agent/instructions.md\n  rules: [a]\n")
	require.EqualError(t, err, `plugin.yaml: line 5: unknown key "rules" (at agent.rules)`)

	_, err = loadAgent("id: acme\ncapabilities: [agent]\nagent:\n  Prompts: []\n")
	require.ErrorContains(t, err, `unknown key "Prompts" (at agent.Prompts)`)
}

func TestAgentPathRules(t *testing.T) {
	const prompt = "agent/prompts/a.prompt.md"
	long := "agent/skills/" + strings.Repeat("a", 256-len("agent/skills/"))
	for name, tc := range map[string]struct {
		key  string
		want string
	}{
		"instructions outside agent":    {"instructions: docs/instructions.md", "agent"},
		"instructions at the root":      {"instructions: instructions.md", "agent"},
		"instructions wrong name":       {"instructions: agent/readme.md", "instructions"},
		"instructions wrong suffix":     {"instructions: agent/instructions.txt", "instructions"},
		"instructions as a folder":      {"instructions: agent/instructions.md/", "path"},
		"instructions in the prompts":   {"instructions: agent/prompts/instructions.prompt.md", "instructions"},
		"prompt outside agent":          {"prompts: [prompts/a.prompt.md]", "agent"},
		"prompt in the plugin root":     {"prompts: [a.prompt.md]", "agent"},
		"prompt wrong suffix":           {"prompts: [agent/prompts/a.md]", "prompts"},
		"prompt wrong folder":           {"prompts: [agent/a.prompt.md]", "prompts"},
		"prompt nested":                 {"prompts: [agent/prompts/sub/a.prompt.md]", "prompts"},
		"prompt with no stem":           {"prompts: [agent/prompts/.prompt.md]", "prompts"},
		"skill outside agent":           {"skills: [skills/a]", "agent"},
		"skill wrong folder":            {"skills: [agent/prompts/a]", "skills"},
		"skill nested":                  {"skills: [agent/skills/a/b]", "skills"},
		"skill is the folder itself":    {"skills: [agent/skills]", "skills"},
		"skill with a trailing slash":   {"skills: [agent/skills/a/]", "path"},
		"traversal":                     {"prompts: [agent/prompts/../../x.prompt.md]", "path"},
		"traversal to the root":         {"skills: [agent/skills/../../..]", "path"},
		"dot segment":                   {"prompts: [agent/./prompts/a.prompt.md]", "path"},
		"absolute":                      {"prompts: [/agent/prompts/a.prompt.md]", "path"},
		"windows drive":                 {`prompts: ["C:/agent/prompts/a.prompt.md"]`, "path"},
		"colon":                         {`prompts: ["agent/prompts/a:b.prompt.md"]`, "path"},
		"backslash":                     {`prompts: ['agent\prompts\a.prompt.md']`, "path"},
		"star":                          {"prompts: [agent/prompts/*.prompt.md]", "path"},
		"question mark":                 {`prompts: ["agent/prompts/a?.prompt.md"]`, "path"},
		"bracket":                       {`prompts: ["agent/prompts/[ab].prompt.md"]`, "path"},
		"brace":                         {`prompts: ["agent/prompts/{a,b}.prompt.md"]`, "path"},
		"glob in a skill":               {`skills: ["agent/skills/*"]`, "path"},
		"control character":             {`prompts: ["agent/prompts/a\u0001.prompt.md"]`, "path"},
		"newline":                       {`prompts: ["agent/prompts/a\n.prompt.md"]`, "path"},
		"del":                           {`prompts: ["agent/prompts/a\u007f.prompt.md"]`, "path"},
		"trailing space":                {`skills: ["agent/skills/a "]`, "path"},
		"trailing dot":                  {`skills: ["agent/skills/a."]`, "path"},
		"empty prompt":                  {`prompts: [""]`, "path"},
		"null prompt":                   {`prompts: [null]`, "path"},
		"number prompt":                 {`prompts: [1]`, "path"},
		"too long":                      {"skills: [" + long + "a]", "256"},
		"long agent prefix not a dir":   {"prompts: [agentx/prompts/a.prompt.md]", "agent"},
		"agent file named agent":        {"instructions: agent", "agent"},
		"duplicate prompt":              {"prompts: [" + prompt + ", " + prompt + "]", "duplicate"},
		"case folded prompt":            {"prompts: [agent/prompts/a.prompt.md, agent/prompts/A.prompt.md]", "duplicate"},
		"case folded skill":             {"skills: [agent/skills/crashloop, agent/skills/CrashLoop]", "duplicate"},
		"unicode skill":                 {"skills: [agent/skills/é]", "path"},
		"unicode case fold pair":        {"skills: [agent/skills/s, agent/skills/ſ]", "path"},
		"kelvin sign":                   {"skills: [agent/skills/k, agent/skills/\u212a]", "path"},
		"unicode instructions dir":      {"prompts: [agent/prompts/é.prompt.md]", "path"},
		"duplicate skill":               {"skills: [agent/skills/a, agent/skills/a]", "duplicate"},
		"instructions with case in dir": {"instructions: Agent/instructions.md", "agent"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadAgent("id: acme\ncapabilities: [agent]\nagent:\n  " + tc.key + "\n")
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "agent")
		})
	}

	// The longest path is accepted.
	_, err := loadAgent("id: acme\ncapabilities: [agent]\nagent:\n  skills: [" + long + "]\n")
	require.NoError(t, err)
}

// A declared path is never empty. An empty instructions beside real content must
// not pass for an absent one.
func TestAgentRefusesAnEmptyDeclaredPath(t *testing.T) {
	for name, key := range map[string]string{
		"instructions with skills":  "agent:\n  instructions: \"\"\n  skills: [agent/skills/a]\n",
		"instructions with prompts": "agent:\n  instructions: ''\n  prompts: [agent/prompts/a.prompt.md]\n",
		"empty skill":               "agent:\n  skills: [\"\", agent/skills/a]\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadAgent("id: acme\ncapabilities: [agent]\n" + key)
			require.Error(t, err)
		})
	}
	for name, input := range map[string]string{
		"instructions": `{"id":"acme","capabilities":["agent"],"agent":{"instructions":"","skills":["agent/skills/a"]}}`,
		"skill":        `{"id":"acme","capabilities":["agent"],"agent":{"skills":["","agent/skills/a"]}}`,
	} {
		t.Run("JSON "+name, func(t *testing.T) {
			var meta config.PluginMeta
			err := json.Unmarshal([]byte(input), &meta)
			if err == nil {
				err = meta.Validate()
			}
			require.Error(t, err)
		})
	}
}

// The agent key is present or absent. A null is neither, so it never stands in
// for an absent key.
func TestAgentRefusesAnExplicitNull(t *testing.T) {
	for name, input := range map[string]string{
		"no capability":   `{"id":"acme","capabilities":["resource"],"agent":null}`,
		"with capability": `{"id":"acme","capabilities":["agent"],"agent":null}`,
		"no capabilities": `{"id":"acme","agent":null}`,
		"repeated": `{"id":"acme","capabilities":["agent"],` +
			`"agent":{"skills":["agent/skills/a"]},"agent":{"skills":["agent/skills/b"]}}`,
	} {
		t.Run("JSON "+name, func(t *testing.T) {
			var meta config.PluginMeta
			require.Error(t, json.Unmarshal([]byte(input), &meta))
		})
	}
	for name, key := range map[string]string{"empty": "agent:\n", "tilde": "agent: ~\n", "null": "agent: null\n"} {
		t.Run("YAML "+name, func(t *testing.T) {
			_, err := loadAgent("id: acme\ncapabilities: [resource]\n" + key)
			require.ErrorContains(t, err, "agent must contain only")
			var meta config.PluginMeta
			require.Error(t, yaml.Unmarshal([]byte("id: acme\ncapabilities: [resource]\n"+key), &meta))
		})
	}
}

func TestAgentJSONKeysAreStrict(t *testing.T) {
	for name, value := range map[string]string{
		"unknown key":          `{"skills":["agent/skills/a"],"rules":[]}`,
		"wrong case":           `{"Skills":["agent/skills/a"]}`,
		"repeated member":      `{"skills":["agent/skills/a"],"skills":["agent/skills/b"]}`,
		"list for instruction": `{"instructions":["agent/instructions.md"]}`,
		"null instructions":    `{"instructions":null,"skills":["agent/skills/a"]}`,
		"null list":            `{"skills":null,"prompts":["agent/prompts/a.prompt.md"]}`,
		"null entry":           `{"skills":[null]}`,
		"number entry":         `{"skills":[1]}`,
		"string for list":      `{"skills":"agent/skills/a"}`,
		"list for object":      `["agent/skills/a"]`,
		"trailing data":        `{"skills":["agent/skills/a"]} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			var meta config.PluginMeta
			require.Error(t, json.Unmarshal([]byte(`{"id":"acme","capabilities":["agent"],"agent":`+value+`}`), &meta))
		})
	}
}

// The counts are checked on the nodes and tokens, before a list is decoded into
// a slice: a list over the limit is refused for its length, whatever follows the
// last allowed entry.
func TestAgentListLimitsHoldBeforeTheListIsDecoded(t *testing.T) {
	entries := func(n int, entry string) string {
		return "[" + strings.Repeat(entry+",", n-1) + entry + "]"
	}
	for name, tc := range map[string]struct{ key, want string }{
		"prompts": {"prompts", "at most 32 prompts"},
		"skills":  {"skills", "at most 64 skills"},
	} {
		limit := config.MaxAgentPrompts
		if tc.key == "skills" {
			limit = config.MaxAgentSkills
		}
		for _, entry := range []string{"null", "1", "[a]", "{a: b}"} {
			t.Run("YAML "+name+" "+entry, func(t *testing.T) {
				_, err := loadAgent("id: acme\ncapabilities: [agent]\nagent:\n  " + tc.key + ": " + entries(limit+1, entry) + "\n")
				require.ErrorContains(t, err, tc.want)
			})
		}
		t.Run("JSON "+name, func(t *testing.T) {
			// The entry past the limit is not a string: it is never read.
			list := strings.TrimSuffix(entries(limit, `"agent/x"`), "]") + ",1]"
			input := `{"id":"acme","capabilities":["agent"],"agent":{"` + tc.key + `":` + list + `}}`
			var meta config.PluginMeta
			require.ErrorContains(t, json.Unmarshal([]byte(input), &meta), tc.want)
		})
		t.Run("JSON strings "+name, func(t *testing.T) {
			input := `{"id":"acme","capabilities":["agent"],"agent":{"` + tc.key + `":` + entries(limit+1, `"agent/x"`) + `}}`
			var meta config.PluginMeta
			require.ErrorContains(t, json.Unmarshal([]byte(input), &meta), tc.want)
		})
	}
}

func TestAgentOnlyPluginsDeclareNoRequiredConnections(t *testing.T) {
	const requires = "requires:\n  connections:\n    - plugin: owner\n" +
		"      operations: [get]\n      resource_types: [widgets]\n"
	_, err := loadAgent("id: acme\ncapabilities: [agent]\n" + agentKey + requires)
	require.ErrorContains(t, err, "data-only agent cannot declare requires.connections")

	_, err = loadAgent("id: acme\ncapabilities: [agent, visuals]\n" + agentKey + requires)
	require.ErrorContains(t, err, "requires.connections")

	for _, capabilities := range []string{"[agent, ui]", "[agent, resource]"} {
		_, err = loadAgent("id: acme\ncapabilities: " + capabilities + "\n" + agentKey + requires)
		require.NoError(t, err, capabilities)
	}
	// An agent-only plugin may still export nothing and require nothing.
	_, err = loadAgent("id: acme\ncapabilities: [agent]\n" + agentKey + "requires: {}\n")
	require.NoError(t, err)
}

func TestAgentPathErrorsNeverHoldThePathText(t *testing.T) {
	_, err := loadAgent("id: acme\ncapabilities: [agent]\nagent:\n  prompts: [agent/prompts/hunter2*.prompt.md]\n")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
}

func TestAgentBounds(t *testing.T) {
	prompts := func(n int) string {
		items := make([]string, n)
		for i := range items {
			items[i] = fmt.Sprintf("agent/prompts/p%d.prompt.md", i)
		}
		return "agent:\n  prompts: [" + strings.Join(items, ", ") + "]\n"
	}
	skills := func(n int) string {
		items := make([]string, n)
		for i := range items {
			items[i] = fmt.Sprintf("agent/skills/s%d", i)
		}
		return "agent:\n  skills: [" + strings.Join(items, ", ") + "]\n"
	}
	head := "id: acme\ncapabilities: [agent]\n"

	_, err := loadAgent(head + prompts(config.MaxAgentPrompts))
	require.NoError(t, err)
	_, err = loadAgent(head + prompts(config.MaxAgentPrompts+1))
	require.ErrorContains(t, err, "at most 32 prompts")
	_, err = loadAgent(head + skills(config.MaxAgentSkills))
	require.NoError(t, err)
	_, err = loadAgent(head + skills(config.MaxAgentSkills+1))
	require.ErrorContains(t, err, "at most 64 skills")
	require.Equal(t, 32, config.MaxAgentPrompts)
	require.Equal(t, 64, config.MaxAgentSkills)
}

func TestAgentRequiresAPluginIDThatCanBeAnMCPName(t *testing.T) {
	// Load refuses these ids first, with the rule of pkg/ident. Validate checks a
	// value that a caller holds, and decoded from JSON it can carry any id.
	decode := func(t *testing.T, manifest string) config.PluginMeta {
		t.Helper()
		var meta config.PluginMeta
		require.NoError(t, json.Unmarshal([]byte(manifest), &meta))
		return meta
	}
	for name, id := range map[string]string{
		"underscore": "acme_widgets",
		"reserved":   "omniview",
		"too long":   strings.Repeat("a", 64),
		"capital":    "Acme",
	} {
		t.Run(name, func(t *testing.T) {
			meta := decode(t, `{"id":"`+id+`","capabilities":["agent"],"agent":{"instructions":"agent/instructions.md"}}`)
			err := meta.Validate()
			require.ErrorContains(t, err, "agent capability")
			require.NotContains(t, err.Error(), id)
		})
	}
	// The rule binds only a plugin that ships agent content.
	meta := decode(t, `{"id":"acme_widgets","capabilities":["themes"],"themes":{"families":["themes/a.theme.json"]}}`)
	require.NoError(t, meta.Validate())
}

func TestAgentRoundTripAndJSONValidation(t *testing.T) {
	meta, err := loadAgent("id: acme\ncapabilities: [agent]\n" + agentKey)
	require.NoError(t, err)
	for name, codec := range map[string]struct {
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{
		"JSON": {json.Marshal, json.Unmarshal},
		"YAML": {yaml.Marshal, yaml.Unmarshal},
	} {
		t.Run(name, func(t *testing.T) {
			wire, marshalErr := codec.marshal(meta)
			require.NoError(t, marshalErr)
			var decoded config.PluginMeta
			require.NoError(t, codec.unmarshal(wire, &decoded))
			require.NoError(t, decoded.Validate())
			require.Equal(t, meta.Agent, decoded.Agent)
			require.True(t, decoded.IsDataOnly())
		})
	}

	// Validate holds the same rules for a manifest that did not come through Load.
	for name, input := range map[string]string{
		"key without capability": `{"id":"acme","capabilities":["resource"],"agent":{"skills":["agent/skills/a"]}}`,
		"capability without key": `{"id":"acme","capabilities":["agent"]}`,
		"bad path":               `{"id":"acme","capabilities":["agent"],"agent":{"skills":["skills/a"]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var fromJSON config.PluginMeta
			require.NoError(t, json.Unmarshal([]byte(input), &fromJSON))
			require.Error(t, fromJSON.Validate())
		})
	}
}

func TestAgentKeyOmittedWhenAbsent(t *testing.T) {
	wire, err := json.Marshal(config.PluginMeta{ID: "acme", Capabilities: []string{"resource"}})
	require.NoError(t, err)
	require.NotContains(t, string(wire), `"agent"`)
	wire, err = yaml.Marshal(config.PluginMeta{ID: "acme", Capabilities: []string{"resource"}})
	require.NoError(t, err)
	require.NotContains(t, string(wire), "agent")
}
