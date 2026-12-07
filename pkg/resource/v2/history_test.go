package resourcev2

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// fakeToken builds a value that has the shape of a credential from a prefix kept
// apart from the rest, so no source scanner mistakes a test value for a leaked one.
func fakeToken(prefix string, tail int) string { return prefix + strings.Repeat("x", tail) }

func dispositionName(d LabelDisposition) string {
	switch d {
	case LabelDrop:
		return "drop"
	case LabelKeyOnly:
		return "key only"
	case LabelRecord:
		return "record"
	}
	return fmt.Sprint("unknown ", uint8(d))
}

type labelCase struct {
	name, key, value string
	want             LabelDisposition
}

func checkLabels(t *testing.T, policy *HistoryPolicy, cases []labelCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := policy.LabelDisposition(tc.key, tc.value); got != tc.want {
				t.Fatalf("LabelDisposition(%q, %q) = %s, want %s", tc.key, tc.value, dispositionName(got), dispositionName(tc.want))
			}
		})
	}
}

// What Kubernetes puts on its objects, and what selectors, owners and tools read:
// the labels history exists to keep. A policy that withheld these would make label
// history useless, so a plugin that declares nothing records every one with its value.
func TestLabelDispositionRecordsOrdinaryKubernetesLabels(t *testing.T) {
	cases := []labelCase{
		{"app", "app", "web", LabelRecord},
		{"tier", "tier", "frontend", LabelRecord},
		{"pod template hash", "pod-template-hash", "7d9f8c6b5f", LabelRecord},
		{"controller revision hash", "controller-revision-hash", "prometheus-kube-prometheus-stack-prometheus-5d9c8b7f6d", LabelRecord},
		{"recommended name", "app.kubernetes.io/name", "grafana", LabelRecord},
		{"recommended instance", "app.kubernetes.io/instance", "my-release", LabelRecord},
		{"recommended version", "app.kubernetes.io/version", "13.3.2", LabelRecord},
		{"recommended managed-by", "app.kubernetes.io/managed-by", "Helm", LabelRecord},
		{"chart", "helm.sh/chart", "grafana-6.60.1", LabelRecord},
		{"hostname", "kubernetes.io/hostname", "ip-10-0-1-23.ec2.internal", LabelRecord},
		{"zone", "topology.kubernetes.io/zone", "us-east-1a", LabelRecord},
		{"node role with an empty value", "node-role.kubernetes.io/control-plane", "", LabelRecord},
		{"job controller uid", "batch.kubernetes.io/controller-uid", "3f1b9c2e-8d4a-4e7b-9a61-0c2d5e7f8a90", LabelRecord},
		{"a commit hash", "git-commit", "9fceb02d0ae598e95dc970b74767f19372d61af8", LabelRecord},
		{"a value of 63 bytes", "name", strings.Repeat("a", 63), LabelRecord},
		{"a team's own key", "team", "payments", LabelRecord},
		{"a URL without credentials", "docs", "https://example.com/team@home", LabelRecord},
		{"a scoped name that starts like a token", "owner", "SG.team", LabelRecord},
		{"a region that starts like an access key", "market", "ASIAN-MARKET", LabelRecord},
	}
	checkLabels(t, nil, cases)
	// An empty declaration declares nothing, exactly like no declaration.
	checkLabels(t, &HistoryPolicy{}, cases)
}

