package privacy_test

import (
	"context"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

type logSink struct{ got []sdklog.Record }

func (s *logSink) Export(_ context.Context, rs []sdklog.Record) error {
	for _, r := range rs {
		s.got = append(s.got, r.Clone())
	}
	return nil
}
func (s *logSink) ForceFlush(context.Context) error { return nil }
func (s *logSink) Shutdown(context.Context) error   { return nil }

func newLogExporter(
	t *testing.T, dest privacy.Destination, level privacy.Level,
) (*privacy.PolicyLogExporter, *logSink) {
	t.Helper()
	sink := &logSink{}
	return privacy.NewPolicyLogExporter(sink, privacy.ExporterOptions{
		Policy: starterPolicy(t), Destination: dest, Level: level,
		Scrubber: privacy.NewScrubber(privacy.WithMaxLen(512)),
	}), sink
}

// emitLogs writes three records: a plain log line, a crash event (error) and
// an unclean-exit event (warn).
func emitLogs(t *testing.T, exp *privacy.PolicyLogExporter, res *sdkresource.Resource) {
	t.Helper()
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)), sdklog.WithResource(res))
	t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })
	l := lp.Logger("omniview.test")
	ctx := context.Background()

	var plain log.Record
	plain.SetSeverity(log.SeverityInfo)
	plain.SetBody(attribute.StringValue("synced pods for alice@example.com in /Users/alice/.kube/config"))
	plain.AddAttributes(
		attribute.String("omniview.connection.ref", "0123456789abcdef"),
		attribute.String("omniview.resource.name", "api-7f9"),
		attribute.String("host.name", "alices-macbook"),
		attribute.String("random.key", "x"),
	)
	l.Emit(ctx, plain)

	var crash log.Record
	crash.SetEventName("plugin.crash")
	crash.SetSeverity(log.SeverityError)
	crash.SetBody(attribute.StringValue("plugin kubernetes panicked on context prod-admin"))
	crash.AddAttributes(
		attribute.String("omniview.plugin.id", "kubernetes"),
		attribute.String("omniview.exit_class", "panic"),
		attribute.String("omniview.install.id", "3f2a9c1e"),
		attribute.String("random.key", "x"),
	)
	l.Emit(ctx, crash)

	var exit log.Record
	exit.SetEventName("app.unclean_exit")
	exit.SetSeverity(log.SeverityWarn)
	exit.AddAttributes(attribute.String("omniview.exit_class", "killed"))
	l.Emit(ctx, exit)
}

func recordAttrs(r sdklog.Record) map[string]attribute.Value {
	m := map[string]attribute.Value{}
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		m[string(kv.Key)] = kv.Value
		return true
	})
	return m
}

func eventNames(rs []sdklog.Record) []string {
	var n []string
	for _, r := range rs {
		n = append(n, r.EventName())
	}
	return n
}

func TestPolicyLogExporterUpload(t *testing.T) {
	exp, sink := newLogExporter(t, privacy.DestUpload, privacy.LevelAll)
	emitLogs(t, exp, exp.FilterResource(testResource()))

	if got := eventNames(sink.got); len(got) != 2 || got[0] != "plugin.crash" || got[1] != "app.unclean_exit" {
		t.Fatalf("uploaded %v, want the two events only", got)
	}
	crash := sink.got[0]
	if b := crash.Body(); b.Type() != attribute.EMPTY {
		t.Errorf("body uploaded: %q", b.String())
	}
	a := recordAttrs(crash)
	if _, ok := a["omniview.install.id"]; ok {
		t.Fatal("install id reached an uploaded log record")
	}
	if _, ok := a["random.key"]; ok {
		t.Error("undeclared key uploaded")
	}
	if a["omniview.exit_class"].AsString() != "panic" || a["omniview.plugin.id"].AsString() != "kubernetes" {
		t.Errorf("declared attributes lost: %v", a)
	}
	if crash.Resource().Set().HasValue("omniview.install.id") || crash.Resource().Set().HasValue("host.name") {
		t.Error("resource carries ids on upload")
	}
}

