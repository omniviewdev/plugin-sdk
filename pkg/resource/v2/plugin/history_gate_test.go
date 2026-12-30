package plugin

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

const v037Announces = "scopeValuesWatch,derivedFacts,environmentIdentity,historyDeclarations,actionCancellation"

// thisSDKAnnounces is what Client announces on every call: every extension trait
// this SDK's host side understands.
const thisSDKAnnounces = beforeConditionsWithoutStatusAnnounces +
	",conditionsWithoutStatus,deletesContents,sessionProgress,typePlural,actionAgentOnly,actionReversedBy" +
	",startRefusal,connectionWait,streamWriteProof,connectionClientId,leavingField,actionFormPaths,writes"

// withDuties is what the client of a host announces that does all that a feature can ask of it.
const withDuties = thisSDKAnnounces + ",activityRun,actionFormHints,connectionTarget"

// beforeConditionsWithoutStatusAnnounces is what the client of SDK v0.70.0 announces: every trait of this SDK but
// conditions that have no status member.
const beforeConditionsWithoutStatusAnnounces = beforeCatalogUnreadAnnounces + ",catalogUnread"

// beforeCatalogUnreadAnnounces is what the client of SDK v0.67.0 announces: every trait of this SDK but the types a
// catalog could not read.
const beforeCatalogUnreadAnnounces = beforeConnectionFormerIDsAnnounces + ",connectionFormerIds"

// beforeConnectionFormerIDsAnnounces is what the client of SDK v0.66.0 announces: every trait of this SDK but the
// former ids of a connection.
const beforeConnectionFormerIDsAnnounces = beforeConnectionSignInAnnounces + ",connectionSignIn"

// beforeConnectionSignInAnnounces is what a client announces that does not read how a connection signs in.
const beforeConnectionSignInAnnounces = beforeActionRevisionAnnounces + ",actionRevision"

// beforeActionRevisionAnnounces is what the client of SDK v0.65.0 announces: every trait of this SDK but the revision
// of an action.
const beforeActionRevisionAnnounces = beforeAgentValuesAnnounces + ",agentValues"

// beforeAgentValuesAnnounces is what the client of SDK v0.64.0 announces: every trait of this SDK but what agents may
// read.
const beforeAgentValuesAnnounces = beforeStatusConditionsAnnounces + ",statusConditions"

// beforeStatusConditionsAnnounces is what the client of SDK v0.62.0 announces: every trait of this SDK but status
// conditions.
const beforeStatusConditionsAnnounces = mutationDryRunAnnounces + ",mutationPatch"

// mutationDryRunAnnounces is what a client announces that has every trait of this SDK but field patches.
const mutationDryRunAnnounces = typePresentationAnnounces + ",mutationDryRun"

// typePresentationAnnounces is what a client announces that has every trait of this SDK but mutation dry runs.
const typePresentationAnnounces = searchMetadataAnnounces + ",typePresentation"

// searchMetadataAnnounces is what a client announces that has every trait of this SDK but type presentation: the
// traits of SDK v0.58.0 and the search metadata.
const searchMetadataAnnounces = v058Announces + ",searchMetadata"

// v058Announces is what the client of SDK v0.58.0, the last release before the search metadata, announces on every
// call.
const v058Announces = v057Announces + ",pointReads"

// v057Announces is what the client of SDK v0.57.0, the last release before point reads, announces on every call.
const v057Announces = v047Announces + ",actionAccess"

// v047Announces is what the client of the SDK before the provider access arm announces on every call.
const v047Announces = v046Announces + ",connectionKeys"

// v046Announces is what the client of SDK v0.46.1, the last release before the keys of a connection, announces on
// every call.
const v046Announces = beforeLinkKeysAnnounces + ",linkKeys"

// v045Announces is what the client of SDK v0.45.0, the last release before the dry-run preview and link keys,
// announces on every call.
const v045Announces = v037Announces + ",preparedActions,actionReceipts"

