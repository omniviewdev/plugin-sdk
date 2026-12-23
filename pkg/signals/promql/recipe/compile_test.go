package recipe_test

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/promql/recipe"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// usage is a recipe of a metric of a part of a group, of a fleet that a person names.
func usage(expression string) signals.Recipe {
	return signals.Recipe{
		ID: "cpu.usage", Evaluator: "promql", Unit: unit.Cores, Expression: expression,
		Params: []signals.RecipeParam{
			{Name: "fleet"}, {Name: "group", Value: recipe.SubjectScope + "group"}, {Name: "machine", Value: recipe.SubjectID},
		},
	}
}

const expression = `sum by (fleet,group,machine) (load{fleet=~"{{fleet}}",group=~"{{group}}",machine=~"{{machine}}"})`

// matchers reads back the query that the expression above was compiled to.
var matchers = regexp.MustCompile(`^sum by \(fleet,group,machine\) \(load\{fleet=~"((?:[^"\\\n'` + "`" + `]|\\.)*)",` +
	`group=~"((?:[^"\\\n'` + "`" + `]|\\.)*)",machine=~"((?:[^"\\\n'` + "`" + `]|\\.)*)"\}\)$`)

// matcher returns what the server matches with the text between the quotes of a matcher: it anchors it at both ends.
func matcher(t testing.TB, quoted string) *regexp.Regexp {
	t.Helper()
	text, err := strconv.Unquote(`"` + quoted + `"`)
	require.NoError(t, err)
	return regexp.MustCompile("^(?:" + text + ")$")
}

func machine(group, id string) signals.QuerySubject {
	ref := &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
		Provider: "alpha", Authority: "a", Type: "core/v1/Machine", ID: id,
	}}
	if group != "" {
		ref.Address.Scope = []resourcev2.ScopeEntry{{Dimension: "group", Value: group}}
	}
	return signals.QuerySubject{
		PluginID: "alpha", Subject: resourcev2.Subject{Route: resourcev2.AccessRoute{Connection: "c"}, Reference: ref},
	}
}

func series(pairs ...string) []signals.Label {
	out := make([]signals.Label, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, signals.Label{Key: pairs[i], Value: pairs[i+1]})
	}
	return out
}

func compile(t testing.TB, r signals.Recipe, subjects ...signals.QuerySubject) *recipe.Compiled {
	t.Helper()
	c, err := recipe.Compile(r, subjects)
	require.NoError(t, err)
	return c
}

func requireStatus(t *testing.T, status signals.Status, err error, name string) {
	t.Helper()
	var refused *recipe.Error
	require.ErrorAs(t, err, &refused, name)
	require.Equal(t, status, refused.Status, name)
}

