package logsv2

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// What a plugin says about a source goes into the messages of every session that lists or selects
// it, and a message with text that is not UTF-8, or one that is too large, ends the stream that
// carries it. A source whose description is beyond these bounds is dropped where it enters the
// scheduler.

const notUTF8 = "caf\xe9"

func filled(n int) string { return strings.Repeat("a", n) }

// plain is a valid source that holds nothing but what the test gives it.
func plain(id string, mods ...func(*LogSource)) LogSource {
	s := LogSource{ID: id, Kind: "container", Label: id, Default: true, Instance: "i-1"}
	for _, m := range mods {
		m(&s)
	}
	return s
}

// textFields are the text fields of a source with the most bytes each may hold.
var textFields = []struct {
	name string
	max  int
	set  func(s *LogSource, v string)
}{
	{"ID", 1024, func(s *LogSource, v string) { s.ID = v }},
	{"Kind", 64, func(s *LogSource, v string) { s.Kind = v }},
	{"Label", 2048, func(s *LogSource, v string) { s.Label = v }},
	{"Labels key", 64, func(s *LogSource, v string) { s.Labels = map[string]string{v: "v"} }},
	{"Labels value", 512, func(s *LogSource, v string) { s.Labels = map[string]string{"k": v} }},
	{"Instance", 1024, func(s *LogSource, v string) { s.Instance = v }},
}

// limitCase is a field with the largest value it may hold, and values that it may not.
type limitCase struct {
	name string
	fits func(*LogSource)
	past map[string]func(*LogSource)
}

func limitCases() []limitCase {
	var cases []limitCase
	for _, f := range textFields {
		cases = append(cases, limitCase{
			name: f.name,
			fits: func(s *LogSource) { f.set(s, filled(f.max)) },
			past: map[string]func(*LogSource){
				"one byte too long": func(s *LogSource) { f.set(s, filled(f.max+1)) },
				"not UTF-8":         func(s *LogSource) { f.set(s, notUTF8) },
			},
		})
	}
	labels := func(n int) func(*LogSource) {
		return func(s *LogSource) {
			s.Labels = map[string]string{}
			for i := range n {
				s.Labels[fmt.Sprint("k", i)] = "v"
			}
		}
	}
	rank := func(n int) func(*LogSource) { return func(s *LogSource) { s.Rank = make([]int64, n) } }
	return append(cases,
		limitCase{"Labels entries", labels(16), map[string]func(*LogSource){"one entry too many": labels(17)}},
		limitCase{"Rank values", rank(16), map[string]func(*LogSource){"one value too many": rank(17)}},
	)
}

// catalogIDs lists the sources the session holds, in their order.
func (r *rig) catalogIDs() []string {
	r.t.Helper()
	r.mu.Lock()
	id := r.session
	r.mu.Unlock()
	page, err := r.m.ListSources(r.pctx(), id, ListSourcesRequest{States: allStates, Limit: MaxPageSize})
	if err != nil {
		r.t.Fatal(err)
	}
	ids := make([]string, len(page.Sources))
	for i, info := range page.Sources {
		ids[i] = info.Ref.ID
	}
	return ids
}

func TestASourceWhoseTextIsNotUTF8OrIsTooLargeIsNeverStored(t *testing.T) {
	for _, c := range limitCases() {
		for what, past := range c.past {
			t.Run(c.name+"/"+what, func(t *testing.T) {
				fits := plain("fits", c.fits)
				if c.name == "ID" {
					fits = plain("", c.fits)
				}
				bad := plain("bad", past)
				idIsTheField := c.name == "ID"

				// In the listing the session starts from, and in an event that adds a source.
				for name, enter := range map[string]func(*rig){
					"listed": nil,
					"added":  func(r *rig) { r.add(fits); r.add(bad) },
				} {
					sources := []LogSource{plain("ok")}
					if enter == nil {
						sources = append(sources, fits, bad)
					}
					r := newRig(t, sources)
					r.start()
					if enter != nil {
						enter(r)
					}
					r.sync()
					if got := r.catalogIDs(); len(got) != 2 || !slices.Contains(got, "ok") || !slices.Contains(got, fits.ID) {
						t.Errorf("%s: the catalog holds %d sources, want ok and the one that fits", name, len(got))
					}
					if _, seen := r.rec.stateOf(bad.ID); seen {
						t.Errorf("%s: the source that is beyond the bounds was reported", name)
					}
				}

				// In an event that updates a source it keeps the description it had.
				if idIsTheField {
					return
				}
				r := newRig(t, []LogSource{plain("known")})
				r.start()
				r.waitState("known", StateStreaming)
				before := r.info("known")
				r.update(plain("known", past))
				r.sync()
				if after := r.info("known"); !reflect.DeepEqual(before, after) {
					t.Errorf("an update that is beyond the bounds changed the source: %+v, was %+v", after, before)
				}
			})
		}
	}
}