// beforeLinkKeysAnnounces is what a client that has every trait of this SDK but link keys announces on every call: the
// traits of SDK v0.45.0 and the dry-run preview.
const beforeLinkKeysAnnounces = v045Announces + ",actionPreview"

const (
	// historyField is ResourceType.history on the wire. 13 and 14 carry the derived
	// facts and links, 15 the environment.
	historyField protowire.Number = 16
	// trackField is FactField.track on the wire; 1 to 3 are its name, kind and
	// description.
	trackField protowire.Number = 4
)

// historyCatalog declares a sensitive type, a type that withholds label values and
// a type that declares no policy, each with the same facts (tracked every way and
// once untracked), derived links and an environment, so a test can tell what the
// gate withholds from what it keeps.
func historyCatalog() resourcev2.Catalog {
	descriptor := func(name string, history *resourcev2.HistoryPolicy) resourcev2.ResourceType {
		return resourcev2.ResourceType{
			Type: name, IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations: []resourcev2.Representation{testRepresentation()}, Capabilities: []resourcev2.Capability{},
			Facts: []resourcev2.FactField{
				{Name: "phase", Kind: resourcev2.FactKindString, Track: resourcev2.FactTrackChanges},
				{Name: "restarts", Kind: resourcev2.FactKindNumber, Track: resourcev2.FactTrackLatest},
				{Name: "icon", Kind: resourcev2.FactKindString, Track: resourcev2.FactTrackNone},
				{Name: "kind", Kind: resourcev2.FactKindString},
			},
			Links: []string{resourcev2.LinkRelationOwns},
			Environment: []resourcev2.EnvironmentIdentity{
				{Scheme: "kubernetes.namespace-uid.v1", ID: "cluster-uid", Strength: resourcev2.EnvironmentStrong, Exclusive: true},
			},
			History: history,
		}
	}
	return resourcev2.Catalog{
		Provider: "mixed", Revision: "mixed-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{
			descriptor("cluster/secret", &resourcev2.HistoryPolicy{Sensitive: true}),
			descriptor("cluster/service", &resourcev2.HistoryPolicy{WithholdLabelValues: []string{"owner", "*-hash"}}),
			descriptor("cluster/pod", nil),
		},
	}
}

// factTracks lists the tracking of each fact of an encoded type, "" for a fact
// that carries none on the wire.
func factTracks(t *testing.T, resourceType *resourcepb.ResourceType) []string {
	t.Helper()
	tracks := make([]string, len(resourceType.Facts))
	for i, fact := range resourceType.Facts {
		encoded, err := proto.Marshal(fact)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(fieldNumbers(t, encoded), trackField) {
			tracks[i] = fact.Track
		}
	}
	return tracks
}

