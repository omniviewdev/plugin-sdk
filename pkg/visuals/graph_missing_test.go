package visuals_test

import (
	"fmt"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

func decodeMissing(missing string) (*visuals.GraphHints, error) {
	hints, _, err := visuals.DecodeGraphHints("pgo", fmt.Appendf(nil,
		`{"types":[{"target":{"provider":"pgo","type":"links"},"missing":%s}]}`, missing))
	return hints, err
}

func TestAMissingHintSaysWhatIsNamedAndWhereItWouldBe(t *testing.T) {
	hints, err := decodeMissing(`{"fact":"primary","label":"Primary","relations":["uses"],"types":["v1::Server"]}`)
	if err != nil {
		t.Fatal(err)
	}
	missing := hints.Types[0].Missing
	if missing == nil || missing.Fact != "primary" || missing.Label != "Primary" || missing.Types[0] != "v1::Server" {
		t.Fatalf("missing = %+v", missing)
	}
}

func TestAMissingHintThatCannotBeCheckedIsRefused(t *testing.T) {
	for name, missing := range map[string]string{
		"no fact":       `{"label":"Primary","relations":["uses"],"types":["servers"]}`,
		"no label":      `{"fact":"primary","relations":["uses"],"types":["servers"]}`,
		"no relation":   `{"fact":"primary","label":"Primary","types":["servers"]}`,
		"no type":       `{"fact":"primary","label":"Primary","relations":["uses"]}`,
		"any type":      `{"fact":"primary","label":"Primary","relations":["uses"],"types":["*"]}`,
		"a type twice":  `{"fact":"primary","label":"Primary","relations":["uses"],"types":["servers","servers"]}`,
		"other members": `{"fact":"primary","label":"Primary","relations":["uses"],"types":["servers"],"tone":"red"}`,
	} {
		if _, err := decodeMissing(missing); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
