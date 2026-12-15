package action_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

// A descriptor that declares no preview keeps the bytes, the size and the digest it had before the member existed:
// a pin a host took of it still holds. The digests are those of testdata/descriptors.json on SDK v0.45.0.
func TestDescriptorWithoutPreviewKeepsItsDigest(t *testing.T) {
	golden, err := os.ReadFile("testdata/descriptors.json")
	require.NoError(t, err)
	var decoded []action.Descriptor
	require.NoError(t, json.Unmarshal(golden, &decoded))
	require.Len(t, decoded, 3)
	for i, want := range []struct {
		id     string
		digest string
		size   int
	}{
		{"inspect", "ca54f460fd0789217e94b07d46ce7fd4a1ccb15bdd568cc19b142ad0f51db839", 112},
		{"drain", "bd6e6618c6df3209fb9dc5e860fab8e4806a153b306ea98bc233e311d18ccdb7", 1492},
		{"lookup", "9d84a6ef954f4b1fc4101ae50839850eb2a2f215186db4599b3ffe9f023abeed", 256},
	} {
		d := decoded[i]
		require.Equal(t, want.id, d.ID)
		digest, digestErr := action.DescriptorDigest(d)
		require.NoError(t, digestErr)
		require.Equal(t, want.digest, digest, want.id)
		size, sizeErr := action.DescriptorJSONSize(d)
		require.NoError(t, sizeErr)
		require.Equal(t, want.size, size, want.id)
		encoded, marshalErr := json.Marshal(d)
		require.NoError(t, marshalErr)
		require.NotContains(t, string(encoded), `"preview"`, want.id)
	}
}

func TestDescriptorPreviewGolden(t *testing.T) {
	expected := []action.Descriptor{
		{
			ID: "scale", Label: "Scale", Description: "Set the replica count.", Icon: "scale",
			Scope: action.ScopeInstance, Effect: action.EffectWrite,
			ParamsSchema: &action.Schema{
				Properties: map[string]action.SchemaProperty{
					"replicas": {Type: action.SchemaInteger, Minimum: action.Number("0")},
				},
				Required:             []string{"replicas"},
				AdditionalProperties: new(false),
			},
			Idempotent: true, Preview: action.PreviewDryRun,
		},
		{
			ID: "remove", Label: "Remove", Description: "Remove the object.", Icon: "trash",
			Scope: action.ScopeInstance, Effect: action.EffectDestructive,
			Confirmation:    &action.Confirmation{Title: "Remove {name}?", Message: "The object is deleted.", Label: "Remove"},
			DeadlineSeconds: 30, Bulk: true, Preview: action.PreviewDryRun,
		},
		{ID: "sync", Label: "Sync", Scope: action.ScopeConnection, Effect: action.EffectWrite, Preview: action.PreviewDryRun},
	}
	golden, err := os.ReadFile("testdata/descriptors_preview.json")
	require.NoError(t, err)
	var decoded []action.Descriptor
	require.NoError(t, json.Unmarshal(golden, &decoded))
	require.Equal(t, expected, decoded)
	require.NoError(t, action.ValidateCatalog(decoded))

	encoded, err := json.Marshal(expected)
	require.NoError(t, err)
	require.Equal(t, exactJSONValue(t, golden), exactJSONValue(t, encoded))

	for i, want := range []struct {
		digest string
		size   int
	}{
		{"200d87ad67cf11771f1ac238472a7b44c8d2617497bad6deec0c60c524bb0433", 318},
		{"7d3d4449b4a60d55f38a8f0c741592f928b0c88d2c1f492a47bbb510f0482819", 288},
		{"a0485c0822756407c703c59b35833ec7e9e36177b7071fa3645f5996095fb3c8", 130},
	} {
		digest, digestErr := action.DescriptorDigest(decoded[i])
		require.NoError(t, digestErr)
		require.Equal(t, want.digest, digest, decoded[i].ID)
		raw, marshalErr := json.Marshal(decoded[i])
		require.NoError(t, marshalErr)
		require.Len(t, raw, want.size, decoded[i].ID)
		size, sizeErr := action.DescriptorJSONSize(decoded[i])
		require.NoError(t, sizeErr)
		require.Equal(t, want.size, size, "the footprint counts the preview member: %s", decoded[i].ID)
	}
}