func TestAQuoteABraceAndARegexInANameStayText(t *testing.T) {
	hostile := []string{`a"}) or load{x="`, "a.*|b", `a\`, "a'} #\nb", "a`b", "{{fleet}}", "é(^$)[+?]", "a\ufffdb"}
	for _, name := range hostile {
		c := compile(t, usage(expression), machine("g", name))
		parts := matchers.FindStringSubmatch(c.Query)
		require.NotNil(t, parts, "%q stays in its matcher: %s", name, c.Query)
		// The server's lexer refuses a whole query that holds the replacement character as it is.
		require.Equal(t, -1, strings.IndexFunc(c.Query, func(r rune) bool { return r > 127 }), "%q", c.Query)
		m := matcher(t, parts[3])
		require.True(t, m.MatchString(name), "%q", name)
		require.False(t, m.MatchString("axxb"), "%q is no pattern", name)
		require.False(t, m.MatchString(name+"x"), "%q", name)
		at, ok := c.Match(series("group", "g", "machine", name))
		require.True(t, ok, "%q", name)
		require.Zero(t, at)
	}
}

func FuzzCompile(f *testing.F) {
	for _, seed := range []string{"api-1", `a"}`, "a|b", `\`, "'`\n", "{{group}}"} {
		f.Add(seed, "g")
		f.Add("m", seed)
	}
	f.Fuzz(func(t *testing.T, id, group string) {
		c, err := recipe.Compile(usage(expression), []signals.QuerySubject{machine(group, id)})
		require.NoError(t, err)
		if len(c.Subjects) == 0 {
			require.Empty(t, c.Query)
			return
		}
		parts := matchers.FindStringSubmatch(c.Query)
		require.NotNil(t, parts, "%s", c.Query)
		require.True(t, matcher(t, parts[1]).MatchString(""))
		require.True(t, matcher(t, parts[2]).MatchString(group))
		require.False(t, matcher(t, parts[2]).MatchString(group+"x"))
		require.True(t, matcher(t, parts[3]).MatchString(id))
		require.False(t, matcher(t, parts[3]).MatchString(id+"x"))
	})
}

func TestAnUnsetInputMatchesOnlyAnUnlabelledSeries(t *testing.T) {
	c := compile(t, usage(expression), machine("g", "m"))
	require.Contains(t, c.Query, `fleet=~"",`)
	_, ok := c.Match(series("group", "g", "machine", "m"))
	require.True(t, ok)
	_, ok = c.Match(series("fleet", "other", "group", "g", "machine", "m"))
	require.False(t, ok, "another fleet's series")

	filled := usage(expression)
	filled.Params[0].Value = "east.1"
	c = compile(t, filled, machine("g", "m"))
	require.Contains(t, c.Query, `fleet=~"east\\.1",`)
	_, ok = c.Match(series("fleet", "east.1", "group", "g", "machine", "m"))
	require.True(t, ok)
	_, ok = c.Match(series("group", "g", "machine", "m"))
	require.False(t, ok)
}

func TestASubjectWithoutTheScopeIsInvalidContext(t *testing.T) {
	wide := machine("g", "m")
	wide.Subject.Reference = nil
	part := machine("g", "p")
	part.Subject.Part = &resourcev2.Part{Kind: "container", Name: "main"}
	long := machine("g", strings.Repeat("m", signals.MaxLabelValueBytes+1))
	again := machine("g", "twice")
	again.Subject.Reference.Address.Authority = "another"

	c := compile(t, usage(expression),
		machine("", "bare"), wide, part, long, machine("g", "twice"), machine("g", "m"), again)

	require.Equal(t, []signals.QuerySubject{machine("g", "m")}, c.Subjects)
	want := []recipe.Refusal{
		{Subject: machine("", "bare"), Status: signals.StatusInvalidContext},
		{Subject: wide, Status: signals.StatusInvalidContext},
		{Subject: part, Status: signals.StatusInvalidContext},
		{Subject: long, Status: signals.StatusInvalidContext},
		// No series could be said to be of one of two subjects that are asked for alike.
		{Subject: machine("g", "twice"), Status: signals.StatusAmbiguous},
		{Subject: again, Status: signals.StatusAmbiguous},
	}
	require.ElementsMatch(t, want, c.Refused)
	require.NotContains(t, c.Query, "bare")

	none := compile(t, usage(expression), machine("", "bare"))
	require.Empty(t, none.Query, "nothing is asked")
}

func TestASeriesOfANameThatWasNotAskedIsDropped(t *testing.T) {
	c := compile(t, usage(expression), machine("a", "x"), machine("b", "y"))
	for _, labels := range [][]signals.Label{
		series("group", "a", "machine", "y"), series("group", "a"), series("machine", "x"),
		series("group", "a", "machine", "x1"),
	} {
		_, ok := c.Match(labels)
		require.False(t, ok, "%v", labels)
	}
	at, ok := c.Match(series("group", "b", "job", "n", "machine", "y"))
	require.True(t, ok, "a label of no param says nothing")
	require.Equal(t, 1, at)
}

func TestAPlaceholderWithNoParamIsInvalidMapping(t *testing.T) {
	without := func(expression string, params ...signals.RecipeParam) signals.Recipe {
		r := usage(expression)
		r.Params = params
		return r
	}
	id := signals.RecipeParam{Name: "machine", Value: recipe.SubjectID}
	for name, r := range map[string]signals.Recipe{
		"a placeholder with no param": without(`a{machine=~"{{machine}}",x=~"{{x}}"}`, id),
		"a param with no placeholder": without(`a{machine=~"{{machine}}"}`, id, signals.RecipeParam{Name: "x"}),
		"outside a matcher":           without(`a{machine=~"{{machine}}"} + {{machine}}`, id),
		"part of a matcher":           without(`a{machine=~"x-{{machine}}"}`, id),
		"a matcher of another label":  without(`a{other=~"{{machine}}"}`, id),
		"the end of another label":    without(`a{my_machine=~"{{machine}}"}`, id),
		"an exact matcher":            without(`a{machine="{{machine}}"}`, id),
		"a negation":                  without(`a{machine!~"{{machine}}"}`, id),
		"spaces":                      without(`a{machine=~"{{ machine }}"}`, id),
		"unclosed":                    without(`a{machine=~"{{machine"}`, id),
		"a reserved label": without(`a{__name__=~"{{__name__}}"}`,
			signals.RecipeParam{Name: "__name__", Value: recipe.SubjectID}),
		"an unknown source": without(`a{machine=~"{{machine}}"}`,
			signals.RecipeParam{Name: "machine", Value: "subject.name"}),
		"a scope of nothing": without(`a{machine=~"{{machine}}"}`,
			signals.RecipeParam{Name: "machine", Value: recipe.SubjectScope}),
		"nothing of the subject": without(`a{fleet=~"{{fleet}}"}`, signals.RecipeParam{Name: "fleet", Value: "east"}),
		"a long input": without(`a{machine=~"{{machine}}",fleet=~"{{fleet}}"}`, id,
			signals.RecipeParam{Name: "fleet", Value: strings.Repeat("f", signals.MaxLabelValueBytes+1)}),
		"no expression": without("", id),
	} {
		c, err := recipe.Compile(r, []signals.QuerySubject{machine("g", "m")})
		requireStatus(t, signals.StatusInvalidMapping, err, name)
		require.Nil(t, c, name)
		require.NotContains(t, err.Error(), "machine=", name)
	}
	ok := without(`a{ machine=~"{{machine}}" , job="x"} / a{job="y",machine=~"{{machine}}"}`, id)
	require.Equal(t, `a{ machine=~"m" , job="x"} / a{job="y",machine=~"m"}`, compile(t, ok, machine("", "m")).Query)
}

// A placeholder is read only as the whole value of a matcher that the server reads: not in a comment, which the server
// drops with its constraint, and not between strings, where a value would be syntax.
func TestAPlaceholderInAStringOrACommentIsInvalidMapping(t *testing.T) {
	id := []signals.RecipeParam{{Name: "machine", Value: recipe.SubjectID}}
	with := func(expression string) signals.Recipe {
		r := usage(expression)
		r.Params = id
		return r
	}
	for name, expression := range map[string]string{
		"a comment":                 `a{job="x"} # {machine=~"{{machine}}"}`,
		"a comment in a selector":   "a{ # ,machine=~\"{{machine}}\"}\njob=\"x\"}",
		"between two strings":       `a{x=",machine=~"{{machine}}",y="}`,
		"a single quoted string":    `label_replace(a, "b", '{machine=~"{{machine}}"}', "c", "d")`,
		"a raw string":              "label_replace(a, \"b\", `{machine=~\"{{machine}}\"}`, \"c\", \"d\")",
		"outside a selector":        `sum(a, machine=~"{{machine}}")`,
		"after a closed selector":   `a{job="x"} or b,machine=~"{{machine}}"}`,
		"a string that is not shut": `a{machine=~"{{machine}}"} or "`,
		// The server ends a comment at a return, and would read what follows it.
		"a return in a comment":        "a{ # \r} or b{\n machine=~\"{{machine}}\"}",
		"a return that ends the text":  "a{machine=~\"{{machine}}\"} # c\r",
		"a backslash outside a string": `a{machine=~"{{machine}}"} \`,
	} {
		_, err := recipe.Compile(with(expression), []signals.QuerySubject{machine("", "m")})
		requireStatus(t, signals.StatusInvalidMapping, err, name)
	}
	// Each compiles to itself with the name in the placeholder's place.
	for _, expression := range []string{
		"a{job=\"#\", machine=~\"{{machine}}\"} # it's \"quoted\n",
		`a{job="}\"{",machine=~"{{machine}}"}`,
		"a{ # the machine\n machine =~ \"{{machine}}\" # end\n}",
		"a{ # lines that end with a return and a newline\r\n machine=~\"{{machine}}\"}",
		"label_replace(a{machine=~\"{{machine}}\"}, `b'`, '\\'', \"c\", \"\")",
	} {
		want := strings.Replace(expression, "{{machine}}", "m", 1)
		require.Equal(t, want, compile(t, with(expression), machine("", "m")).Query, expression)
	}
}

// The shape of the recipes that the Kubernetes plugin publishes for its pods.
func TestTheRecipeOfAPodCompiles(t *testing.T) {
	const selector = `{cluster=~"{{cluster}}",namespace=~"{{namespace}}",pod=~"{{pod}}",container!="",container!="POD"}`
	r := usage(`sum by (cluster,namespace,pod) (rate(cpu` + selector + `[5m])) or on (cluster,namespace,pod) ` +
		`max by (cluster,namespace,pod) (rate(cpu{cluster=~"{{cluster}}",namespace=~"{{namespace}}",pod=~"{{pod}}"}[5m]))`)
	r.Params = []signals.RecipeParam{
		{Name: "cluster"}, {Name: "namespace", Value: recipe.SubjectScope + "namespace"},
		{Name: "pod", Value: recipe.SubjectID},
	}
	pod := machine("", "api-1")
	pod.Subject.Reference.Address.Scope = []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}}
	c := compile(t, r, pod)
	require.Contains(t, c.Query, `{cluster=~"",namespace=~"default",pod=~"api-1",container!="",container!="POD"}`)
}

