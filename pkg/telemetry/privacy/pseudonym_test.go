package privacy_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

func TestPseudonymizer(t *testing.T) {
	key := bytes.Repeat([]byte{7}, privacy.KeySize)
	p, err := privacy.NewPseudonymizer(key)
	if err != nil {
		t.Fatal(err)
	}
	a := p.Ref("arn:aws:eks:us-east-1:123456789012:cluster/prod")
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(a) {
		t.Fatalf("ref %q", a)
	}
	if a != p.Ref("arn:aws:eks:us-east-1:123456789012:cluster/prod") {
		t.Error("not deterministic")
	}
	if a == p.Ref("arn:aws:eks:us-east-1:123456789012:cluster/dev") {
		t.Error("collision on different input")
	}
	p2, _ := privacy.NewPseudonymizer(bytes.Repeat([]byte{8}, privacy.KeySize))
	if p2.Ref("hello") == p.Ref("hello") {
		t.Error("different keys produced the same ref")
	}
	if p.Ref("") != "" || p.RefKind("ns", "") != "" {
		t.Error("empty input should give empty ref")
	}
	if p.RefKind("namespace", "x") == p.RefKind("connection", "x") || p.RefKind("namespace", "x") == p.Ref("x") {
		t.Error("RefKind lacks domain separation")
	}
	key[0] = 9 // caller mutation must not affect the pseudonymizer
	if p.Ref("arn:aws:eks:us-east-1:123456789012:cluster/prod") != a {
		t.Error("key not copied")
	}
	if _, err = privacy.NewPseudonymizer([]byte("short")); err == nil {
		t.Error("short key accepted")
	}
}

const knownAnswer = "290af183d08286ae"

func TestPseudonymizerKnownAnswer(t *testing.T) {
	// Computed independently:
	//   python3 -c "import hmac,hashlib;print(hmac.new(b'\x07'*32,b'hello',hashlib.sha256).hexdigest()[:16])"
	p, _ := privacy.NewPseudonymizer(bytes.Repeat([]byte{7}, privacy.KeySize))
	if got, want := p.Ref("hello"), knownAnswer; got != want {
		t.Errorf("Ref(hello) = %s, want %s", got, want)
	}
}

func TestLoadOrCreateKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "telemetry", "pseudonym.key")
	k1, err := privacy.LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(k1) != privacy.KeySize {
		t.Fatalf("len %d", len(k1))
	}
	k2, err := privacy.LoadOrCreateKey(path)
	if err != nil || !bytes.Equal(k1, k2) {
		t.Fatalf("reload mismatch: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(path)
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("mode %v", fi.Mode().Perm())
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("temp files left behind: %v", entries)
	}
	if err = os.WriteFile(path, []byte("zz"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = privacy.LoadOrCreateKey(path); err == nil {
		t.Error("corrupt key accepted")
	}
}

func TestLoadOrCreateKeyRace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pseudonym.key")
	var wg sync.WaitGroup
	keys := make([][]byte, 16)
	for i := range keys {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			k, err := privacy.LoadOrCreateKey(path)
			if err != nil {
				t.Error(err)
			}
			keys[i] = k
		}(i)
	}
	wg.Wait()
	for _, k := range keys[1:] {
		if !bytes.Equal(k, keys[0]) {
			t.Fatal("racing creators returned different keys")
		}
	}
}

func TestBucket(t *testing.T) {
	cases := map[int64]string{
		-5: "0", 0: "0", 1: "1", 2: "2-10", 10: "2-10", 11: "11-50", 50: "11-50", 51: "51-200", 200: "51-200",
		201: "201-1000", 1000: "201-1000", 1001: "1001+", 1 << 40: "1001+",
	}
	for n, want := range cases {
		if got := privacy.Bucket(n); got != want {
			t.Errorf("Bucket(%d) = %s, want %s", n, got, want)
		}
	}
}

func TestDurationBucket(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "lt10ms"}, {9 * time.Millisecond, "lt10ms"}, {10 * time.Millisecond, "10-50ms"},
		{99 * time.Millisecond, "50-100ms"}, {250 * time.Millisecond, "250-500ms"},
		{999 * time.Millisecond, "500ms-1s"}, {time.Second, "1-2.5s"}, {3 * time.Second, "2.5-5s"},
		{9 * time.Second, "5-10s"}, {time.Minute, "10s+"},
	}
	for _, c := range cases {
		if got := privacy.DurationBucket(c.d); got != c.want {
			t.Errorf("DurationBucket(%v) = %s, want %s", c.d, got, c.want)
		}
	}
}

func TestBucketsMatchRegistry(t *testing.T) {
	p := starterPolicy(t)
	a, _ := p.Attribute("omniview.count_bucket")
	for _, b := range privacy.CountBuckets() {
		if !a.AllowsValue(b) {
			t.Errorf("registry lacks count bucket %q", b)
		}
	}
	d, _ := p.Attribute("omniview.duration_bucket")
	for _, b := range privacy.DurationBuckets() {
		if !d.AllowsValue(b) {
			t.Errorf("registry lacks duration bucket %q", b)
		}
	}
}

func TestCreateKeyWithoutLinksNeverOverwrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pseudonym.key")
	var wg sync.WaitGroup
	keys := make([][]byte, 16)
	for i := range keys {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			k, err := privacy.CreateKeyWithoutLinks(path)
			if err != nil {
				t.Error(err)
			}
			keys[i] = k
		}(i)
	}
	wg.Wait()
	onDisk, err := privacy.LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if !bytes.Equal(k, onDisk) {
			t.Fatal("a creator returned a key that is not the one on disk")
		}
	}
}
