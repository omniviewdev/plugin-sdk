package pack_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// packed is a backend plugin's archive for this platform, the tools that made it and its members.
func packed(t *testing.T) (built, []string, map[string]entry) {
	t.Helper()
	b := fake(t)
	opts := backendPlugin(t, b)
	_, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	names, members := read(t, filepath.Join(opts.Out, "backend-"+hostPlatform+".tar.gz"))
	return b, names, members
}

func gzipped(t *testing.T, content []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	_, err := w.Write(content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return out.Bytes()
}

func archiveFile(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin.tar.gz")
	require.NoError(t, os.WriteFile(path, content, 0o600))
	return path
}

func tarred(t *testing.T, headers []tar.Header, contents []string) []byte {
	t.Helper()
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	for i, header := range headers {
		if header.Typeflag == tar.TypeReg {
			header.Size = int64(len(contents[i]))
		}
		require.NoError(t, w.WriteHeader(&header))
		_, err := io.WriteString(w, contents[i])
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return out.Bytes()
}

// remade is the archive of the members, in the order of names.
func remade(t *testing.T, names []string, members map[string]entry) string {
	t.Helper()
	var headers []tar.Header
	var contents []string
	for _, name := range names {
		if member, held := members[name]; held {
			headers = append(headers, tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: member.mode})
			contents = append(contents, member.content)
		}
	}
	return archiveFile(t, gzipped(t, tarred(t, headers, contents)))
}

func changeFacts(t *testing.T, members map[string]entry, change func(*contract.Facts)) {
	t.Helper()
	facts, err := contract.ParseFacts([]byte(members[contract.FactsFile].content))
	require.NoError(t, err)
	change(&facts)
	data, err := contract.MarshalFacts(facts)
	require.NoError(t, err)
	members[contract.FactsFile] = entry{mode: 0o644, content: string(data)}
}

// hostFolder is a host whose kit exports Stack.
func hostFolder(t *testing.T, item string) string {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, "index.json", `{"format":"omniview.contract-index/v1","build":{"owner":"host","version":"0.37.0"},`+
		`"surfaces":[{"id":"host/kit@0","native":"@omniviewdev/kit","revision":0,"kind":["ts"],`+
		`"direction":"provided","items":[{"key":"`+item+`","since":0}]}]}`)
	return dir
}

// verified verifies the archive and holds its report to the schema.
func verified(t *testing.T, b built, opts pack.VerifyOptions) contract.VerifyReport {
	t.Helper()
	// The binary of a verified archive is read from a temporary file, whose path names no platform.
	tools := b.tools()
	tools.BuildInfo = func(string) (*debug.BuildInfo, error) {
		return b.tools().BuildInfo(filepath.Join(hostPlatform, "plugin"))
	}
	report, err := pack.Verify(t.Context(), pack.WithBuildInfo(opts, tools))
	require.NoError(t, err)
	data, err := json.Marshal(report)
	require.NoError(t, err)
	schema, err := jsonschema.NewCompiler().Compile(
		filepath.Join("..", "..", "schema", "contract", "verify-report", "v1.json"))
	require.NoError(t, err)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	require.NoError(t, schema.Validate(document))
	return report
}

