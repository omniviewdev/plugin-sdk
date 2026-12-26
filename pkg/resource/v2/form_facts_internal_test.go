package resourcev2

import (
	"reflect"
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func drainLines() []FormFactLine {
	return []FormFactLine{{Key: "evicted", Title: "Evicted"}, {Key: "blocked", Title: "Blocked"}}
}

func declaredLines(t *testing.T, lines []FormFactLine) *sdkaction.Schema {
	t.Helper()
	schema, err := FormFactsSchema(lines...)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// A read declares its lines and answers each; a host reads them in the declared order, with their titles.
func TestFormFactsAreDeclaredAnsweredAndRead(t *testing.T) {
	schema := declaredLines(t, drainLines())
	value, err := FormState{Lines: drainLines(), Facts: map[string]FormFact{
		"evicted":    {Value: "3 Pods"},
		"blocked":    {Value: "1 Pod", Detail: "web-7c9f", Tone: FormFactError},
		"undeclared": {Value: "9"},
	}}.Value()
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateSchemaValue(*schema, value); err != nil {
		t.Fatal(err)
	}
	if _, sent := value.Map["facts"].Map["undeclared"]; sent {
		t.Error("a line that was not declared was sent")
	}
	want := []FormFactReading{
		{Line: drainLines()[0], Fact: FormFact{Value: "3 Pods"}},
		{Line: drainLines()[1], Fact: FormFact{Value: "1 Pod", Detail: "web-7c9f", Tone: FormFactError}},
	}
	if got := ParseFormFacts(value, *schema); !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v", got)
	}
}

// One line that is missing or cannot be drawn costs itself: it is unknown, which is not a value, and the rest of the
// state stands.
func TestABadOrMissingFormLineCostsOnlyItself(t *testing.T) {
	current := Value{Kind: "int64", Int: "3"}
	for name, tt := range map[string]struct {
		fact *FormFact
		want FormFact
	}{
		"not answered": {want: FormFact{Unknown: true}},
		"not known": {
			fact: &FormFact{Unknown: true, Detail: "not read"}, want: FormFact{Unknown: true, Detail: "not read"},
		},
		"a value of nothing": {fact: &FormFact{}, want: FormFact{Unknown: true}},
		"a long value": {
			fact: &FormFact{Value: strings.Repeat("v", maxFormFactValue+1)}, want: FormFact{Unknown: true},
		},
		"two lines":             {fact: &FormFact{Value: "3\nPods"}, want: FormFact{Unknown: true}},
		"a bearer token":        {fact: &FormFact{Value: "Bearer abcdefgh12345678"}, want: FormFact{Unknown: true}},
		"a GitHub token":        {fact: &FormFact{Value: "ghp_abcdefghijklmnop1234"}, want: FormFact{Unknown: true}},
		"a URL with a password": {fact: &FormFact{Value: "https://me:secret@host/x"}, want: FormFact{Unknown: true}},
		"a detail that turns":   {fact: &FormFact{Value: "3", Detail: "web \u202egpj.exe"}, want: FormFact{Value: "3"}},
		"a detail with a secret": {
			fact: &FormFact{Value: "3", Detail: "Bearer abcdefgh12345678"}, want: FormFact{Value: "3"},
		},
		"an unknown tone":        {fact: &FormFact{Value: "3", Tone: "loud"}, want: FormFact{Value: "3"}},
		"a value beside unknown": {fact: &FormFact{Unknown: true, Value: "0"}, want: FormFact{Unknown: true}},
	} {
		t.Run(name, func(t *testing.T) {
			lines := drainLines()[:1]
			state := FormState{
				Fields: map[string]FieldState{"replicas": {Current: &current}}, Lines: lines, Facts: map[string]FormFact{},
			}
			if tt.fact != nil {
				state.Facts["evicted"] = *tt.fact
			}
			value, err := state.Value()
			if err != nil {
				t.Fatal(err)
			}
			schema := declaredLines(t, lines)
			if err = ValidateSchemaValue(*schema, value); err != nil {
				t.Fatal(err)
			}
			if _, kept := value.Map["fields"].Map["replicas"]; !kept {
				t.Error("the current values were lost")
			}
			if got := ParseFormFacts(value, *schema); len(got) != 1 || got[0].Fact != tt.want {
				t.Errorf("read %+v, want %+v", got, tt.want)
			}
		})
	}
}

// A host holds what a plugin sent to the same rules as what this SDK writes, and draws no more than 8 lines.
func TestAHostReadsOnlyTheFormLinesItDraws(t *testing.T) {
	text := func(s string) Value { return Value{Kind: "string", String: s} }
	entry := func(members map[string]Value) Value { return Value{Kind: "map", Map: members} }
	declared := sdkaction.SchemaProperty{Type: sdkaction.SchemaObject, Properties: map[string]sdkaction.SchemaProperty{}}
	for _, key := range strings.Split("abcdefghi", "") {
		declared.Required = append(declared.Required, key)
		declared.Properties[key] = sdkaction.SchemaProperty{Type: sdkaction.SchemaObject, Title: "Line " + key}
	}
	output := sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{"facts": declared}}
	got := ParseFormFacts(entry(map[string]Value{"facts": entry(map[string]Value{
		"a": entry(map[string]Value{"value": text("3"), "detail": text("two\nlines"), "tone": text("later")}),
		"b": entry(map[string]Value{"value": text("two\nlines")}),
		"c": text("3"),
		"z": entry(map[string]Value{"value": text("9")}),
	})}), output)
	if len(got) != 8 || got[0].Line != (FormFactLine{Key: "a", Title: "Line a"}) || got[7].Line.Key != "h" {
		t.Fatalf("read %+v", got)
	}
	if got[0].Fact != (FormFact{Value: "3"}) {
		t.Errorf("a: %+v", got[0].Fact)
	}
	for _, reading := range got[1:] {
		if reading.Fact != (FormFact{Unknown: true}) {
			t.Errorf("%s: %+v", reading.Line.Key, reading.Fact)
		}
	}
}

func TestFormFactsSchemaRefusesWhatNoHostDraws(t *testing.T) {
	nine := make([]FormFactLine, 0, 9)
	for _, key := range strings.Split("abcdefghi", "") {
		nine = append(nine, FormFactLine{Key: key, Title: key})
	}
	for name, lines := range map[string][]FormFactLine{
		"none":            nil,
		"nine":            nine,
		"an empty title":  {{Key: "a"}},
		"an empty key":    {{Title: "A"}},
		"the same twice":  {{Key: "a", Title: "A"}, {Key: "a", Title: "B"}},
		"a two-line name": {{Key: "a", Title: "A\nB"}},
	} {
		if _, err := FormFactsSchema(lines...); err == nil {
			t.Errorf("%s: admitted", name)
		}
	}
	schema := declaredLines(t, drainLines())
	if !reflect.DeepEqual(schema.Required, []string{"facts"}) {
		t.Errorf("required = %v: an answer with no line at all passes", schema.Required)
	}
	if _, err := (FormState{Facts: map[string]FormFact{"a": {Value: "1"}}}).Value(); err == nil {
		t.Error("facts were answered for no declared line")
	}
}