func TestLabelDispositionWithholdsCredentials(t *testing.T) {
	jwt := strings.Join([]string{"eyJ" + "hbGciOi", "eyJzdWIi", "c2lnbmF0"}, ".")
	cases := []labelCase{
		// A key that names a credential keeps its key and loses its value.
		{"password key", "db-password", "hunter2", LabelKeyOnly},
		{"upper-case key", "API_KEY", "abc", LabelKeyOnly},
		{"token key", "Token", "abc", LabelKeyOnly},
		{"prefixed secret key", "external-secrets.io/component", "controller", LabelKeyOnly},
		{"credential key", "example.com/credentials", "x", LabelKeyOnly},
		{"private key", "private_key", "x", LabelKeyOnly},
		{"access key", "aws-access-key", "x", LabelKeyOnly},
		{"connection string key", "ConnectionString", "x", LabelKeyOnly},
		{"basic auth key", "traefik.http.middlewares.auth.basicauth.users", "x", LabelKeyOnly},
		{"bearer key", "bearer", "x", LabelKeyOnly},
		// A value shaped like a credential keeps its key and loses its value, whatever the key.
		{"GitHub token", "note", fakeToken("ghp"+"_", 36), LabelKeyOnly},
		{"GitHub fine-grained token", "note", fakeToken("github_pat"+"_", 40), LabelKeyOnly},
		{"GitLab token", "note", fakeToken("glpat"+"-", 20), LabelKeyOnly},
		{"Slack token", "note", fakeToken("xoxb"+"-", 30), LabelKeyOnly},
		{"Stripe key", "note", fakeToken("sk"+"_live_", 24), LabelKeyOnly},
		{"Google OAuth token", "note", fakeToken("ya29"+".", 60), LabelKeyOnly},
		{"npm token", "note", fakeToken("npm"+"_", 36), LabelKeyOnly},
		{"AWS access key ID", "note", "AKIA" + strings.Repeat("X", 16), LabelKeyOnly},
		{"AWS temporary access key ID", "note", "ASIA" + strings.Repeat("7", 16), LabelKeyOnly},
		{"Google API key", "note", "AIza" + strings.Repeat("x", 35), LabelKeyOnly},
		{"JSON Web Token", "note", jwt, LabelKeyOnly},
		{"PEM armor", "note", "-----BEGIN " + "PRIVATE KEY-----", LabelKeyOnly},
		{"bearer credential", "note", "Bearer " + strings.Repeat("x", 20), LabelKeyOnly},
		{"URL with a user and password", "note", "postgres://app:" + "pw@db.internal:5432/app", LabelKeyOnly},
		{"URL with a user only", "note", "https://" + "oauth2@gitlab.example.com/x", LabelKeyOnly},
		{"password in a connection string", "note", "Server=db;Password=" + "pw;Database=app", LabelKeyOnly},
		{"token in a query", "note", "https://example.com/x?token=" + "abc", LabelKeyOnly},
		{"assignment with a colon", "note", "api_key: " + "abc", LabelKeyOnly},
		// What looks alike but is not a credential.
		{"a prefix without a tail", "note", "ghp_x", LabelRecord},
		{"an access key ID of another length", "note", "AKIA" + strings.Repeat("X", 15), LabelRecord},
		{"a Google key of another length", "note", "AIza" + strings.Repeat("x", 34), LabelRecord},
		{"a token word inside a value", "note", "tokenizer-service", LabelRecord},
		{"JWT-like with one dot", "note", "eyJ" + "hbGciOi.eyJzdWIi", LabelRecord},
		{"a short bearer", "note", "bearer x", LabelRecord},
		{"scheme separator without a user", "note", "https://example.com/secretariat", LabelRecord},
	}
	checkLabels(t, nil, cases)
}

func TestLabelDispositionBounds(t *testing.T) {
	cases := []labelCase{
		{"key at its limit", strings.Repeat("k", MaxHistoryLabelKeyBytes), "v", LabelRecord},
		{"key over its limit", strings.Repeat("k", MaxHistoryLabelKeyBytes+1), "v", LabelDrop},
		{"value at its limit", "k", strings.Repeat("v", MaxHistoryLabelValueBytes), LabelRecord},
		{"value over its limit", "k", strings.Repeat("v", MaxHistoryLabelValueBytes+1), LabelKeyOnly},
		{"empty key", "", "v", LabelDrop},
		{"key with a control character", "a\tb", "v", LabelDrop},
		{"key with a null byte", "a\x00b", "v", LabelDrop},
		{"key with a delete character", "a\x7fb", "v", LabelDrop},
		{"key that is not UTF-8", "a\xffb", "v", LabelDrop},
		{"value with a newline", "k", "a\nb", LabelKeyOnly},
		{"value that is not UTF-8", "k", "a\xffb", LabelKeyOnly},
		{"multi-byte text is fine", "ключ", "значение", LabelRecord},
		{"an oversized key is dropped before its value is read", strings.Repeat("k", MaxHistoryLabelKeyBytes+1), fakeToken("ghp"+"_", 36), LabelDrop},
	}
	checkLabels(t, nil, cases)
}