// What a subject holds that the recipe does not take would be left out of the query, and the answer would be of others.
func TestARecipeTakesTheWholeAddressOfItsSubject(t *testing.T) {
	scoped := usage(`a{group=~"{{group}}"}`)
	scoped.Params = []signals.RecipeParam{{Name: "group", Value: recipe.SubjectScope + "group"}}
	_, err := recipe.Compile(scoped, []signals.QuerySubject{machine("g", "m")})
	requireStatus(t, signals.StatusInvalidMapping, err, "no subject.id")

	named := usage(`a{machine=~"{{machine}}"}`)
	named.Params = []signals.RecipeParam{{Name: "machine", Value: recipe.SubjectID}}
	empty := machine("", "other")
	empty.Subject.Reference.Address.Scope = []resourcev2.ScopeEntry{{Dimension: "group", Value: ""}}
	c := compile(t, named, machine("g", "m"), machine("", "plain"), empty)
	require.Equal(t, []signals.QuerySubject{machine("", "plain"), empty}, c.Subjects)
	require.Equal(t, []recipe.Refusal{{Subject: machine("g", "m"), Status: signals.StatusInvalidContext}}, c.Refused)
}

func TestAnInputMayNotBeAWordOfTheSubject(t *testing.T) {
	for value, reserved := range map[string]bool{
		"subject.id": true, "subject.scope.group": true, "subject.": true, "subject": false, "east.subject.id": false,
		"": false,
	} {
		require.Equal(t, reserved, recipe.ReservedInput(value), "%q", value)
	}
}

