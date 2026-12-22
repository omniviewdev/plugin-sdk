package signals_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The targets run their seeds as ordinary tests, so a plain `go test` holds every decoder to what it says. A longer
// run is by hand, for each target, in a container of two CPUs:
//
//	go test ./pkg/signals -run '^$' -fuzz '^FuzzDecodeQueryRequest$' -fuzztime 60s
//	go test ./pkg/signals -run '^$' -fuzz '^FuzzDecodeOpenInput$' -fuzztime 60s
//	go test ./pkg/signals -run '^$' -fuzz '^FuzzDecodeOpenOutput$' -fuzztime 60s
//	go test ./pkg/signals -run '^$' -fuzz '^FuzzDecodeCatalogAndResponse$' -fuzztime 60s
//	go test ./pkg/signals -run '^$' -fuzz '^FuzzDecodeConfigure$' -fuzztime 60s
//
// Each holds two things for every input. The decoders never panic, and a message that is admitted, decoded and valid
// is the value that Go writes again with the same meaning: what a provider's Validate accepts is never refused by the
// raw wire of the other side.

func wireSeeds(f *testing.F, roots ...string) [][]byte {
	f.Helper()
	var seeds [][]byte
	for _, tc := range wireGoldens() {
		for _, root := range roots {
			if tc.root != root {
				continue
			}
			data, err := os.ReadFile(filepath.Join(wireGoldenDir, tc.name+".pb"))
			require.NoError(f, err)
			seeds = append(seeds, data)
		}
	}
	require.NotEmpty(f, seeds)
	return seeds
}

// decoded admits the bytes and reads them into the message, and reports whether both worked.
func decoded(t *testing.T, root string, data []byte, m proto.Message) bool {
	t.Helper()
	if admit(root, data) != nil {
		return false
	}
	return proto.Unmarshal(data, m) == nil
}

// again requires that a message that Go wrote is admitted on the raw wire. A nil message is a payload that was not
// valid, which is not written.
func again(t *testing.T, root string, m proto.Message) {
	t.Helper()
	if m == nil {
		return
	}
	require.NoError(t, admit(root, marshal(t, m)), "a valid value is never refused by the raw wire")
}

func FuzzDecodeQueryRequest(f *testing.F) {
	for _, seed := range wireSeeds(f, "QueryRequest") {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var m signalspb.QueryRequest
		if !decoded(t, "QueryRequest", data, &m) {
			return
		}
		request, err := signals.QueryRequestFromProto(&m)
		if err != nil || request.Validate() != nil {
			return
		}
		again(t, "QueryRequest", request.ToProto())
		back, err := signals.QueryRequestFromProto(request.ToProto())
		require.NoError(t, err)
		require.Equal(t, request, back)
	})
}

// rewrapInput reads the payload of a message of the host and, when it is valid, returns the message that makes it
// again.
func rewrapInput(m *signalspb.OpenInput) proto.Message {
	switch in := m.GetInput().(type) {
	case *signalspb.OpenInput_Open:
		if open, err := signals.OpenRequestFromProto(in.Open); err == nil && open.Validate() == nil {
			return &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Open{Open: open.ToProto()}}
		}
	case *signalspb.OpenInput_Update:
		if s, err := signals.SelectionFromProto(in.Update.GetSelection()); err == nil && s.Validate() == nil {
			update := &signalspb.UpdateInput{Call: 1, Selection: s.ToProto()}
			return &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Update{Update: update}}
		}
	case *signalspb.OpenInput_ListSources:
		if r, err := signals.SourcesRequestFromProto(in.ListSources.GetRequest()); err == nil && r.Validate() == nil {
			list := &signalspb.ListSourcesInput{Call: 1, Request: r.ToProto()}
			return &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_ListSources{ListSources: list}}
		}
	case *signalspb.OpenInput_ListFacetValues:
		if r, err := signals.FacetValuesRequestFromProto(in.ListFacetValues.GetRequest()); err == nil && r.Validate() == nil {
			list := &signalspb.ListFacetValuesInput{Call: 1, Request: r.ToProto()}
			return &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_ListFacetValues{ListFacetValues: list}}
		}
	}
	return nil
}

func FuzzDecodeOpenInput(f *testing.F) {
	for _, seed := range wireSeeds(f, "OpenInput") {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var m signalspb.OpenInput
		if decoded(t, "OpenInput", data, &m) {
			again(t, "OpenInput", rewrapInput(&m))
		}
	})
}