func TestLabelDispositionOfASensitiveType(t *testing.T) {
	policy := &HistoryPolicy{Sensitive: true}
	checkLabels(t, policy, []labelCase{
		{"an ordinary label", "app", "web", LabelDrop},
		{"an empty value", "k", "", LabelDrop},
		{"a credential", "token", "x", LabelDrop},
		{"a malformed key", "", "x", LabelDrop},
	})
	// A sensitive type stays sensitive whatever else it declares.
	policy = &HistoryPolicy{Sensitive: true, WithholdLabelValues: []string{"owner"}}
	checkLabels(t, policy, []labelCase{{"a withheld key", "owner", "x", LabelDrop}, {"any key", "app", "x", LabelDrop}})
}

func TestLabelDispositionHonorsThePluginsPatterns(t *testing.T) {
	policy := &HistoryPolicy{WithholdLabelValues: []string{"owner", "example.com/*", "*-hash", "*internal*"}}
	checkLabels(t, policy, []labelCase{
		{"exact", "owner", "jane", LabelKeyOnly},
		{"exact in another case", "OWNER", "jane", LabelKeyOnly},
		{"exact is not a prefix", "owner-team", "x", LabelRecord},
		{"exact is not a suffix", "the-owner", "x", LabelRecord},
		{"prefix", "example.com/contact", "jane", LabelKeyOnly},
		{"prefix in another case", "Example.COM/contact", "jane", LabelKeyOnly},
		{"prefix of another domain", "other.example.com/contact", "jane", LabelRecord},
		{"suffix", "pod-template-hash", "7d9f8c6b5f", LabelKeyOnly},
		{"suffix is not a prefix", "hash-of-pod", "x", LabelRecord},
		{"contains at the start", "internal-id", "x", LabelKeyOnly},
		{"contains in the middle", "team.internal.id", "x", LabelKeyOnly},
		{"contains at the end", "id-internal", "x", LabelKeyOnly},
		{"an ordinary key is untouched", "app", "web", LabelRecord},
		{"a malformed key is still dropped", "", "x", LabelDrop},
		{"a pattern never relaxes the guard", "db-password", "hunter2", LabelKeyOnly},
	})
	checkLabels(t, &HistoryPolicy{WithholdLabelValues: []string{"*"}}, []labelCase{
		{"a lone wildcard keeps every key and no value", "app", "web", LabelKeyOnly},
		{"a lone wildcard still drops a malformed key", "", "web", LabelDrop},
	})
	// A pattern that was never validated is read as a literal and never panics.
	checkLabels(t, &HistoryPolicy{WithholdLabelValues: []string{"a*b", ""}}, []labelCase{
		{"inner wildcard read literally", "a*b", "x", LabelKeyOnly},
		{"inner wildcard is not a wildcard", "axb", "x", LabelRecord},
		{"an empty pattern matches no key", "app", "x", LabelRecord},
	})
	checkLabels(t, &HistoryPolicy{WithholdLabelValues: []string{"**"}}, []labelCase{
		{"a doubled wildcard matches every key", "anything", "x", LabelKeyOnly},
	})
}

// The doc comment promises that applying the declaration allocates nothing, so a
// host can call it for every label of every observation.
func TestLabelDispositionDoesNotAllocate(t *testing.T) {
	policy := &HistoryPolicy{WithholdLabelValues: []string{"owner", "example.com/*", "*-hash", "*internal*"}}
	labels := [][2]string{
		{"app", "web"}, {"app.kubernetes.io/name", "grafana"}, {"pod-template-hash", "7d9f8c6b5f"},
		{"db-password", "hunter2"}, {"note", fakeToken("ghp"+"_", 36)}, {"note", "Server=db;Password=" + "pw"},
		{"k", strings.Repeat("v", MaxHistoryLabelValueBytes+1)}, {"a\xffb", "v"}, {"owner", "jane"},
	}
	for _, p := range []*HistoryPolicy{nil, policy, {Sensitive: true}} {
		if allocs := testing.AllocsPerRun(100, func() {
			for _, label := range labels {
				p.LabelDisposition(label[0], label[1])
			}
		}); allocs != 0 {
			t.Fatalf("LabelDisposition allocated %v times for %+v", allocs, p)
		}
	}
}

