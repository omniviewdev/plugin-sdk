package privacy_test

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

func TestScrubberTable(t *testing.T) {
	s := privacy.NewScrubber()
	cases := []struct {
		name, in, want string
	}{
		// Home directories.
		{"macos home", "open /Users/alice/.kube/config: no such file", "open /Users/<user>/.kube/config: no such file"},
		{"linux home", "stat /home/bob.smith/src/app/main.go", "stat /home/<user>/src/app/main.go"},
		{"linux home end", "cd /home/carol", "cd /home/<user>"},
		{
			"windows home",
			`C:\Users\Dave\AppData\Roaming\omniview\config.yaml`,
			`C:\Users\<user>\AppData\Roaming\omniview\config.yaml`,
		},
		{"windows forward slash", "D:/Users/erin/kube", "D:/Users/<user>/kube"},
		{"windows json escaped", `"path":"C:\\Users\\frank\\.kube\\config"`, `"path":"C:\\Users\\<user>\\.kube\\config"`},
		{
			"go stack frame",
			"\t/Users/alice/go/pkg/mod/github.com/x/y@v1.2.3/z.go:42 +0x1d",
			"\t/Users/<user>/go/pkg/mod/github.com/x/y@v1.2.3/z.go:42 +0x1d",
		},
		{"not a home", "/usr/local/go/src/runtime/panic.go:770", "/usr/local/go/src/runtime/panic.go:770"},
		// URLs.
		{
			"https url",
			`Get "https://api.prod.example.com:6443/api/v1/namespaces/payments/pods?limit=500": dial tcp`,
			`Get "https://<host>": dial tcp`,
		},
		{"url with userinfo", "proxy http://user:pass@10.0.0.1:3128/ refused", "proxy http://<host> refused"},
		{"ipv6 url", "dial https://[2001:db8::1]:443/x", "dial https://<host>"},
		{"file url", "file:///home/alice/x.yaml", "file://<host>"},
		// Tokens.
		{"bearer", "Authorization: Bearer abcdefghijklmnop.qrstuv", "Authorization: Bearer <token>"},
		{"jwt", "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.c2lnbmF0dXJl here", "token <jwt> here"},
		{"aws key", "using AKIAIOSFODNN7EXAMPLE now", "using <aws-key> now"},
		{"github token", "ghp_abcdefghijklmnopqrstuvwxyz0123456789 leaked", "<token> leaked"},
		{"github pat", "github_pat_11ABCDEFG0123456789_abcdefghijklmnop", "<token>"},
		{"gitlab", "glpat-abcdefghij0123456789xyz", "<token>"},
		{"kv secret", "password=hunter2 user=x", "password=<redacted> user=x"},
		{"kv quoted", `client_secret: "s3cr3t value"`, `client_secret: "<redacted>"`},
		{"kv json", `{"password":"hunter2","user":"x"}`, `{"password":"<redacted>","user":"x"}`},
		{"kv json escaped quote", `{"token": "a\"b c"}`, `{"token": "<redacted>"}`},
		{"kv json in json", `{\"api_key\":\"k\\\"y z\",\"n\":1}`, `{\"api_key\":\"<redacted>\",\"n\":1}`},
		{"kv single quoted key", `{'secret': 'x y'}`, `{'secret': '<redacted>'}`},
		{"kv api key", "OMNIVIEW_API_KEY=abc123;", "OMNIVIEW_API_KEY=<redacted>;"},
		// Cloud contexts.
		{
			"eks arn",
			"context arn:aws:eks:us-west-2:123456789012:cluster/prod-payments not found",
			"context <eks-cluster> not found",
		},
		{"eks govcloud", "arn:aws-us-gov:eks:us-gov-west-1:123456789012:cluster/x", "<eks-cluster>"},
		{"iam arn", "assume arn:aws:iam::123456789012:role/Admin failed", "assume <arn> failed"},
		{"gke", "context gke_my-project-123_us-central1-a_prod-cluster unreachable", "context <gke-cluster> unreachable"},
		// Personal data.
		{"email", "invited alice.smith+test@example.co.uk to team", "invited <email> to team"},
		{"ipv4", "dial tcp 192.168.1.20:6443: i/o timeout", "dial tcp <ip>:6443: i/o timeout"},
		{"not ipv4", "value 999.1.1.1 stays", "value 999.1.1.1 stays"},
		{"ipv6", "listen on fe80::1ff:fe23:4567:890a%en0 failed", "listen on <ip> failed"},
		{"ipv6 loopback", "connect [::1]:8080", "connect [<ip>]:8080"},
		{"timestamp not ipv6", "at 12:34:56 the call failed", "at 12:34:56 the call failed"},
		{"cpp scope not ipv6", "std::string and a::b::c", "std::string and a::b::c"},
		{"uuid", "pod 3f2a9c1e-7b4d-4e8a-9f00-123456789abc gone", "pod <uuid> gone"},
		{"hex blob", "sha 0123456789abcdef0123456789abcdef0123 ok", "sha <hex> ok"},
		{"base64 blob", "key dGhpc0lzQVNlY3JldEtleVdpdGhNaXhlZENhc2UxMjM0NTY3ODkw end", "key <blob> end"},
		{
			"long go symbol kept",
			"github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin.(*Controller).Run",
			"github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin.(*Controller).Run",
		},
		{
			"go address kept",
			"main.main()\n\t/app/main.go:12 +0x1d fp=0xc000052f50 sp=0xc000052f38",
			"main.main()\n\t/app/main.go:12 +0x1d fp=0xc000052f50 sp=0xc000052f38",
		},
		{"version kept", "omniview v1.47.0 go1.27.5", "omniview v1.47.0 go1.27.5"},
		{"empty", "", ""},
		{"combo", "alice@example.com at /home/alice from 10.1.2.3", "<email> at /home/<user> from <ip>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := s.Scrub(c.in)
			if got != c.want {
				t.Errorf("Scrub(%q)\n got: %q\nwant: %q", c.in, got, c.want)
			}
			if again := s.Scrub(got); again != got {
				t.Errorf("not idempotent: %q -> %q", got, again)
			}
		})
	}
}

