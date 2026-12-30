package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/r2real/simple"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

const pluginID = "r2real"

type client struct {
	url  string
	http *http.Client
}

func (c *client) do(
	ctx context.Context,
	method, path string,
	header map[string]string,
	body any,
	into any,
) (int, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	if os.Getenv("R2_HIDDEN_REPEAT") == "" {
		req.GetBody = nil // Switches off the hidden repeat of net/http.
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if into != nil && res.StatusCode < 300 {
		err = json.NewDecoder(res.Body).Decode(into)
	}
	return res.StatusCode, err
}

func record(i item) resourcev2.Record {
	raw, _ := json.Marshal(i)
	body, _ := resourcev2.JSONToValue(raw)
	return resourcev2.Record{
		Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{ID: i.ID}}, Body: body,
		Representation: representation, Coverage: resourcev2.Coverage{Kind: "complete"},
	}
}

//nolint:gochecknoglobals // A value, read-only.
var representation = resourcev2.Representation{ID: "native", Revision: "1"}

const againMs = 200

// input is what the form of the experiment asks for.
type input struct {
	Text  string `json:"text"`
	DurMS int64  `json:"durMs"`
	Mark  bool   `json:"mark"`  // The backend keeps a mark.
	Blind bool   `json:"blind"` // The answer has no handle.
	Key   bool   `json:"key"`
	Heavy int    `json:"heavy"` // Bytes of the record in each report.
}

type handle struct {
	Job   string `json:"job"`
	Heavy int    `json:"heavy,omitempty"`
}

func (h handle) seal() resourcev2.Handle {
	raw, _ := json.Marshal(h)
	v, _ := strconv.Atoi(pluginVersion)
	return resourcev2.Handle{Format: uint32(v), Data: raw} //nolint:gosec // The build gives 1 or 2.
}

func create(ctx context.Context, c *client, r resourcev2.WriteRequest) (resourcev2.RunReport, error) {
	var in input
	_ = json.Unmarshal([]byte(r.Input.Map["json"].String), &in)
	if in.Text == "" {
		return resourcev2.RunReport{}, resourcev2.Refuse(
			"INVALID_REQUEST",
			"Text is needed",
			map[string]string{"/text": "is empty"},
		)
	}
	header := map[string]string{"X-Run": r.RunID}
	if in.Mark {
		header["X-Mark"] = r.RunID
	}
	if in.Key {
		header["Idempotency-Key"] = r.RunID
	}
	fault("plugin before backend")
	var made item
	code, err := c.do(ctx, "POST", "/items", header, map[string]any{"text": in.Text, "durMs": in.DurMS}, &made)
	fault("plugin after backend")
	switch {
	case err != nil:
		return resourcev2.RunReport{}, err
	case code >= http.StatusBadRequest && code < http.StatusInternalServerError:
		return resourcev2.RunReport{}, resourcev2.Refuse("INVALID_REQUEST", "The backend refused it")
	case code >= http.StatusInternalServerError:
		return resourcev2.RunReport{}, fmt.Errorf("backend: %d", code)
	case made.Job == "":
		return resourcev2.Stored(record(made)), nil
	}
	out := going(made, handle{Job: made.Job, Heavy: in.Heavy})
	if in.Blind {
		out.Handle = resourcev2.Handle{}
	}
	return out, nil
}

func going(i item, h handle) resourcev2.RunReport {
	r := record(i)
	s := resourcev2.RunStatus{
		AgainMS:  againMs,
		Effect:   resourcev2.EffectSome,
		RunFacts: resourcev2.RunFacts{Reference: &r.Reference},
	}
	if h.Heavy > 0 {
		r.Body = resourcev2.Value{
			Kind: "map",
			Map:  map[string]resourcev2.Value{"pad": {Kind: kindString, String: strings.Repeat("x", h.Heavy)}},
		}
		s.Record = &r
	}
	return resourcev2.Going(h.seal(), s)
}