// A reason is public text of the plugin that goes into a line of the view: it is valid UTF-8,
// and at most 256 bytes, cut where a character ends.
func TestAReasonIsValidTextOfAtMostTwoHundredAndFiftySixBytes(t *testing.T) {
	for name, c := range map[string]struct{ reason, want string }{
		"it fits":                  {"gone with the node", "gone with the node"},
		"bytes that are not UTF-8": {"bad\xffreason", "bad\uFFFDreason"},
		"too long":                 {filled(300), filled(256)},
		"cut where a character ends": {
			"a" + strings.Repeat("é", 200), "a" + strings.Repeat("é", 127),
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, []LogSource{src("a", 1)})
			r.start()
			r.waitState("a", StateStreaming)
			r.send(SourceEvent{Type: SourceRemoved, Source: LogSource{ID: "a"}, Reason: c.reason})
			r.flushUntil("a", 1)
			got := r.rec.texts("a")[0]
			if want := "removed: " + c.want; got != want {
				t.Fatalf("the line is %q, want %q", got, want)
			}
			if !utf8.ValidString(got) {
				t.Fatal("the line is not valid UTF-8")
			}
		})
	}
}

func TestNewManagerRefusesRegistrationTextThatIsNotUTF8OrIsTooLarge(t *testing.T) {
	valid := func() ManagerConfig {
		return ManagerConfig{
			Resources: map[string]LogResource{"workload": {
				Resolve:    okResolve,
				Dimensions: []SourceDimension{{Key: "pod", Label: "Pod"}},
				Options:    []LogOption{{Kind: OptionTail, Label: "Tail"}},
			}},
			Kinds: map[string]SourceKind{"container": {Open: okOpen}},
		}
	}
	// The longest text a registration may hold is accepted.
	longest := ManagerConfig{
		Resources: map[string]LogResource{filled(256): {
			Resolve:    okResolve,
			Dimensions: []SourceDimension{{Key: filled(64), Label: filled(256)}},
			Options:    []LogOption{{Kind: OptionTail, Label: filled(256)}},
		}},
		Kinds: map[string]SourceKind{filled(64): {Open: okOpen}},
	}
	if _, err := NewManager(longest); err != nil {
		t.Fatalf("the longest registration that is allowed was refused: %v", err)
	}

	resource := func(mutate func(*LogResource)) func(*ManagerConfig) {
		return func(c *ManagerConfig) {
			r := c.Resources["workload"]
			mutate(&r)
			c.Resources["workload"] = r
		}
	}
	for name, mutate := range map[string]func(*ManagerConfig){
		"a resource key that is not UTF-8": func(c *ManagerConfig) { c.Resources[notUTF8] = c.Resources["workload"] },
		"a resource key of 257 bytes":      func(c *ManagerConfig) { c.Resources[filled(257)] = c.Resources["workload"] },
		"a dimension key that is not UTF-8": resource(func(r *LogResource) {
			r.Dimensions = []SourceDimension{{Key: notUTF8}}
		}),
		"a dimension key of 65 bytes": resource(func(r *LogResource) {
			r.Dimensions = []SourceDimension{{Key: filled(65)}}
		}),
		"a dimension label that is not UTF-8": resource(func(r *LogResource) {
			r.Dimensions = []SourceDimension{{Key: "pod", Label: notUTF8}}
		}),
		"a dimension label of 257 bytes": resource(func(r *LogResource) {
			r.Dimensions = []SourceDimension{{Key: "pod", Label: filled(257)}}
		}),
		"an option label that is not UTF-8": resource(func(r *LogResource) {
			r.Options = []LogOption{{Kind: OptionTail, Label: notUTF8}}
		}),
		"an option label of 257 bytes": resource(func(r *LogResource) {
			r.Options = []LogOption{{Kind: OptionTail, Label: filled(257)}}
		}),
		"a kind key that is not UTF-8": func(c *ManagerConfig) { c.Kinds[notUTF8] = SourceKind{Open: okOpen} },
		"a kind key of 65 bytes":       func(c *ManagerConfig) { c.Kinds[filled(65)] = SourceKind{Open: okOpen} },
	} {
		cfg := valid()
		mutate(&cfg)
		if _, err := NewManager(cfg); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%s: got %v, want INVALID_REQUEST", name, err)
		}
	}
}