func Test256SubjectsCompileToOneQuery(t *testing.T) {
	subjects := make([]signals.QuerySubject, signals.MaxSubjects)
	for i := range subjects {
		subjects[i] = machine("g", "m-"+strconv.Itoa(i))
	}
	c := compile(t, usage(expression), subjects...)
	require.Len(t, c.Subjects, signals.MaxSubjects)
	parts := matchers.FindStringSubmatch(c.Query)
	require.NotNil(t, parts)
	require.Equal(t, "g", parts[2], "a value is written once")
	m := matcher(t, parts[3])
	for i := range subjects {
		require.True(t, m.MatchString("m-"+strconv.Itoa(i)))
		at, ok := c.Match(series("group", "g", "machine", "m-"+strconv.Itoa(i)))
		require.True(t, ok)
		require.Equal(t, i, at)
	}
	over := append(slices.Clone(subjects), machine("g", "one-more"))
	_, err := recipe.Compile(usage(expression), over)
	require.Error(t, err)
}

func TestAQueryOverItsCapIsNotBuilt(t *testing.T) {
	// Every placeholder takes every name, so the query is many times the names.
	wide := usage(strings.Repeat(`a{machine=~"{{machine}}"}+`, 100) + "1")
	wide.Params = wide.Params[2:]
	subjects := make([]signals.QuerySubject, signals.MaxSubjects)
	for i := range subjects {
		subjects[i] = machine("", strings.Repeat("m", 1000)+strconv.Itoa(i))
	}
	_, err := recipe.Compile(wide, subjects)
	requireStatus(t, signals.StatusFailed, err, "a query over the cap")
}