func rules(report contract.VerifyReport) []string {
	found := []string{}
	for _, finding := range report.Findings {
		found = append(found, finding.Rule)
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func TestVerifyGivesTheRuleOfEachFault(t *testing.T) { //nolint:gocognit // One table of faults.
	binary := "bin/plugin"
	if strings.HasPrefix(hostPlatform, "windows_") {
		binary += ".exe"
	}
	required := func(surface string) func(t *testing.T, members map[string]entry) {
		return func(t *testing.T, members map[string]entry) {
			t.Helper()
			changeFacts(t, members, func(facts *contract.Facts) {
				for i := range facts.Uses {
					if facts.Uses[i].Surface == surface {
						facts.Uses[i].Required = 9
					}
				}
			})
		}
	}
	for name, c := range map[string]struct {
		change  func(t *testing.T, members map[string]entry)
		host    string
		rules   []string
		verdict contract.VerifyVerdict
	}{
		"as packed": {nil, "export:Stack", []string{}, contract.VerifyPass},
		"lying facts about the binary": {func(_ *testing.T, members map[string]entry) {
			members[binary] = entry{mode: 0o755, content: "another binary"}
		}, "export:Stack", []string{"K005"}, contract.VerifyFail},
		"lying facts about the version": {func(t *testing.T, members map[string]entry) {
			t.Helper()
			changeFacts(t, members, func(facts *contract.Facts) { facts.Plugin.Version = "9.9.9" })
		}, "export:Stack", []string{"K005"}, contract.VerifyFail},
		"lying facts about the manifest": {func(_ *testing.T, members map[string]entry) {
			held := members["plugin.yaml"]
			held.content += "# changed\n"
			members["plugin.yaml"] = held
		}, "export:Stack", []string{"K005"}, contract.VerifyFail},
		"lying facts about the SDK": {func(t *testing.T, members map[string]entry) {
			t.Helper()
			changeFacts(t, members, func(facts *contract.Facts) { facts.Built.SDK = "v0.1.0" })
		}, "export:Stack", []string{"K005"}, contract.VerifyFail},
		"old resource wire": {func(t *testing.T, members map[string]entry) {
			t.Helper()
			changeFacts(t, members, func(facts *contract.Facts) {
				for i := range facts.Uses {
					if facts.Uses[i].Surface == "sdk/resource@5" {
						facts.Uses[i] = contract.Use{Surface: "sdk/resource@4", Items: []string{}}
					}
				}
			})
		}, "export:Stack", []string{"K002"}, contract.VerifyFail},
		"missing kit export": {nil, "export:DataTable", []string{"K004"}, contract.VerifyFail},
		"needs a newer host": {required("host/kit@0"), "export:Stack", []string{"K003"}, contract.VerifyFail},
		"no facts": {func(_ *testing.T, members map[string]entry) {
			delete(members, contract.FactsFile)
		}, "export:Stack", []string{"K007"}, contract.VerifyUnverified},
		"facts that are not facts": {func(_ *testing.T, members map[string]entry) {
			members[contract.FactsFile] = entry{mode: 0o644, content: `{"c4n4ry":1}`}
		}, "export:Stack", []string{contract.RuleFactsInvalid}, contract.VerifyFail},
		"a manifest that does not load": {func(_ *testing.T, members map[string]entry) {
			members["plugin.yaml"] = entry{mode: 0o644, content: "c4n4ry: [\n"}
		}, "export:Stack", []string{"K005", "K009"}, contract.VerifyFail},
		"no host": {nil, "", []string{contract.RuleNoHost}, contract.VerifyUnverified},
	} {
		t.Run(name, func(t *testing.T) {
			b, names, members := packed(t)
			if c.change != nil {
				c.change(t, members)
			}
			opts := pack.VerifyOptions{Archive: remade(t, names, members)}
			if c.host != "" {
				opts.Host, opts.HostSDK = hostFolder(t, c.host), b.sdk
			}
			report := verified(t, b, opts)
			require.Equal(t, c.rules, rules(report), "%+v", report.Findings)
			require.Equal(t, c.verdict, report.Verdict)
		})
	}
}

// against is the options of a check of the archive against the host that offers what the fixtures use.
func against(t *testing.T, b built, archive string) pack.VerifyOptions {
	t.Helper()
	return pack.VerifyOptions{Archive: archive, Host: hostFolder(t, "export:Stack"), HostSDK: b.sdk}
}

// A data file is held to its validator, as the pack holds it.
func TestVerifyValidatesTheDataFiles(t *testing.T) {
	dir := fixture(t, "data-only")
	opts := pack.Options{Dir: dir, Out: filepath.Join(dir, "dist")}
	_, err := pack.Build(t.Context(), opts)
	require.NoError(t, err)
	names, members := read(t, filepath.Join(opts.Out, "data-only.tar.gz"))
	b := fake(t)
	clean := verified(t, b, against(t, b, remade(t, names, members)))
	require.Empty(t, clean.Findings)

	for name, change := range map[string][2]string{
		"a check pack": {"data-only/node.drift", "data-only/node.not-ready"},
		"a schema":     {"omniview.checks/v1", "c4n4ry"},
	} {
		changed := members["checks/nodes.yaml"]
		changed.content = strings.Replace(changed.content, change[0], change[1], 1)
		require.NotEqual(t, members["checks/nodes.yaml"].content, changed.content)
		other := map[string]entry{}
		for n, m := range members {
			other[n] = m
		}
		other["checks/nodes.yaml"] = changed
		report := verified(t, b, against(t, b, remade(t, names, other)))
		require.Equal(t, []string{"K010"}, rules(report), name)
		require.Equal(t, "checks/nodes.yaml", report.Findings[0].File, name)
		require.NotContains(t, report.Findings[0].Message, "c4n4ry", name)
	}
	delete(members, "agent/instructions.md")
	report := verified(t, b, against(t, b, remade(t, names, members)))
	require.Equal(t, []string{"K010"}, rules(report))
}

func TestAHostileArchiveIsRefused(t *testing.T) {
	regular := func(name string) tar.Header { return tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644} }
	one := func(t *testing.T, header tar.Header) []byte {
		t.Helper()
		return gzipped(t, tarred(t, []tar.Header{header}, []string{""}))
	}
	huge := func(t *testing.T) []byte {
		t.Helper()
		var out bytes.Buffer
		header := regular("bin/plugin")
		header.Size = 2 << 30
		require.NoError(t, tar.NewWriter(&out).WriteHeader(&header))
		return gzipped(t, out.Bytes())
	}
	many := func(t *testing.T) []byte {
		t.Helper()
		headers, contents := []tar.Header{}, []string{}
		for i := range 16385 {
			headers, contents = append(headers, regular("assets/"+strconv.Itoa(i))), append(contents, "")
		}
		return gzipped(t, tarred(t, headers, contents))
	}
	for name, c := range map[string]struct {
		archive func(t *testing.T) []byte
		limit   int64
	}{
		"a huge header size": {huge, 0},
		"too many entries":   {many, 0},
		"a bomb": {func(t *testing.T) []byte {
			t.Helper()
			return gzipped(t, make([]byte, 1<<16))
		}, 1 << 12},
		"too large when compressed": {func(t *testing.T) []byte {
			t.Helper()
			return gzipped(t, tarred(t, []tar.Header{regular("a")}, []string{"a"}))
		}, 8},
		"a link": {func(t *testing.T) []byte {
			t.Helper()
			return one(t, tar.Header{Typeflag: tar.TypeSymlink, Name: "a", Linkname: "/etc/passwd"})
		}, 0},
		"a device": {func(t *testing.T) []byte {
			t.Helper()
			return one(t, tar.Header{Typeflag: tar.TypeChar, Name: "a"})
		}, 0},
		"a path that leaves": {func(t *testing.T) []byte { t.Helper(); return one(t, regular("../x")) }, 0},
		"an absolute path":   {func(t *testing.T) []byte { t.Helper(); return one(t, regular("/x")) }, 0},
		"a name twice": {func(t *testing.T) []byte {
			t.Helper()
			return gzipped(t, tarred(t, []tar.Header{regular("a"), regular("a")}, []string{"", ""}))
		}, 0},
		"two spellings": {func(t *testing.T) []byte {
			t.Helper()
			return gzipped(t, tarred(t, []tar.Header{regular("a"), regular("A")}, []string{"", ""}))
		}, 0},
		"a cut gzip": {func(t *testing.T) []byte {
			t.Helper()
			whole := gzipped(t, tarred(t, []tar.Header{regular("bin/plugin")}, []string{"binary"}))
			return whole[:len(whole)-4]
		}, 0},
		"not an archive": {func(*testing.T) []byte { return []byte("c4n4ry") }, 0},
		"a manifest over its bound": {func(t *testing.T) []byte {
			t.Helper()
			return gzipped(t, tarred(t, []tar.Header{regular("plugin.yaml")},
				[]string{strings.Repeat("a", 256<<10+1)}))
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			data := c.archive(t)
			path := archiveFile(t, data)
			temp := t.TempDir()
			t.Setenv("TMPDIR", temp)
			opts := pack.VerifyOptions{Archive: path}
			if c.limit != 0 {
				opts = pack.WithLimits(opts, c.limit, 16384)
			}
			report, err := pack.Verify(t.Context(), opts)
			var refused *pack.ArchiveError
			require.ErrorAs(t, err, &refused)
			require.NotContains(t, err.Error(), "c4n4ry")
			require.Empty(t, report.Format)
			left, err := os.ReadDir(temp)
			require.NoError(t, err)
			require.Empty(t, left)
		})
	}
}

// Nothing of an archive is executed, and nothing is written outside a temporary folder that is gone afterwards.
func TestVerifyExecutesNothing(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	_, names, members := packed(t)
	members["bin/plugin"] = entry{mode: 0o755, content: "#!/bin/sh\ntouch " + marker + "\n"}
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	report, err := pack.Verify(t.Context(), pack.VerifyOptions{Archive: remade(t, names, members)})
	require.NoError(t, err)
	require.Contains(t, rules(report), "K005")
	require.NoFileExists(t, marker)
	left, err := os.ReadDir(temp)
	require.NoError(t, err)
	require.Empty(t, left)
}

func FuzzVerify(f *testing.F) {
	var seed bytes.Buffer
	compressed := gzip.NewWriter(&seed)
	archive := tar.NewWriter(compressed)
	for name, content := range map[string]string{
		"plugin.yaml": "id: a\nversion: 1.0.0\nname: A\n", "contract.json": "{}", "bin/plugin": "x",
	} {
		require.NoError(f, archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}))
		_, err := io.WriteString(archive, content)
		require.NoError(f, err)
	}
	require.NoError(f, archive.Close())
	require.NoError(f, compressed.Close())
	f.Add(seed.Bytes())
	f.Add(seed.Bytes()[:len(seed.Bytes())/2])
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "a.tar.gz")
		require.NoError(t, os.WriteFile(path, data, 0o600))
		report, err := pack.Verify(t.Context(), pack.WithLimits(pack.VerifyOptions{Archive: path}, 1<<20, 64))
		if err == nil {
			require.Equal(t, contract.VerifyFormat, report.Format)
		}
	})
}