func observe(ctx context.Context, c *client, r resourcev2.RunRef) (resourcev2.RunReport, error) {
	fault("plugin while looking")
	mine, _ := strconv.Atoi(pluginVersion)
	if int(r.Handle.Format) > mine {
		return resourcev2.RunReport{}, resourcev2.NewError("UNSUPPORTED", "A later version wrote this handle.")
	}
	var h handle
	_ = json.Unmarshal(r.Handle.Data, &h)
	var items []item
	switch code, err := c.do(ctx, "GET", "/items", nil, nil, &items); {
	case err != nil:
		return resourcev2.RunReport{}, err
	case code == http.StatusUnauthorized:
		return resourcev2.RunReport{}, resourcev2.NewError("UNAUTHORIZED", "The login ended.")
	case code >= http.StatusMultipleChoices:
		return resourcev2.RunReport{}, fmt.Errorf("backend: %d", code)
	}
	for _, i := range items {
		if i.Mark != r.RunID && (h.Job == "" || i.Job != h.Job) {
			continue
		}
		if i.Job != "" && time.Now().UnixMilli() < i.ReadyAt {
			h.Job = i.Job
			return going(i, h), nil
		}
		return resourcev2.Stored(record(i)), nil
	}
	return resourcev2.CannotTell(), nil
}

func servePlugin() {
	url := os.Getenv("R2_BACKEND")
	cfg := resourcev2.Config[client]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{
				Provider: pluginID, Revision: "v" + pluginVersion, Coverage: resourcev2.Coverage{Kind: "complete"},
				Types: []resourcev2.ResourceType{{
					Type: "item", DisplayName: "Item", Representations: []resourcev2.Representation{representation},
					DefaultRepresentation: "native",
					Capabilities: []resourcev2.Capability{
						{Operation: resourcev2.OperationCreate, Scope: resourcev2.QueryScope{}},
					},
				}},
			}, nil
		},
		Lifecycle: &resourcev2.Lifecycle[client]{
			LoadConnections: func(context.Context) ([]types.Connection, error) {
				return []types.Connection{{ID: connectionID}}, nil
			},
			CreateClient: func(context.Context, types.Connection) (*client, error) {
				return &client{url: url, http: &http.Client{Transport: &http.Transport{}}}, nil
			},
			DestroyClient: func(context.Context, *client) error { return nil },
			Reached: func(ctx context.Context, c *client) (string, error) {
				var place string
				fault("plugin while asked for the account")
				code, err := c.do(ctx, "GET", "/account", nil, nil, &place)
				if err == nil && code != http.StatusOK {
					err = fmt.Errorf("backend: %d", code)
				}
				return place, err
			},
		},
		Registrations: []resourcev2.Registration[client]{{
			Type: "item", Create: create, ObserveRun: observe,
			CreateFacts: resourcev2.CreateFacts{
				Naming:      resourcev2.NamedByBackend,
				Overwrites:  resourcev2.No,
				AnswersOnce: resourcev2.No,
				Effects:     resourcev2.NoEffects(),
			},
		}},
	}
	switch lost {
	case "Create":
		cfg.Registrations[0].Create = nil
	case "ObserveRun":
		cfg.Registrations[0].ObserveRun = nil
	case "Reached":
		cfg.Lifecycle.Reached, cfg.Registrations[0].ObserveRun = nil, nil
	}
	p, err := resourcev2.NewController(cfg)
	if err != nil {
		panic(err)
	}
	served := sdk.NewPlugin(sdk.PluginOpts{ID: pluginID})
	if os.Getenv("R2_SIMPLE") != "" {
		notes, failed := resourcev2.NewController(simple.Config(simple.HTTP{URL: url}))
		if failed != nil {
			panic(failed)
		}
		sdk.RegisterResourcePlugin(served, notes)
	} else {
		sdk.RegisterResourcePlugin(served, p)
	}
	served.Serve()
}
