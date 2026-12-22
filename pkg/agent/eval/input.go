package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/agent"
)

// ReferenceText is the text of one reference of a skill.
type ReferenceText struct {
	Name string
	Text string
}

// ReadReferences reads each reference of skill from fsys, the plugin bundle
// root, in the order Load listed them. The loader keeps a reference's name,
// size and digest and not its text, so the text is read again here, within the
// bound and only after the digest matches: a file that is not the file Load
// checked is refused. A file is opened without blocking and must be a regular
// file, so a pipe swapped in after the load cannot hold the run. The errors
// name the reference, whose name Load checked.
func ReadReferences(root *os.Root, skill agent.Skill) ([]ReferenceText, error) {
	refs := make([]ReferenceText, 0, len(skill.References))
	for _, ref := range skill.References {
		if ref.Size > agent.MaxReferenceBytes {
			return nil, fmt.Errorf("the reference %s is above its bound", ref.Name)
		}
		// The loader's open: it does not block on a pipe, and it refuses what is not a regular file.
		data, err := agent.ReadRegularFile(root, ref.File, agent.MaxReferenceBytes)
		switch {
		case errors.Is(err, agent.ErrNotRegular):
			return nil, fmt.Errorf("the reference %s is not a regular file", ref.Name)
		case errors.Is(err, agent.ErrTooLarge):
			return nil, fmt.Errorf("the reference %s is above its bound", ref.Name)
		case err != nil:
			return nil, fmt.Errorf("the reference %s cannot be read", ref.Name)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != ref.SHA256 {
			return nil, fmt.Errorf("the reference %s changed after it was checked", ref.Name)
		}
		refs = append(refs, ReferenceText{Name: ref.Name, Text: string(data)})
	}
	return refs, nil
}

// SkillText returns the text appended to a with-skill request: the body of the
// skill, then each reference under its name. The text is only joined: nothing
// in it is run, expanded or fetched.
func SkillText(skill agent.Skill, refs []ReferenceText) string {
	var text strings.Builder
	text.WriteString(strings.TrimRight(skill.Body, "\n"))
	for _, ref := range refs {
		text.WriteString("\n\n## Reference: ")
		text.WriteString(ref.Name)
		text.WriteString("\n\n")
		text.WriteString(strings.TrimRight(ref.Text, "\n"))
	}
	text.WriteString("\n")
	return text.String()
}

var errFixture = errors.New(
	"the fixture must be a JSON object whose system key, if it has one, is text, or a text file")

// System returns the system text of the evals fixture, or "" when there is
// none. A fixture that is a .json file is an object, and its system key is the
// text; its other keys are not read. Any other fixture is the system text.
func System(evals *agent.Evals) (string, error) {
	if evals == nil || evals.Fixture == "" {
		return "", nil
	}
	text, ok := evals.Inputs[evals.Fixture]
	if !ok {
		return "", errFixture
	}
	if strings.HasSuffix(evals.Fixture, ".json") {
		var fixture struct {
			System *string `json:"system"`
		}
		if err := json.Unmarshal([]byte(text), &fixture); err != nil {
			return "", errFixture
		}
		text = ""
		if fixture.System != nil {
			text = *fixture.System
		}
	}
	if len(text) > MaxSystemBytes || !utf8.ValidString(text) {
		return "", errFixture
	}
	return text, nil
}