func historyTestCatalog(types ...ResourceType) Catalog {
	for i := range types {
		types[i].IdentityDimensions, types[i].QueryDimensions = []Dimension{}, []Dimension{}
		types[i].Representations, types[i].Capabilities = []Representation{}, []Capability{}
	}
	return Catalog{Provider: "p", Revision: "r", Coverage: Coverage{Kind: "complete", Paths: []string{}}, Types: types}
}

func TestHistoryDeclarationValidation(t *testing.T) {
	patterns := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprint("key", i)
		}
		return out
	}
	cases := []struct {
		name     string
		history  *HistoryPolicy
		wantCode string
	}{
		{"nothing declared", nil, ""},
		{"an empty declaration", &HistoryPolicy{}, ""},
		{"sensitive", &HistoryPolicy{Sensitive: true}, ""},
		{"every form of pattern", &HistoryPolicy{WithholdLabelValues: []string{"owner", "example.com/*", "*-hash", "*token*", "*"}}, ""},
		{"patterns at the limit", &HistoryPolicy{WithholdLabelValues: patterns(MaxHistoryLabelPatterns)}, ""},
		{"a pattern at its byte limit", &HistoryPolicy{WithholdLabelValues: []string{strings.Repeat("k", MaxHistoryPatternBytes)}}, ""},
		{"too many patterns", &HistoryPolicy{WithholdLabelValues: patterns(MaxHistoryLabelPatterns + 1)}, "RESOURCE_LIMIT"},
		{"a pattern over its byte limit", &HistoryPolicy{WithholdLabelValues: []string{strings.Repeat("k", MaxHistoryPatternBytes+1)}}, "RESOURCE_LIMIT"},
		{"an empty pattern", &HistoryPolicy{WithholdLabelValues: []string{""}}, "INVALID_REQUEST"},
		{"a wildcard inside", &HistoryPolicy{WithholdLabelValues: []string{"a*b"}}, "INVALID_REQUEST"},
		{"a wildcard at both ends and inside", &HistoryPolicy{WithholdLabelValues: []string{"*a*b*"}}, "INVALID_REQUEST"},
		{"two wildcards at the start", &HistoryPolicy{WithholdLabelValues: []string{"**a"}}, "INVALID_REQUEST"},
		{"two wildcards", &HistoryPolicy{WithholdLabelValues: []string{"**"}}, "INVALID_REQUEST"},
		{"a control character", &HistoryPolicy{WithholdLabelValues: []string{"a\tb"}}, "INVALID_REQUEST"},
		{"text that is not UTF-8", &HistoryPolicy{WithholdLabelValues: []string{"a\xffb"}}, "INVALID_REQUEST"},
		{"the same pattern twice", &HistoryPolicy{WithholdLabelValues: []string{"owner", "owner"}}, "INVALID_REQUEST"},
		{"the same pattern in another case", &HistoryPolicy{WithholdLabelValues: []string{"owner", "OWNER"}}, "INVALID_REQUEST"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			catalog := historyTestCatalog(ResourceType{Type: "t", History: tc.history})
			if got := ErrorCode(ValidateCatalog(catalog)); got != tc.wantCode {
				t.Fatalf("ValidateCatalog class %q, want %q", got, tc.wantCode)
			}
			_, err := ToProtoCatalog(catalog)
			if got := ErrorCode(err); got != tc.wantCode {
				t.Fatalf("ToProtoCatalog class %q, want %q", got, tc.wantCode)
			}
		})
	}
}

func TestFactTrackDeclarationValidation(t *testing.T) {
	for track, wantCode := range map[FactTrack]string{
		"": "", FactTrackChanges: "", FactTrackLatest: "", FactTrackNone: "",
		"Changes": "INVALID_REQUEST", "weekly": "INVALID_REQUEST", "state": "INVALID_REQUEST", " none": "INVALID_REQUEST",
	} {
		catalog := historyTestCatalog(ResourceType{Type: "t", Facts: []FactField{{Name: "phase", Kind: FactKindString, Track: track}}})
		if got := ErrorCode(ValidateCatalog(catalog)); got != wantCode {
			t.Errorf("tracking %q: class %q, want %q", track, got, wantCode)
		}
	}
}