// A host that predates history declarations refuses a catalog carrying them, and
// so does a host that reads derived facts without them, so a plugin states them
// only to a host that announced it reads them, whatever else the host announced,
// and the SDK client announces it.
func TestHistoryDeclarationsReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: historyCatalog()}
	s := &server{impl: provider}
	suffix := ",historyDeclarations"
	for _, tc := range []struct {
		name                       string
		announced                  []string
		derived, environment, hist bool
	}{
		{"a host built before extension traits", nil, false, false, false},
		{"a host of SDK v0.30", []string{"scopeValuesWatch,derivedFacts"}, true, false, false},
		{"a host of SDK v0.32", []string{"scopeValuesWatch,derivedFacts,environmentIdentity"}, true, true, false},
		{"a host that announces only history", []string{"historyDeclarations"}, false, false, true},
		{"this SDK's client", []string{thisSDKAnnounces}, true, true, true},
		{"two headers", []string{"derivedFacts", "historyDeclarations"}, true, false, true},
		{"another case", []string{"HISTORYDECLARATIONS"}, false, false, false},
		{"at the cap of 1024 bytes", []string{strings.Repeat("x", 1024-len(suffix)) + suffix}, false, false, true},
		{"a byte over the cap", []string{strings.Repeat("x", 1025-len(suffix)) + suffix}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := s.Call(announcing(tc.announced...), environmentCatalogRequest())
			if err != nil {
				t.Fatal(err)
			}
			types := out.GetCatalog().GetTypes()
			if len(types) != 3 {
				t.Fatalf("catalog of %d types", len(types))
			}
			for i, resourceType := range types {
				encoded, marshalErr := proto.Marshal(resourceType)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				wantPolicy := tc.hist && provider.catalog.Types[i].History != nil
				if got := slices.Contains(fieldNumbers(t, encoded), historyField); got != wantPolicy {
					t.Errorf("type %s: history on the wire = %v, want %v", resourceType.Type, got, wantPolicy)
				}
				if got := resourceType.History != nil; got != wantPolicy {
					t.Errorf("type %s: history decoded = %v, want %v", resourceType.Type, got, wantPolicy)
				}
				wantFacts := 0
				if tc.derived {
					wantFacts = len(provider.catalog.Types[i].Facts)
				}
				if len(resourceType.Facts) != wantFacts {
					t.Fatalf("type %s was sent %d facts, want %d", resourceType.Type, len(resourceType.Facts), wantFacts)
				}
				wantTracks := make([]string, wantFacts)
				if tc.derived && tc.hist {
					wantTracks = []string{"changes", "latest", "none", ""}
				}
				if got := factTracks(t, resourceType); !slices.Equal(got, wantTracks) {
					t.Errorf("type %s: fact tracking on the wire = %q, want %q", resourceType.Type, got, wantTracks)
				}
				if got := len(resourceType.Environment) == 1; got != (tc.environment) {
					t.Errorf("type %s: environment sent = %v, want %v", resourceType.Type, got, tc.environment)
				}
			}
		})
	}
	secret := provider.catalog.Types[0]
	if secret.History == nil || !secret.History.Sensitive || secret.Facts[0].Track != resourcev2.FactTrackChanges {
		t.Fatalf("the plugin's own catalog was rewritten: %#v", secret)
	}
}

// Over a real connection a host that announces what SDK v0.32.0 announces is told
// everything that release reads, and no more.
func TestHistoryDeclarationsAreWithheldOverTheTransport(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: historyCatalog()}
	s := grpc.NewServer()
	RegisterServer(s, provider)
	conn := pipe(t, s)
	for _, tc := range []struct {
		announced string
		history   bool
	}{
		{"scopeValuesWatch,derivedFacts,environmentIdentity", false},
		{thisSDKAnnounces, true},
	} {
		ctx := metadata.AppendToOutgoingContext(context.Background(), featureExtensionsMetadata, tc.announced)
		var out resourcepb.Response
		if err := conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName, environmentCatalogRequest(), &out); err != nil {
			t.Fatal(err)
		}
		for _, resourceType := range out.GetCatalog().GetTypes() {
			if len(resourceType.Facts) != 4 || len(resourceType.Environment) != 1 {
				t.Fatalf("a host that announced %q lost what it announced: %d facts, %d fingerprints",
					tc.announced, len(resourceType.Facts), len(resourceType.Environment))
			}
			if sent := resourceType.History != nil; sent != (tc.history && resourceType.Type != "cluster/pod") {
				t.Fatalf("a host that announced %q was sent history %v on %s", tc.announced, resourceType.History, resourceType.Type)
			}
			if tracked := resourceType.Facts[0].Track == "changes"; tracked != tc.history {
				t.Fatalf("a host that announced %q was sent tracking %q", tc.announced, resourceType.Facts[0].Track)
			}
		}
	}
}

