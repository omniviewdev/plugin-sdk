package signals_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func configureRequestGolden(name string, want signals.ConfigureRequest) wireGolden {
	return wireGolden{
		name: name, root: "ConfigureRequest",
		empty: func() proto.Message { return new(signalspb.ConfigureRequest) },
		build: func(testing.TB) proto.Message { return want.ToProto() },
		rebuild: func(t testing.TB, m proto.Message) proto.Message {
			return through(t, as[*signalspb.ConfigureRequest](t, m), want,
				signals.ConfigureRequestFromProto, signals.ConfigureRequest.ToProto)
		},
	}
}

func configureResponseGolden(
	name string, request signals.ConfigureRequest, want signals.ConfigureResponse,
) wireGolden {
	return wireGolden{
		name: name, root: "ConfigureResponse",
		empty: func() proto.Message { return new(signalspb.ConfigureResponse) },
		build: func(testing.TB) proto.Message { return want.ToProto() },
		rebuild: func(t testing.TB, m proto.Message) proto.Message {
			got, err := signals.ConfigureResponseFromProto(as[*signalspb.ConfigureResponse](t, m))
			require.NoError(t, err)
			require.NoError(t, got.Validate(request))
			require.Equal(t, want, got)
			return got.ToProto()
		},
	}
}

func configureGoldens() []wireGolden {
	saved := datasource(func(d *signals.Datasource) { d.CredentialSlot = "bearer" })
	op := configureWith
	settings := op(func(r *signals.ConfigureRequest) { r.Settings = &signals.ReadSettings{} })
	list := op(func(r *signals.ConfigureRequest) { r.List = &signals.ListDatasources{} })
	save := op(func(r *signals.ConfigureRequest) { r.Save = &saved })
	remove := op(func(r *signals.ConfigureRequest) { r.Delete = &signals.DeleteDatasource{ID: "d1"} })
	try := op(func(r *signals.ConfigureRequest) { r.Test = &saved })
	discover := discovery(func(d *signals.DiscoverRequest) {
		d.Datasource, d.Matchers = "d1", []signals.Label{{Key: "namespace", Value: "default"}}
	})
	look := preview(func(p *signals.PreviewRequest) { p.Datasource = "d1" })
	form, typed := testForm(), typedForm()
	tryByID := op(func(r *signals.ConfigureRequest) { r.Test = &signals.Datasource{ID: "d1"} })
	typedSaved := datasource(func(d *signals.Datasource) { d.Type = "prometheus" })
	saveTyped := op(func(r *signals.ConfigureRequest) { r.Save = &typedSaved })
	return []wireGolden{
		configureRequestGolden("configure-save-typed", saveTyped),
		configureResponseGolden("configured-types", settings, signals.ConfigureResponse{Settings: &typed}),
		configureResponseGolden("configured-findings", try, testedResult(nil)),
		configureResponseGolden("configured-choices", tryByID, testedResult(func(r *signals.TestResult) {
			r.Choices = &signals.TestChoices{
				Field: "note", Choices: []signals.TestChoice{{Value: "uid1", Name: "Prometheus prod"}}, More: true,
			}
		})),
		configureRequestGolden("configure-settings", settings),
		configureRequestGolden("configure-list", list),
		configureRequestGolden("configure-save", save),
		configureRequestGolden("configure-delete", remove),
		configureRequestGolden("configure-test", try),
		configureRequestGolden("configure-discover", discover),
		configureRequestGolden("configure-preview", look),
		configureResponseGolden("configured-settings", settings, signals.ConfigureResponse{Settings: &form}),
		configureResponseGolden("configured-list", list, signals.ConfigureResponse{
			List: &signals.DatasourceList{Datasources: []signals.Datasource{saved}},
		}),
		configureResponseGolden("configured-save", save, signals.ConfigureResponse{Saved: &saved}),
		configureResponseGolden("configured-delete", remove, signals.ConfigureResponse{Deleted: &signals.Deleted{}}),
		configureResponseGolden("configured-test", try, signals.ConfigureResponse{Test: &signals.TestResult{
			Issues: []signals.SettingIssue{{Field: "url", Code: signals.IssueUnreachable}},
		}}),
		configureResponseGolden("configured-discover", discover, signals.ConfigureResponse{
			Discover: &signals.DiscoverResult{Values: []string{"api-1", "api-2"}, Truncated: true},
		}),
		configureResponseGolden("configured-preview", look, signals.ConfigureResponse{
			Preview: &signals.QueryResponse{Frames: []signals.Frame{
				signals.NoData(signals.KindSeries, signals.StatusMissing, "no series"),
			}},
		}),
	}
}
