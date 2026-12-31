package visuals_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

func decodeLine(t *testing.T, line string) (*visuals.GraphHints, error) {
	t.Helper()
	hints, _, err := visuals.DecodeGraphHints("pgo", fmt.Appendf(nil,
		`{"types":[{"target":{"provider":"pgo","type":"links"},"when":[{"field":"mode","op":"present"}],"line":%s}]}`, line))
	return hints, err
}

func TestALineHintSaysToneMeaningAndRelations(t *testing.T) {
	hints, err := decodeLine(t, `{"tone":"orange","label":"Split","relations":["exposes","pgo.replicates"]}`)
	if err != nil {
		t.Fatal(err)
	}
	line := hints.Types[0].Line
	if line == nil || line.Tone != visuals.ToneOrange || line.Label != "Split" || len(line.Relations) != 2 {
		t.Fatalf("line = %+v", line)
	}
}

func TestALineHintWithoutAMeaningOrWithAnUnknownPartIsRefused(t *testing.T) {
	many := `"` + strings.Join(strings.Split(strings.Repeat("exposes ", 16)+"uses", " "), `","`) + `"`
	for name, line := range map[string]string{
		"no tone":             `{"label":"Split"}`,
		"a tone of no theme":  `{"tone":"mauve","label":"Split"}`,
		"a color":             `{"tone":"#ff0000","label":"Split"}`,
		"no label":            `{"tone":"orange"}`,
		"a blank label":       `{"tone":"orange","label":"  "}`,
		"a control character": `{"tone":"orange","label":"a\u0007b"}`,
		"a zero width space":  `{"tone":"orange","label":"\u200b"}`,
		"a byte order mark":   `{"tone":"orange","label":"\ufeff"}`,
		"a turn of direction": `{"tone":"orange","label":"a\u202eb"}`,
		"a long label":        `{"tone":"orange","label":"` + strings.Repeat("a", 129) + `"}`,
		"no relation":         `{"tone":"orange","label":"Split","relations":[]}`,
		"a relation twice":    `{"tone":"orange","label":"Split","relations":["uses","uses"]}`,
		"no such relation":    `{"tone":"orange","label":"Split","relations":["Uses It"]}`,
		"too many relations":  `{"tone":"orange","label":"Split","relations":[` + many + `]}`,
		"an unknown member":   `{"tone":"orange","label":"Split","width":3}`,
		"null":                `null`,
	} {
		if _, err := decodeLine(t, line); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