// rewrapOutput is rewrapInput for what a plugin sends. A stream frame is checked against the tables of its session,
// which a decoder does not have, so it is only decoded.
func rewrapOutput(m *signalspb.OpenOutput) proto.Message {
	wrap := func(output *signalspb.OpenOutput) proto.Message {
		output.Session = 1
		return output
	}
	switch out := m.GetOutput().(type) {
	case *signalspb.OpenOutput_Frame:
		if frame, err := signals.FromProto(out.Frame); err == nil {
			return wrap(&signalspb.OpenOutput{Output: &signalspb.OpenOutput_Frame{Frame: frame.ToProto()}})
		}
	case *signalspb.OpenOutput_Event:
		if event, err := signals.SessionEventFromProto(out.Event); err == nil && event.Validate() == nil {
			return wrap(&signalspb.OpenOutput{Output: &signalspb.OpenOutput_Event{Event: event.ToProto()}})
		}
	case *signalspb.OpenOutput_ListSources:
		if page, err := signals.SourcePageFromProto(out.ListSources.GetPage()); err == nil && page.Validate() == nil {
			result := &signalspb.ListSourcesOutput_Page{Page: page.ToProto()}
			list := &signalspb.ListSourcesOutput{Call: 1, Result: result}
			return wrap(&signalspb.OpenOutput{Output: &signalspb.OpenOutput_ListSources{ListSources: list}})
		}
	case *signalspb.OpenOutput_ListFacetValues:
		if page, err := signals.FacetValuePageFromProto(out.ListFacetValues.GetPage()); err == nil && page.Validate() == nil {
			result := &signalspb.ListFacetValuesOutput_Page{Page: page.ToProto()}
			list := &signalspb.ListFacetValuesOutput{Call: 1, Result: result}
			return wrap(&signalspb.OpenOutput{Output: &signalspb.OpenOutput_ListFacetValues{ListFacetValues: list}})
		}
	}
	return nil
}

func FuzzDecodeOpenOutput(f *testing.F) {
	for _, seed := range wireSeeds(f, "OpenOutput") {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var m signalspb.OpenOutput
		if decoded(t, "OpenOutput", data, &m) {
			again(t, "OpenOutput", rewrapOutput(&m))
		}
	})
}

// What Configure carries in both directions. A response is valid only for a request, so each golden request is held
// against what is decoded.
func FuzzDecodeConfigure(f *testing.F) {
	for _, seed := range wireSeeds(f, "ConfigureRequest", "ConfigureResponse") {
		f.Add(seed)
	}
	var requests []signals.ConfigureRequest
	for _, seed := range wireSeeds(f, "ConfigureRequest") {
		var m signalspb.ConfigureRequest
		require.NoError(f, proto.Unmarshal(seed, &m))
		request, err := signals.ConfigureRequestFromProto(&m)
		require.NoError(f, err)
		requests = append(requests, request)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var request signalspb.ConfigureRequest
		if decoded(t, "ConfigureRequest", data, &request) {
			if r, err := signals.ConfigureRequestFromProto(&request); err == nil && r.Validate() == nil {
				again(t, "ConfigureRequest", r.ToProto())
			}
		}
		var response signalspb.ConfigureResponse
		if decoded(t, "ConfigureResponse", data, &response) {
			r, err := signals.ConfigureResponseFromProto(&response)
			if err != nil {
				return
			}
			for _, asked := range requests {
				if r.Validate(asked) == nil {
					again(t, "ConfigureResponse", r.ToProto())
				}
			}
		}
	})
}

// A response and a catalog are decoded the same way, and what they hold that is valid is admitted again.
func FuzzDecodeCatalogAndResponse(f *testing.F) {
	for _, seed := range wireSeeds(f, "Catalog", "QueryResponse") {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var catalog signalspb.Catalog
		if decoded(t, "Catalog", data, &catalog) {
			if c, err := signals.CatalogFromProto(&catalog); err == nil && c.Validate() == nil {
				again(t, "Catalog", c.ToProto())
			}
		}
		var response signalspb.QueryResponse
		if decoded(t, "QueryResponse", data, &response) {
			if r, err := signals.QueryResponseFromProto(&response); err == nil && r.Validate() == nil {
				again(t, "QueryResponse", r.ToProto())
			}
		}
	})
}
