package resourcev2

import (
	"reflect"
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// A read declares its lines and answers each; a host reads what was written, and nothing that it would not draw.
func TestFormFactsAreDeclaredAnsweredAndRead(t *testing.T) {
	schema := FormFactsSchema(
		FormFactLine{Key: "evicted", Title: "Evicted"}, FormFactLine{Key: "blocked", Title: "Blocked"})
	state := FormState{Facts: map[string]FormFact{
		"evicted": {Value: "3 Pods"},
		"blocked": {Value: "1 Pod", Detail: "web-7c9f", Tone: FormFactError},
	}}
	value, err := state.Value()
	if err != nil {
		t.Fatal(err)
	}
	// The answer is the result that the declared output schema admits, in the order the lines were declared.
	if err = ValidateSchemaValue(*schema, value); err != nil {
		t.Fatal(err)
	}
	if got := schema.Properties["facts"].Required; !reflect.DeepEqual(got, []string{"evicted", "blocked"}) {
		t.Fatalf("declared order = %v", got)
	}
	read, err := ParseFormState(value, sdkaction.Schema{})
	if err != nil || !reflect.DeepEqual(read.Facts, state.Facts) {
		t.Fatalf("read %+v, %v", read.Facts, err)
	}
}

func TestAFormFactIsOneShortPlainLine(t *testing.T) {
	line := func(fact FormFact) error {
		_, err := FormState{Facts: map[string]FormFact{"one": fact}}.Value()
		return err
	}
	for name, fact := range map[string]FormFact{
		"no value":          {},
		"a long value":      {Value: strings.Repeat("v", maxFormFactValue+1)},
		"a long detail":     {Value: "3", Detail: strings.Repeat("d", maxFormFactDetail+1)},
		"two lines":         {Value: "3\nPods"},
		"a mark that turns": {Value: "3", Detail: "web \u202egpj.exe"},
		"an unknown tone":   {Value: "3", Tone: "loud"},
	} {
		if err := line(fact); err == nil {
			t.Errorf("%s: a plugin wrote a line that a host leaves out", name)
		}
	}
	tooMany := FormState{Facts: map[string]FormFact{}}
	for _, key := range strings.Split("abcdefghi", "") {
		tooMany.Facts[key] = FormFact{Value: "1"}
	}
	if _, err := tooMany.Value(); err == nil {
		t.Error("nine lines were written")
	}
}

// A line that a host would leave out is left out of what is read; the others stand.
func TestAFactThatCannotBeDrawnIsNotRead(t *testing.T) {
	text := func(s string) Value { return Value{Kind: "string", String: s} }
	entry := func(members map[string]Value) Value { return Value{Kind: "map", Map: members} }
	result := entry(map[string]Value{
		"fields": {Kind: "map"},
		"facts": entry(map[string]Value{
			"good": entry(map[string]Value{"value": text("3"), "tone": text("later"), "later": text("x")}),
			"bad":  entry(map[string]Value{"value": text("two\nlines")}),
			"none": text("3"),
		}),
	})
	state, err := ParseFormState(result, sdkaction.Schema{})
	if want := map[string]FormFact{"good": {Value: "3"}}; err != nil || !reflect.DeepEqual(state.Facts, want) {
		t.Fatalf("read %+v, %v", state.Facts, err)
	}
}
