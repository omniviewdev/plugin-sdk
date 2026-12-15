package signals_test

import (
	"slices"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// requireKnownRefusal fails unless a refusal is an *Error of a rule that the package lists, whose sentence is UTF-8
// whatever bytes were sent.
func requireKnownRefusal(t *testing.T, err error) {
	t.Helper()
	var refusal *signals.Error
	require.ErrorAs(t, err, &refusal, "a refusal is an *Error")
	require.True(t, slices.Contains(signals.Rules(), refusal.Rule), "the rule %q is listed", refusal.Rule)
	require.True(t, utf8.ValidString(refusal.Error()), "and the sentence holds no byte of the input")
}

// seedTexts are the texts that the fuzz targets of the provider types start from.
func seedTexts() []string {
	return []string{"", "cpu", "ec2/*", "*", "a*b", "/*", "ünïcode ✓", "\xff", "a\xffb", "\xc3\x28", "\x00", "\uFFFD"}
}

func FuzzDescriptor(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed, seed, seed, seed, seed, int64(0))
	}
	f.Add("cpu", "CPU", "ec2/*", "cores", "beta", int64(30*time.Second))
	f.Fuzz(func(t *testing.T, id, display, typ, unitID, evaluator string, interval int64) {
		d := validDescriptor()
		d.ID, d.Display, d.Unit, d.MinInterval = id, display, unit.ID(unitID), time.Duration(interval)
		d.Applies.Targets = []signals.Target{{Provider: "alpha", Type: typ}}
		d.Recipe = &signals.Recipe{ID: id, Evaluator: evaluator, Expression: display, Params: []signals.RecipeParam{{
			Name: typ, Value: evaluator,
		}}}
		err := d.Validate()
		if err != nil {
			requireKnownRefusal(t, err)
			return
		}
		for _, text := range []string{d.ID, d.Display, typ, evaluator} {
			require.True(t, utf8.ValidString(text), "an accepted descriptor holds UTF-8")
		}
		require.True(t, unit.Valid(d.Unit))
		require.LessOrEqual(t, d.Size(), signals.MaxCatalogBytes, "one descriptor fits a catalog")
		require.True(t, d.Applies.Targets[0].Matches("alpha", typ) || typ != "*", "a target of every type matches")
	})
}

func FuzzCatalog(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed, seed, seed)
	}
	f.Fuzz(func(t *testing.T, epoch, first, second string) {
		c := catalogOf(2)
		c.Epoch, c.Descriptors[0].ID, c.Descriptors[1].ID = epoch, first, second
		if err := c.Validate(); err != nil {
			requireKnownRefusal(t, err)
			return
		}
		require.NotEqual(t, first, second, "an accepted catalog repeats no id of one source")
		require.LessOrEqual(t, c.Size(), signals.MaxCatalogBytes)
	})
}

func FuzzDescribeRequest(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, connection string) {
		if err := (signals.DescribeRequest{Connection: connection}).Validate(); err != nil {
			requireKnownRefusal(t, err)
			return
		}
		require.NotEmpty(t, connection)
		require.True(t, utf8.ValidString(connection))
	})
}

func FuzzRecipe(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed, seed, seed, seed, seed)
	}
	f.Fuzz(func(t *testing.T, id, evaluator, expression, name, value string) {
		r := signals.Recipe{ID: id, Evaluator: evaluator, Expression: expression, Params: []signals.RecipeParam{
			{Name: name, Value: value}, {Name: name + "2", Value: value},
		}}
		if err := r.Validate(); err != nil {
			requireKnownRefusal(t, err)
			return
		}
		for _, text := range []string{id, evaluator, expression, name, value} {
			require.True(t, utf8.ValidString(text), "an accepted recipe holds UTF-8")
		}
		require.NotEmpty(t, expression)
	})
}

func FuzzQueryRequest(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed, seed, seed, seed, int64(0), int64(0), 0, int64(0))
	}
	f.Add("prod", "alpha", "cpu", "page", int64(testStart), int64(testStart+testStep), 100, int64(5*time.Second))
	f.Fuzz(func(t *testing.T, connection, plugin, signal, cursor string, since, until int64, limit int, deadline int64) {
		route := resourcev2.AccessRoute{Connection: connection}
		for _, window := range []signals.ReadWindow{
			{Current: &signals.CurrentRead{At: since, MaxSampleAge: time.Duration(until)}},
			{Range: &signals.Window{From: since, To: until, Step: int64(limit)}},
			{Rows: &signals.RowsRead{Since: since, Until: until, Limit: limit, Cursor: cursor, Order: signals.OrderOldestFirst}},
		} {
			r := signals.QueryRequest{
				Connection: connection,
				Subjects:   []signals.QuerySubject{{PluginID: plugin, Subject: resourcev2.Subject{Route: route}}},
				Signals:    []string{signal},
				Window:     window,
				Deadline:   time.Duration(deadline),
			}
			if err := r.Validate(); err != nil {
				requireKnownRefusal(t, err)
				continue
			}
			require.NotEmpty(t, connection)
			require.True(t, utf8.ValidString(connection+plugin+signal))
			if window.Rows != nil {
				require.True(t, utf8.ValidString(cursor), "a cursor that is accepted is UTF-8")
			}
			require.Positive(t, r.Deadline)
			require.LessOrEqual(t, r.Deadline, signals.MaxDeadline)
		}
	})
}

func FuzzQueryResponse(f *testing.F) {
	for _, seed := range seedTexts() {
		f.Add(seed, seed, seed)
	}
	f.Fuzz(func(t *testing.T, cursor, kind, message string) {
		frame := numericFrame(t, 2)
		frame.Meta.Kind, frame.Meta.Message = signals.Kind(kind), message
		r := signals.QueryResponse{Frames: []signals.Frame{frame}, NextCursor: cursor}
		if err := r.Validate(); err != nil {
			requireKnownRefusal(t, err)
			return
		}
		require.Equal(t, signals.KindNumeric, frame.Meta.Kind)
		require.Empty(t, message, "an ok frame has no message")
		require.True(t, utf8.ValidString(cursor))
	})
}