func TestPolicyLogExporterUploadLevels(t *testing.T) {
	for level, want := range map[privacy.Level]int{
		privacy.LevelOff: 0, privacy.LevelLocal: 0, privacy.LevelCrash: 0, privacy.LevelError: 1, privacy.LevelAll: 2,
	} {
		exp, sink := newLogExporter(t, privacy.DestUpload, level)
		emitLogs(t, exp, exp.FilterResource(testResource()))
		if len(sink.got) != want {
			t.Errorf("level %s uploaded %v, want %d records", level, eventNames(sink.got), want)
		}
	}
}

func TestPolicyLogExporterLocalKeepsLines(t *testing.T) {
	exp, sink := newLogExporter(t, privacy.DestLocal, privacy.LevelOff)
	emitLogs(t, exp, exp.FilterResource(testResource()))
	if len(sink.got) != 3 {
		t.Fatalf("local kept %d records at off, want 3", len(sink.got))
	}
	plain := sink.got[0]
	if b := plain.Body().AsString(); b == "" || b != "synced pods for alice@example.com in /Users/alice/.kube/config" {
		t.Errorf("local body changed: %q", b)
	}
	a := recordAttrs(plain)
	if _, ok := a["host.name"]; ok {
		t.Error("forbidden key kept locally")
	}
	for _, k := range []string{"omniview.resource.name", "random.key", "omniview.connection.ref"} {
		if _, ok := a[k]; !ok {
			t.Errorf("local line lost %s", k)
		}
	}
	if !plain.Resource().Set().HasValue("omniview.install.id") {
		t.Error("local resource lost the install id")
	}
}

func TestPolicyLogExporterBundle(t *testing.T) {
	exp, sink := newLogExporter(t, privacy.DestBundle, privacy.LevelOff)
	emitLogs(t, exp, exp.FilterResource(testResource()))
	if len(sink.got) != 3 {
		t.Fatalf("bundle kept %d records, want 3", len(sink.got))
	}
	plain := sink.got[0]
	body := plain.Body().AsString()
	for _, leak := range []string{"alice@example.com", "/Users/alice"} {
		if contains(body, leak) {
			t.Errorf("bundle body kept %q: %q", leak, body)
		}
	}
	a := recordAttrs(plain)
	if _, ok := a["omniview.connection.ref"]; !ok {
		t.Error("bundle lost the connection ref")
	}
	for _, k := range []string{"omniview.resource.name", "random.key", "host.name"} {
		if _, ok := a[k]; ok {
			t.Errorf("bundle kept %s", k)
		}
	}
}

func TestPolicyLogExporterDropsUnfilteredResource(t *testing.T) {
	exp, sink := newLogExporter(t, privacy.DestUpload, privacy.LevelAll)
	emitLogs(t, exp, testResource())
	if len(sink.got) != 0 {
		t.Fatalf("uploaded %d records under a resource with host.name", len(sink.got))
	}
	if st := exp.Stats(); st.RecordsUnfiltered != 3 {
		t.Errorf("RecordsUnfiltered = %d, want 3", st.RecordsUnfiltered)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// A log record's scope cannot be rewritten, so records from a logger with
// scope attributes never leave the machine; clean records still do.
func TestPolicyLogExporterDropsScopedRecordsThatLeave(t *testing.T) {
	for _, dest := range []privacy.Destination{privacy.DestUpload, privacy.DestBundle, privacy.DestLocal} {
		exp, sink := newLogExporter(t, dest, privacy.LevelAll)
		lp := sdklog.NewLoggerProvider(
			sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)),
			sdklog.WithResource(exp.FilterResource(testResource())),
		)
		t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })
		scoped := lp.Logger("omniview.test", log.WithInstrumentationAttributes(attribute.String("host.name", "private-host")))
		clean := lp.Logger("omniview.test")
		for _, l := range []log.Logger{scoped, clean} {
			var r log.Record
			r.SetEventName("plugin.crash")
			r.SetSeverity(log.SeverityError)
			r.AddAttributes(attribute.String("omniview.plugin.id", "kubernetes"))
			l.Emit(context.Background(), r)
		}
		want := 1
		if dest == privacy.DestLocal {
			want = 2
		}
		if len(sink.got) != want {
			t.Fatalf("%v: %d records reached the exporter, want %d", dest, len(sink.got), want)
		}
		if dest != privacy.DestLocal {
			if n := sink.got[0].InstrumentationScope().Attributes; n.Len() != 0 {
				t.Errorf("%v: scope attributes reached the exporter", dest)
			}
		}
	}
}
