package contract_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The embedded index is parsed once per process, however many plugins are checked and from however many goroutines.
func TestTheEmbeddedIndexIsParsedOnce(t *testing.T) {
	var group sync.WaitGroup
	errs := make([]error, 32)
	for i := range errs {
		group.Add(1)
		go func() {
			defer group.Done()
			index, err := contract.SDKIndex()
			errs[i] = err
			contract.Check(contract.NoFacts(contract.Plugin{ID: "a", Version: "1"}), index)
		}()
	}
	group.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, contract.IndexParses())

	first, err := contract.SDKIndex()
	require.NoError(t, err)
	require.Equal(t, contract.IndexOwnerSDK, first.Build.Owner)
	for range 100 {
		_, err = contract.SDKIndex()
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, contract.IndexParses())
}

// kubernetesSized is facts of the size of the Kubernetes plugin: about 200 items over 12 surfaces, all of them items
// that the embedded index has.
func kubernetesSized(tb testing.TB) (contract.Facts, contract.Index) {
	tb.Helper()
	index, err := contract.SDKIndex()
	require.NoError(tb, err)
	var uses []contract.Use
	total := 0
	for _, row := range index.Surfaces {
		if len(uses) == 12 || len(row.Items) == 0 {
			continue
		}
		items := make([]string, 0, 17)
		for _, it := range row.Items {
			if len(items) == 17 {
				break
			}
			if strings.HasPrefix(it.Key, contract.NegotiatedKind+":") {
				continue // Reserved for the index: facts never list one.
			}
			items = append(items, it.Key)
		}
		total += len(items)
		uses = append(uses, contract.Use{Surface: row.ID, Required: row.Revision, Items: items})
	}
	require.Len(tb, uses, 12)
	require.InDelta(tb, 200, total, 40)
	return factsOf(uses...), index
}

func TestKubernetesSizedFactsPass(t *testing.T) {
	facts, index := kubernetesSized(t)
	report := contract.Check(facts, index)
	require.Equal(t, contract.VerifyPass, report.Verdict, "%+v", report.Findings)
	require.Empty(t, report.Findings)
}

// BenchmarkCheckWithFolder is tier 1 for a host's surface with a detail item: its snapshot, about as large as the kit's
// will be, is read, decoded and hashed on every call.
func BenchmarkCheckWithFolder(b *testing.B) {
	full, data := largeSnapshot(b, 252<<10)
	folder := fstest.MapFS{contract.SnapshotFile(full.ID): {Data: data}}
	index := hostIndexWithout(full, []contract.Item{}...)
	facts := factsOf(use(full.ID, 0, full.Items[0].Key))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if contract.CheckWithFolder(facts, index, folder).Verdict != contract.VerifyPass {
			b.Fatal("the item is not found")
		}
	}
}

// BenchmarkCheck is tier 1 on a warm index with facts of the size of the Kubernetes plugin. The target is a p95 under
// 5 ms and no allocation per item; the figure is recorded from the 2-CPU container, not asserted here.
func BenchmarkCheck(b *testing.B) {
	facts, index := kubernetesSized(b)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if contract.Check(facts, index).Refused() {
			b.Fatal("the facts are refused")
		}
	}
}

// FuzzCheck reads a facts file that is anything at all. It never panics, and a report that passes is a report of facts
// whose every surface the index has at that major with a revision at least the one required, and whose every item
// that is not detail and not negotiated is in the index: a random facts file never passes when an item is absent.
func FuzzCheck(f *testing.F) {
	index, err := contract.SDKIndex()
	require.NoError(f, err)
	facts, _ := kubernetesSized(f)
	f.Add(marshalFacts(f, facts))
	f.Add([]byte(`{"format":"omniview.plugin-facts/v1","plugin":{"id":"a","version":"1"},"uses":[` +
		`{"surface":"sdk/resource@5","required":0,"items":["rpc:absent"]}]}`))
	f.Add([]byte(`{"format":"omniview.plugin-facts/v1","plugin":{"id":"a","version":"1"},"uses":[` +
		`{"surface":"sdk/resource@4","required":0,"items":[]}]}`))
	f.Add([]byte(`{"format":"omniview.plugin-facts/v1","plugin":{"id":"a","version":"1"},"uses":[` +
		`{"surface":"sdk/resource@5","required":99,"items":["trait:x"]}]}`))
	f.Add([]byte(`{"format":"omniview.plugin-facts/v1","plugin":{"id":"a","version":"1"},"uses":[` +
		`{"surface":"sdk/resource@5","required":0,"items":["field:omniview.resource.v2.Nope.f=1:singular:string:json=f"]}]}`))
	f.Add([]byte(`{"format":"omniview.plugin-facts/v1","plugin":{"id":"a","version":"1"},"uses":[` +
		`{"surface":"sdk/resource@5","required":99,"items":["trait:derivedFacts"]}]}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, data []byte) {
		report := contract.CheckDocument(contract.Plugin{ID: "fuzz", Version: "1"}, data, index)
		require.LessOrEqual(t, len(report.Findings), contract.MaxFindings)
		for _, finding := range report.Findings {
			require.NotContains(t, finding.Message, "\n")
			require.NotContains(t, finding.Message, "\x1b")
			require.Equal(t, strings.ToValidUTF8(finding.Message, ""), finding.Message)
		}
		if report.Verdict != contract.VerifyPass {
			return
		}
		parsed, parseErr := contract.ParseFacts(data)
		require.NoError(t, parseErr, "a report that passes is of facts that were read")
		rows := map[string]contract.Snapshot{}
		for _, row := range index.Surfaces {
			rows[row.ID] = row
		}
		for _, u := range parsed.Uses {
			row, ok := rows[u.Surface]
			require.True(t, ok, "a surface that the index lacks passed")
			require.LessOrEqual(t, u.Required, row.Revision, "a revision above the host's passed")
			for _, key := range u.Items {
				switch {
				case strings.HasPrefix(key, contract.NegotiatedKind+":"):
				case contract.IsDetail(key):
					_, found, lookupErr := contract.Lookup(u.Surface, key)
					require.NoError(t, lookupErr)
					require.True(t, found, "a detail item that no snapshot has passed: %s", key)
				default:
					require.True(t, hasItem(row, key), "an item that the index lacks passed: %s", key)
				}
			}
		}
	})
}

func hasItem(row contract.Snapshot, key string) bool {
	for _, it := range row.Items {
		if it.Key == key {
			return true
		}
	}
	return false
}

func marshalFacts(tb testing.TB, facts contract.Facts) []byte {
	tb.Helper()
	data, err := json.Marshal(facts)
	require.NoError(tb, err)
	return data
}