func TestDescriptorPreviewIsPartOfThePin(t *testing.T) {
	plain := action.Descriptor{ID: "scale", Scope: action.ScopeInstance, Effect: action.EffectWrite}
	previewed := plain
	previewed.Preview = action.PreviewDryRun
	before, err := action.DescriptorDigest(plain)
	require.NoError(t, err)
	after, err := action.DescriptorDigest(previewed)
	require.NoError(t, err)
	require.NotEqual(t, before, after, "a plugin that starts to declare a preview changes the pin of its action")
	require.Equal(t, previewed, previewed.Clone())
}

func TestValidateDescriptorPreview(t *testing.T) {
	write := func() action.Descriptor {
		return action.Descriptor{
			ID: "scale", Scope: action.ScopeInstance, Effect: action.EffectWrite, Preview: action.PreviewDryRun,
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*action.Descriptor)
		valid  bool
	}{
		{"finite write", func(*action.Descriptor) {}, true},
		{"no preview", func(d *action.Descriptor) { d.Preview = "" }, true},
		{"destructive with confirmation", func(d *action.Descriptor) {
			d.Effect, d.Confirmation = action.EffectDestructive, confirmationFixture()
		}, true},
		{"type scope", func(d *action.Descriptor) { d.Scope = action.ScopeType }, true},
		{"connection scope", func(d *action.Descriptor) { d.Scope = action.ScopeConnection }, true},
		{"plugin scope", func(d *action.Descriptor) { d.Scope = action.ScopePlugin }, true},
		{"bulk", func(d *action.Descriptor) { d.Bulk = true }, true},
		{"streaming", func(d *action.Descriptor) { d.Streaming = true }, false},
		{"streaming with cancellation", func(d *action.Descriptor) {
			d.Streaming, d.Cancellation = true, action.CancellationStop
		}, false},
		{"read", func(d *action.Descriptor) { d.Effect = action.EffectRead }, false},
		{"open-ui", func(d *action.Descriptor) { d.Effect = action.EffectOpenUI }, false},
		{"unknown mode", func(d *action.Descriptor) { d.Preview = "preview" }, false},
		{"spelling of the mode", func(d *action.Descriptor) { d.Preview = "dry-run" }, false},
		{"case of the mode", func(d *action.Descriptor) { d.Preview = "dryrun" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := write()
			tc.mutate(&d)
			require.Equal(t, tc.valid, action.Validate(d) == nil)
			_, err := action.DescriptorDigest(d)
			require.Equal(t, tc.valid, err == nil)
			if !tc.valid {
				return
			}
			raw, err := json.Marshal(d)
			require.NoError(t, err)
			var back action.Descriptor
			require.NoError(t, json.Unmarshal(raw, &back))
			require.Equal(t, d, back)
		})
	}
}

func TestDescriptorPreviewDecodeRefusals(t *testing.T) {
	member := func(body string) string {
		return `{"id":"a","scope":"instance","streaming":false,"effect":"write",` + body + `}`
	}
	for _, tc := range []struct{ name, raw string }{
		{"null preview", member(`"preview":null`)},
		{"numeric preview", member(`"preview":1`)},
		{"flag preview", member(`"preview":true`)},
		{"object preview", member(`"preview":{"mode":"dryRun"}`)},
		{"unknown mode", member(`"preview":"private-marker"`)},
		{"case of the member", member(`"Preview":"dryRun"`)},
		{"duplicate preview", member(`"preview":"dryRun","preview":"dryRun"`)},
		{"preview on a stream", `{"id":"a","scope":"instance","streaming":true,"effect":"write","preview":"dryRun"}`},
		{"preview on a read", `{"id":"a","scope":"instance","streaming":false,"effect":"read","preview":"dryRun"}`},
		{"preview on open-ui", `{"id":"a","scope":"instance","streaming":false,"effect":"open-ui","preview":"dryRun"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := validDescriptor()
			d := original
			err := json.Unmarshal([]byte(tc.raw), &d)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-marker")
			require.Equal(t, original, d)
		})
	}
	var ok action.Descriptor
	require.NoError(t, json.Unmarshal([]byte(member(`"preview":"dryRun"`)), &ok))
	require.Equal(t, action.PreviewDryRun, ok.Preview)
	// The empty mode is the absence of a preview, as an empty cancellation is of a cancellation.
	var none action.Descriptor
	require.NoError(t, json.Unmarshal([]byte(member(`"preview":""`)), &none))
	require.Empty(t, none.Preview)
}