// A source with text that cannot cross the wire used to end the stream of the plugin, and with it
// every session on it.
func TestASourceWithATextThatIsNotUTF8DoesNotEndTheStreamOrAnyOfItsSessions(t *testing.T) {
	var sources []LogSource
	for i := range 52 {
		sources = append(sources, src(fmt.Sprintf("s%02d", i), int64(i)))
	}
	sources = append(sources, src("bad", 99, notDefault, func(s *LogSource) { s.Label = "caf\xe9.log" }))
	r := newRig(t, sources, withoutStream())
	conn := grpcConn(t, func(s *grpc.Server) { RegisterLogPluginServer(s, &PluginServer{Impl: r.m}) })
	client := NewPluginClient(conn)
	pctx := types.NewPluginContext(context.Background(), "log", nil, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, err := client.Stream(ctx, make(chan StreamInput))
	if err != nil {
		t.Fatal(err)
	}
	col := &collector{t: t, r: r, out: out}
	create := func() *Session {
		t.Helper()
		session, err := client.CreateSession(pctx, CreateSessionOptions{
			Origins: []SourceOrigin{{ResourceKey: "workload", ResourceID: "w1"}}, Selection: DefaultSelection(), Limit: 2,
			Options: LogSessionOptions{Follow: true},
		})
		if err != nil {
			t.Fatalf("create session: %v", err)
		}
		return session
	}
	first, second := create(), create()
	r.mu.Lock()
	r.session = first.ID
	r.mu.Unlock()

	// Pinning the source selects it, and the session reports it.
	if _, err = client.UpdateSelection(pctx, first.ID, defaultPlus("bad"), 0); err != nil {
		t.Fatalf("update selection: %v", err)
	}
	for _, id := range []string{first.ID, second.ID} {
		if _, err = client.GetSession(pctx, id); err != nil {
			t.Fatalf("session %s after the pin: %v", id, err)
		}
	}
	if all, err := client.ListSessions(pctx); err != nil || len(all) != 2 {
		t.Fatalf("sessions %d, %v", len(all), err)
	}

	// The stream is open and carries the lines of both sessions.
	r.waitStreams("s00", 2)
	r.kind.stream("s00", 0).Feed("one")
	r.kind.stream("s00", 1).Feed("two")
	col.until("a batch of each session", func(outputs []StreamOutput) bool {
		seen := map[string]bool{}
		for _, o := range outputs {
			if o.Err != nil {
				t.Fatalf("the stream ended: %v", o.Err)
			}
			if o.Batch != nil {
				seen[o.SessionID] = true
			}
		}
		return seen[first.ID] && seen[second.ID]
	})
}

// The snapshot of a session lists the sources that hold a slot, and the limit is at most the
// ceiling of the resource, so a ceiling that a plugin could set as high as it liked would leave the
// reply that holds the snapshot without a bound. The ceiling is at most a thousand.
func TestALimitCeilingAboveAThousandIsRefusedWhenTheManagerIsMade(t *testing.T) {
	for ceiling, accepted := range map[int32]bool{1: true, 1000: true, 1001: false, 100000: false} {
		_, err := NewManager(ManagerConfig{
			Resources: map[string]LogResource{"workload": {Resolve: okResolve, LimitCeiling: ceiling}},
			Kinds:     map[string]SourceKind{"container": {Open: okOpen}},
		})
		switch {
		case accepted && err != nil:
			t.Errorf("a ceiling of %d was refused: %v", ceiling, err)
		case !accepted && resourcev2.ErrorCode(err) != "INVALID_REQUEST":
			t.Errorf("a ceiling of %d: got %v, want INVALID_REQUEST", ceiling, err)
		}
	}

	// A session on a resource with the highest ceiling is limited by it.
	r := newRig(t, nil, withCeiling(1000))
	if got := r.start(withLimit(5000)).Summary; got.Limit != 1000 || got.Ceiling != 1000 {
		t.Fatalf("limit %d ceiling %d, want 1000 and 1000", got.Limit, got.Ceiling)
	}
}