func TestTheAnswerIsInTheUnitOfTheRecipe(t *testing.T) {
	source := signals.Source{PluginID: "beta", ConnectionID: "c", ProviderID: "beta", DatasourceUID: "d1"}
	current := signals.ReadWindow{Current: &signals.CurrentRead{At: 2_000_000}}
	c := compile(t, usage(expression), machine("g", "m"), machine("", "bare"))
	body := []byte(`{"status":"success","data":{"resultType":"vector","result":[
		{"metric":{"group":"g","machine":"m"},"value":[1,"0.5"]},
		{"metric":{"group":"g","machine":"not-asked"},"value":[1,"9"]}]}}`)

	frames, err := c.Decode(body, source, current)

	require.NoError(t, err)
	require.Len(t, frames, 2)
	for i, want := range []string{"m", "bare"} {
		require.NoError(t, frames[i].Validate(nil))
		require.Equal(t, signals.KindNumeric, frames[i].Meta.Kind)
		require.Equal(t, source, frames[i].Meta.Source)
		require.Equal(t, 1, frames[i].Rows)
		require.Equal(t, want, frames[i].Meta.Subjects[0].Subject.Reference.Address.ID)
		require.Equal(t, "cpu.usage", frames[i].Fields[1].Name)
		require.Equal(t, unit.Cores, frames[i].Fields[1].Unit)
		require.Equal(t, signals.ScopeName, frames[i].Meta.IdentityScope, "the subjects were matched by name")
	}
	require.Equal(t, []float64{0.5}, frames[0].Fields[1].Numbers)
	require.Equal(t, signals.StatusInvalidContext.Code(), int(frames[1].Fields[2].Codes[0]))

	span := signals.ReadWindow{Range: &signals.Window{From: 0, To: 2_000_000, Step: 1_000_000}}
	frames, err = c.Decode([]byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`), source, span)
	require.NoError(t, err)
	statuses := make([]signals.Status, len(frames))
	for i := range frames {
		statuses[i] = frames[i].Meta.Status
	}
	require.Equal(t, []signals.Status{signals.StatusMissing, signals.StatusInvalidContext}, statuses)

	none := compile(t, usage(expression), machine("", "bare"))
	frames, err = none.Decode(nil, source, current)
	require.NoError(t, err, "there was nothing to send")
	require.Len(t, frames, 1)
}