// beforeHistory is the response schema of every SDK that predates history
// declarations: ResourceType as SDK v0.32.0 ships it, with fields 1 to 15, and
// FactField with fields 1 to 3, rebuilt in a private registry so it can live beside
// the current one under the same names. A field added after it is as unknown to
// such a host as the history declarations.
func beforeHistory(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	last := map[string]int32{"ResourceType": 15, "FactField": 3}
	removed := map[string][]int32{}
	for _, message := range fdp.GetMessageType() {
		limit, ok := last[message.GetName()]
		if !ok {
			continue
		}
		message.Field = slices.DeleteFunc(message.Field, func(field *descriptorpb.FieldDescriptorProto) bool {
			if field.GetNumber() <= limit {
				return false
			}
			removed[message.GetName()] = append(removed[message.GetName()], field.GetNumber())
			return true
		})
	}
	if !slices.Contains(removed["ResourceType"], int32(historyField)) || !slices.Contains(removed["FactField"], int32(trackField)) {
		t.Fatalf("the schema before history declarations still has them: removed %v", removed)
	}
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().ByName("Response")
}

// A host built on an SDK that predates history declarations rejects any field it
// does not know, and one that fails to validate a plugin's catalog does not start
// the plugin. Whatever the plugin declares, such a host is sent a catalog it
// admits, and so is a host that reads derived facts and environments but not the
// declarations.
func TestAHostThatPredatesHistoryDeclarationsAdmitsWhatAPluginSends(t *testing.T) {
	old := beforeHistory(t)
	s := &server{impl: &mixedAuthorityProvider{catalog: historyCatalog()}}
	admit := func(announced ...string) error {
		out, err := s.Call(announcing(announced...), environmentCatalogRequest())
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := proto.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return ValidateWire(encoded, old)
	}
	if err := admit("scopeValuesWatch,derivedFacts,environmentIdentity,historyDeclarations"); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("the old reader no longer refuses history declarations, so this proves nothing: %v", err)
	}
	for _, announced := range [][]string{nil, {"scopeValuesWatch,derivedFacts"}, {"scopeValuesWatch,derivedFacts,environmentIdentity"}} {
		if err := admit(announced...); err != nil {
			t.Fatalf("a host built before history declarations refuses the catalog it is sent (announced %v): %v", announced, err)
		}
	}
}

// A host that reads history declarations announces it on every call, and a plugin
// that predates them answers as it always did: the host reads its types with no
// policy and every fact untracked, and does not invent either.
func TestAnAnnouncingHostReadsAPluginThatPredatesHistoryDeclarations(t *testing.T) {
	catalog := historyCatalog()
	for i := range catalog.Types {
		catalog.Types[i].History = nil
		for j := range catalog.Types[i].Facts {
			catalog.Types[i].Facts[j].Track = ""
		}
	}
	encoded, err := resourcev2.ToProtoCatalog(catalog)
	if err != nil {
		t.Fatal(err)
	}
	plugin := &legacyCatalogPlugin{catalog: encoded, announced: make(chan []string, 4)}
	s := grpc.NewServer()
	resourcepb.RegisterResourceProviderServer(s, plugin)
	got, err := NewClient(pipe(t, s)).Catalog(context.Background(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}})
	if err != nil {
		t.Fatalf("a host that announces history declarations refuses a plugin without them: %v", err)
	}
	for _, resourceType := range got.Types {
		if resourceType.History != nil {
			t.Fatalf("type %s was given a history policy it did not declare: %v", resourceType.Type, resourceType.History)
		}
		for _, fact := range resourceType.Facts {
			if fact.Track != "" || fact.Tracking() != resourcev2.FactTrackLatest {
				t.Fatalf("fact %s of %s was given tracking %q, and the host would apply %q", fact.Name, resourceType.Type, fact.Track, fact.Tracking())
			}
		}
		if resourceType.FactTracking("phase") != resourcev2.FactTrackLatest {
			t.Fatalf("a type that declares nothing does not default to the latest value: %q", resourceType.FactTracking("phase"))
		}
	}
	for range 2 { // the feature negotiation and the catalog
		if announced := awaitEvent(t, plugin.announced, "call"); !slices.Equal(announced, []string{thisSDKAnnounces}) {
			t.Fatalf("the host announced %v to the plugin", announced)
		}
	}
}