func TestScrubberLiterals(t *testing.T) {
	s := privacy.NewScrubber(
		privacy.WithLiteral("alice", privacy.PlaceholderUser),
		privacy.WithLiteral("build-box-7", privacy.PlaceholderHost),
		privacy.WithLiteral("ab", "<x>"),
	)
	got := s.Scrub("Alice ran on build-box-7.local as alice; malice and alicex stay; ab stays")
	want := "<user> ran on <host>.local as <user>; malice and alicex stay; ab stays"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestScrubberLiteralInsidePlaceholder(t *testing.T) {
	s := privacy.NewScrubber(privacy.WithLiteral("user", privacy.PlaceholderUser))
	got := s.Scrub("user logged in from /home/user/x as user")
	want := "<user> logged in from /home/<user>/x as <user>"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if again := s.Scrub(got); again != got {
		t.Errorf("not idempotent: %q -> %q", got, again)
	}
}

func TestScrubberMaxLenExpansionIdempotent(t *testing.T) {
	s := privacy.NewScrubber(privacy.WithMaxLen(10))
	got, cut := s.ScrubTruncated("/home/a/x")
	if !cut {
		t.Error("expanded output cut to the cap but not reported as truncated")
	}
	if again := s.Scrub(got); again != got {
		t.Errorf("not idempotent: %q -> %q", got, again)
	}
	if _, cut = s.ScrubTruncated("short"); cut {
		t.Error("short input reported as truncated")
	}
}

func TestScrubberLocalIdentity(t *testing.T) {
	s := privacy.NewScrubber(privacy.WithLocalIdentity())
	if privacy.LiteralCount(s) == 0 {
		t.Skip("no local identity available")
	}
	// Must not panic and must stay idempotent on ordinary text.
	in := "plain message with no identity"
	if got := s.Scrub(in); s.Scrub(got) != got {
		t.Error("not idempotent")
	}
}

func TestScrubberMaxLen(t *testing.T) {
	s := privacy.NewScrubber(privacy.WithMaxLen(10))
	got := s.Scrub("ééééééééééé") // 2 bytes each
	if !utf8.ValidString(got) || len(got) > 10 {
		t.Errorf("bad truncation %q", got)
	}
}

func TestScrubberCustomRule(t *testing.T) {
	s := privacy.NewScrubber(privacy.WithRule("ticket", regexpMust(`TICKET-\d+`), "<ticket>"))
	if got := s.Scrub("see TICKET-1234"); got != "see <ticket>" {
		t.Errorf("got %q", got)
	}
}

func TestScrubInvalidUTF8(t *testing.T) {
	got := privacy.Scrub("bad \xff\xfe bytes /home/zed/x")
	if !utf8.ValidString(got) || !strings.Contains(got, "/home/<user>/x") {
		t.Errorf("got %q", got)
	}
}

func TestBlockedValuePatternsCompile(t *testing.T) {
	for _, p := range privacy.BlockedValuePatterns() {
		if _, err := regexp.Compile(p); err != nil {
			t.Errorf("pattern %q: %v", p, err)
		}
	}
}

func FuzzScrubber(f *testing.F) {
	seeds := []string{
		"", "/Users/a/b", `C:\Users\x\y`, "a@b.cc", "1.2.3.4", "::1", "fe80::1%eth0",
		"https://x.y/z", "Bearer abcdefghijk", "eyJabcdef.eyJabcdef.sig", "AKIAIOSFODNN7EXAMPLE",
		"arn:aws:eks:us-east-1:123456789012:cluster/c", "gke_p_z_c", "password=x", "\xff\xfe",
		"/home/<user>/x", "https://<host>", "a::b::c", "12:34:56", "dGhpc0lzQVNlY3JldEtleVdpdGhNaXhlZENhc2UxMjM0NTY3ODkw",
		"x@1.2.3.4.com", "http://a@b.cc/1.2.3.4", "token: 'abc' secret=\"x y\"",
		`{"password":"a\"b"}`, `{\"token\":\"a\\\"b\"}`, "user <user> <use",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	s := privacy.NewScrubber(privacy.WithLiteral("alice", privacy.PlaceholderUser))
	f.Fuzz(func(t *testing.T, in string) {
		out := s.Scrub(in) // must not panic
		if !utf8.ValidString(out) {
			t.Fatalf("invalid utf8 output for %q", in)
		}
		if again := s.Scrub(out); again != out {
			t.Fatalf("not idempotent:\n in:  %q\n out: %q\n out2:%q", in, out, again)
		}
	})
}

func BenchmarkScrub(b *testing.B) {
	cases := map[string]string{
		"clean-short": "context deadline exceeded",
		"dirty-short": `Get "https://10.0.0.5:6443/api/v1/namespaces/team-a/pods?token=abc": ` +
			`dial tcp 10.0.0.5:6443: connect: connection refused`,
		"stack-4KB": strings.Repeat("goroutine 1 [running]:\nmain.main()\n\t/home/alice/src/app/main.go:12 +0x1d\n", 52),
	}
	for name, in := range cases {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(in)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = privacy.Scrub(in)
			}
		})
	}
}