func TestFactTracking(t *testing.T) {
	facts := []FactField{
		{Name: "phase", Kind: FactKindString, Track: FactTrackChanges},
		{Name: "restarts", Kind: FactKindNumber, Track: FactTrackLatest},
		{Name: "icon", Kind: FactKindString, Track: FactTrackNone},
		{Name: "kind", Kind: FactKindString},
	}
	cases := []struct {
		name    string
		history *HistoryPolicy
		fact    string
		want    FactTrack
	}{
		{"every change", nil, "phase", FactTrackChanges},
		{"the latest value", nil, "restarts", FactTrackLatest},
		{"not recorded", nil, "icon", FactTrackNone},
		{"undeclared tracking defaults to the latest value", nil, "kind", FactTrackLatest},
		{"an undeclared fact is not recorded", nil, "other", FactTrackNone},
		{"a fact the host derives is not a declared fact", nil, "labels", FactTrackNone},
		{"an empty declaration changes nothing", &HistoryPolicy{}, "phase", FactTrackChanges},
		{"withheld labels change nothing", &HistoryPolicy{WithholdLabelValues: []string{"*"}}, "restarts", FactTrackLatest},
		{"a sensitive type records no tracked fact", &HistoryPolicy{Sensitive: true}, "phase", FactTrackNone},
		{"a sensitive type records no default fact", &HistoryPolicy{Sensitive: true}, "kind", FactTrackNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resourceType := ResourceType{Type: "t", Facts: facts, History: tc.history}
			if got := resourceType.FactTracking(tc.fact); got != tc.want {
				t.Fatalf("FactTracking(%q) = %q, want %q", tc.fact, got, tc.want)
			}
		})
	}
	if got := (FactField{}).Tracking(); got != FactTrackLatest {
		t.Fatalf("a fact that declares nothing is %q", got)
	}
}

func historyDeclaringType() ResourceType {
	return ResourceType{
		Type: "k8s:/services",
		Facts: []FactField{
			{Name: "phase", Kind: FactKindString, Track: FactTrackChanges},
			{Name: "restarts", Kind: FactKindNumber, Track: FactTrackLatest, Description: "Restarts."},
			{Name: "icon", Kind: FactKindString, Track: FactTrackNone},
			{Name: "kind", Kind: FactKindString},
		},
		History: &HistoryPolicy{WithholdLabelValues: []string{"owner", "*-hash"}},
	}
}