// The declarations cross the transport to a host that announced them exactly as the
// plugin declared them, and each type keeps its own.
func TestHistoryDeclarationsRoundTripOverTheTransport(t *testing.T) {
	want := historyCatalog()
	s := grpc.NewServer()
	RegisterServer(s, &mixedAuthorityProvider{catalog: want})
	got, err := NewClient(pipe(t, s)).Catalog(context.Background(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalog changed across gRPC:\ngot %#v\nwant %#v", got, want)
	}
	if got.Types[2].History != nil {
		t.Fatal("a type that declares no policy inherited its neighbours'")
	}
	got.Types[1].History.WithholdLabelValues[0] = "changed"
	if want.Types[1].History.WithholdLabelValues[0] != "owner" {
		t.Fatal("a decoded policy shares storage with the plugin's")
	}
}

// rawHistory encodes one HistoryPolicy message, so a test controls its exact bytes.
func rawHistory(sensitive bool, patterns []string, extra ...[]byte) []byte {
	var entry []byte
	if sensitive {
		entry = protowire.AppendVarint(protowire.AppendTag(entry, 1, protowire.VarintType), 1)
	}
	for _, pattern := range patterns {
		entry = append(entry, bytesField(2, []byte(pattern))...)
	}
	for _, field := range extra {
		entry = append(entry, field...)
	}
	return entry
}

// The history declarations are bounded on the raw wire, before generated decoding
// allocates them, and their bound is their own: facts, links and an environment at
// their limits do not use it up.
func TestRawCatalogHistoryFieldAdmission(t *testing.T) {
	base := bytesField(1, []byte("cluster/pod"))
	typeWith := func(parts ...[]byte) []byte {
		out := append([]byte(nil), base...)
		for _, part := range parts {
			out = append(out, part...)
		}
		return out
	}
	history := func(entry []byte) []byte { return bytesField(historyField, entry) }
	fact := func(name, kind string, extra ...[]byte) []byte {
		entry := append(bytesField(1, []byte(name)), bytesField(2, []byte(kind))...)
		for _, field := range extra {
			entry = append(entry, field...)
		}
		return bytesField(13, entry)
	}
	patterns := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprint("key", i, "*")
		}
		return out
	}
	// Every fact, link and fingerprint at its own limit, beside a full policy.
	var crowded [][]byte
	for i := range resourcev2.MaxFactFields {
		crowded = append(crowded, fact(fmt.Sprint("f", i), "bool", bytesField(trackField, []byte("changes"))))
	}
	for i := range resourcev2.MaxLinkRelations {
		crowded = append(crowded, bytesField(14, []byte(fmt.Sprint("kubernetes.relation", i))))
	}
	for i := range resourcev2.MaxEnvironmentIdentities {
		crowded = append(crowded, bytesField(15, rawEnvironment("s.v1", fmt.Sprint("id", i), "strong", false)))
	}
	crowded = append(crowded, history(rawHistory(true, patterns(resourcev2.MaxHistoryLabelPatterns))))
	// The strict admission that rejects an unknown field is what makes a provider
	// that declares history unreadable to a receiver built before it existed: that
	// receiver sees field 16 exactly as this one sees field 99.
	cases := []struct {
		name         string
		resourceType []byte
		class        string
		check        func(*testing.T, resourcev2.ResourceType)
	}{
		{"sensitive", typeWith(history(rawHistory(true, nil))), "", func(t *testing.T, got resourcev2.ResourceType) {
			if got.History == nil || !got.History.Sensitive || len(got.History.WithholdLabelValues) != 0 {
				t.Fatalf("decoded %#v", got.History)
			}
		}},
		{"patterns", typeWith(history(rawHistory(false, []string{"owner", "*-hash"}))), "", func(t *testing.T, got resourcev2.ResourceType) {
			if got.History == nil || got.History.Sensitive || !slices.Equal(got.History.WithholdLabelValues, []string{"owner", "*-hash"}) {
				t.Fatalf("decoded %#v", got.History)
			}
		}},
		{"an empty policy", typeWith(history(nil)), "", func(t *testing.T, got resourcev2.ResourceType) {
			if got.History == nil || got.History.Sensitive || len(got.History.WithholdLabelValues) != 0 {
				t.Fatalf("decoded %#v", got.History)
			}
		}},
		{"absent", base, "", func(t *testing.T, got resourcev2.ResourceType) {
			if got.History != nil {
				t.Fatalf("decoded %#v", got.History)
			}
		}},
		{"at the limit", typeWith(history(rawHistory(false, patterns(resourcev2.MaxHistoryLabelPatterns)))), "", nil},
		{"above the limit", typeWith(history(rawHistory(false, patterns(resourcev2.MaxHistoryLabelPatterns+1)))), "RESOURCE_LIMIT", nil},
		{"every declaration at its limit", typeWith(crowded...), "", nil},
		{"unknown outer field", typeWith(bytesField(99, history(nil))), "UNSUPPORTED", nil},
		{"unknown inner field", typeWith(history(rawHistory(true, nil, bytesField(9, []byte("x"))))), "UNSUPPORTED", nil},
		{"repeated singular field", typeWith(history(rawHistory(true, nil, protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1)))), "INVALID_REQUEST", nil},
		{"invalid UTF-8 in a pattern", typeWith(history(rawHistory(false, []string{"\xff"}))), "INVALID_REQUEST", nil},
		{"wildcard inside a pattern", typeWith(history(rawHistory(false, []string{"a*b"}))), "INVALID_REQUEST", nil},
		{"an empty pattern", typeWith(history(rawHistory(false, []string{""}))), "INVALID_REQUEST", nil},
		{"the same pattern twice", typeWith(history(rawHistory(false, []string{"owner", "OWNER"}))), "INVALID_REQUEST", nil},
		{"a pattern over its byte limit", typeWith(history(rawHistory(false, []string{strings.Repeat("a", resourcev2.MaxHistoryPatternBytes+1)}))), "RESOURCE_LIMIT", nil},
		{"tracking", typeWith(fact("phase", "string", bytesField(trackField, []byte("changes")))), "", func(t *testing.T, got resourcev2.ResourceType) {
			if len(got.Facts) != 1 || got.Facts[0].Track != resourcev2.FactTrackChanges {
				t.Fatalf("decoded %#v", got.Facts)
			}
		}},
		{"unknown tracking", typeWith(fact("phase", "string", bytesField(trackField, []byte("weekly")))), "INVALID_REQUEST", nil},
		{"tracking in another case", typeWith(fact("phase", "string", bytesField(trackField, []byte("Changes")))), "INVALID_REQUEST", nil},
		{"unknown fact field", typeWith(fact("phase", "string", bytesField(5, []byte("x")))), "UNSUPPORTED", nil},
		{"repeated tracking", typeWith(fact("phase", "string", bytesField(trackField, []byte("none")), bytesField(trackField, []byte("none")))), "INVALID_REQUEST", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := grpc.NewServer(grpc.ForceServerCodecV2(rawCodec{data: rawCatalogWithType(tc.resourceType)}))
			RegisterServer(s, &countProvider{})
			client := NewClient(pipe(t, s))
			client.featureMode.Store(1) // This fixture supplies raw responses, not a feature RPC.
			catalog, err := client.Catalog(context.Background(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "c"}})
			if got := resourcev2.ErrorCode(err); got != tc.class {
				t.Fatalf("class %q, want %q: %v", got, tc.class, err)
			}
			if err == nil && tc.check != nil {
				tc.check(t, catalog.Types[0])
			}
		})
	}
}