func TestHistoryDeclarationsRoundTripProtoAndJSON(t *testing.T) {
	secret := ResourceType{Type: "k8s:/secrets", History: &HistoryPolicy{Sensitive: true}}
	empty := ResourceType{Type: "k8s:/empty", History: &HistoryPolicy{}}
	plain := ResourceType{Type: "k8s:/plain"}
	catalog := historyTestCatalog(historyDeclaringType(), secret, empty, plain)
	if err := ValidateCatalog(catalog); err != nil {
		t.Fatal(err)
	}

	// Protobuf: each type keeps its own declaration, with independent storage.
	adapterRoundTrip(t, catalog, ToProtoCatalog, FromProtoCatalog)
	wire, err := ToProtoCatalog(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if wire.Types[0].History == nil || wire.Types[1].History == nil || wire.Types[2].History == nil || wire.Types[3].History != nil {
		t.Fatal("history was not declared per type")
	}
	if got := []string{wire.Types[0].Facts[0].Track, wire.Types[0].Facts[1].Track, wire.Types[0].Facts[2].Track, wire.Types[0].Facts[3].Track}; !reflect.DeepEqual(got, []string{"changes", "latest", "none", ""}) {
		t.Fatalf("tracking on the wire = %q", got)
	}
	wire.Types[0].History.WithholdLabelValues[0] = "changed"
	if catalog.Types[0].History.WithholdLabelValues[0] != "owner" {
		t.Fatal("the encoded policy shares storage with the plugin's")
	}
	wire.Types[0].History.WithholdLabelValues[0] = "owner"
	decoded, err := FromProtoCatalog(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(catalog, decoded) {
		t.Fatalf("protobuf round trip changed the catalog:\n%#v\n%#v", catalog, decoded)
	}
	decoded.Types[0].History.WithholdLabelValues[0] = "changed"
	if wire.Types[0].History.WithholdLabelValues[0] != "owner" || catalog.Types[0].History.WithholdLabelValues[0] != "owner" {
		t.Fatal("a decoded policy shares storage")
	}

	// JSON: omitted when absent, strict when present.
	data, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), `"history"`) != 3 || strings.Count(string(data), `"track"`) != 3 {
		t.Fatalf("history must be omitted on a type that declares none, and tracking where unset: %s", data)
	}
	var fromJSON Catalog
	if err = json.Unmarshal(data, &fromJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(catalog, fromJSON) {
		t.Fatalf("JSON round trip changed the catalog:\n%#v\n%#v", catalog, fromJSON)
	}

	typeJSON := func(extra string) string {
		return `{"type":"vm","identityDimensions":[],"queryDimensions":[],"representations":[],"capabilities":[]` + extra + `}`
	}
	for name, source := range map[string]string{
		"null policy":               typeJSON(`,"history":null`),
		"unknown member":            typeJSON(`,"history":{"sensitive":true,"extra":1}`),
		"duplicate member":          typeJSON(`,"history":{"sensitive":true,"sensitive":false}`),
		"null patterns":             typeJSON(`,"history":{"withholdLabelValues":null}`),
		"pattern of the wrong use":  typeJSON(`,"history":{"withholdLabelValues":["a*b"]}`),
		"repeated pattern":          typeJSON(`,"history":{"withholdLabelValues":["a","A"]}`),
		"unknown tracking":          typeJSON(`,"facts":[{"name":"phase","kind":"string","track":"weekly"}]`),
		"tracking that is not text": typeJSON(`,"facts":[{"name":"phase","kind":"string","track":1}]`),
	} {
		t.Run(name, func(t *testing.T) {
			if err := json.Unmarshal([]byte(source), &ResourceType{}); ErrorCode(err) != "INVALID_REQUEST" {
				t.Fatalf("class %q: %v", ErrorCode(err), err)
			}
		})
	}
	if err = json.Unmarshal([]byte(typeJSON(`,"history":{}`)), &ResourceType{}); err != nil {
		t.Fatalf("an empty declaration refused: %v", err)
	}
}

// A history declaration says how the host records. It is no part of what a source
// session depends on, so changing it never tears a session down.
func TestSourceContractIgnoresHistoryDeclarations(t *testing.T) {
	request := controllerSourceOpen(SourceModeSnapshotAndUpdates)
	catalog, err := controllerConfig().Catalog(t.Context(), CatalogRequest{Route: request.Target.Route})
	if err != nil {
		t.Fatal(err)
	}
	catalog.Revision = boundCatalogRevision([32]byte{1}, "support-1")
	ctx := WithCatalogRevisionForRoute(t.Context(), catalog.Provider, request.Target.Route, catalog.Revision)
	admitted := catalog.Types[0]
	admitted.Facts = []FactField{{Name: "phase", Kind: FactKindString, Track: FactTrackChanges}}
	current := admitted
	current.Facts = []FactField{{Name: "phase", Kind: FactKindString, Track: FactTrackNone}}
	current.History = &HistoryPolicy{Sensitive: true}
	catalog.Types = []ResourceType{current}
	if !SourceOperationalContractEqual(admitted, current, request) {
		t.Fatal("a changed history declaration changes the selected source contract")
	}
	if err = CheckSourceCatalog(ctx, catalog, request, admitted); err != nil {
		t.Fatalf("a changed history declaration resets the source: %v", err)
	}
}

func TestHistoryDeclarationsAreAnAnnouncedFeature(t *testing.T) {
	if err := ValidateFeatures(FeatureSet{Traits: []Feature{FeatureHistoryDeclarations}}); err != nil {
		t.Fatal(err)
	}
	if FeatureHistoryDeclarations != "historyDeclarations" {
		t.Fatalf("the announced name is %q", FeatureHistoryDeclarations)
	}
	// The feature says what a host reads, never what a provider implements.
	features, err := DetectFeatures(context.Background(), catalogOnlyProvider{})
	if err != nil {
		t.Fatal(err)
	}
	if features.Has(FeatureHistoryDeclarations) {
		t.Fatalf("a provider was detected as announcing the history declarations: %v", features.Traits)
	}
}

type catalogOnlyProvider struct{}

func (catalogOnlyProvider) Catalog(context.Context, CatalogRequest) (Catalog, error) {
	return Catalog{}, nil
}
