package release_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/release"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// fixture is a throwaway repository with a bare origin of its own, never the real remote: every test makes one in a
// temp dir, and the release code runs against it.
type fixture struct {
	// ownGoMod is set by a test that writes the go.mod of the Go template itself.
	ownGoMod bool
	t        *testing.T
	origin   string
	dir      string
}

// isolatedEnvironment is the environment of a git that runs in the fixture: the caller's, without any GIT_ variable
// (the ones that point git at another repository, another index, or other configuration among them), with HOME and the
// configuration files pointed at the empty ones that isolateProcess made in a temporary folder. A test that did not
// call it (newFixture does) is refused: its git would read the configuration of the person who runs the tests.
func isolatedEnvironment(t *testing.T) []string {
	t.Helper()
	dir := os.Getenv("HOME")
	insideTemp(t, dir)
	require.FileExists(t, filepath.Join(dir, "gitconfig"), "the test isolated its environment (isolateProcess)")
	env := make([]string, 0, len(os.Environ())+6)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "GIT_") && name != "HOME" && name != "XDG_CONFIG_HOME" {
			env = append(env, entry)
		}
	}
	return append(env, "HOME="+dir, "XDG_CONFIG_HOME="+dir, "GIT_CONFIG_GLOBAL="+filepath.Join(dir, "gitconfig"),
		"GIT_CONFIG_SYSTEM="+filepath.Join(dir, "gitconfig"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
}

// isolateProcess gives the test process the same environment for the release code that runs in it: no GIT_ variable
// and the empty configurations, restored when the test ends. A test that sets one of them after this does so on
// purpose.
func isolateProcess(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "") // Registers the restore.
			require.NoError(t, os.Unsetenv(name))
		}
	}
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gitconfig"), nil, 0o600))
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(dir, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

// insideTemp refuses a directory that is not inside the temporary folder: a test that runs git, commits, resets or
// pushes must never do it in a repository that it did not make.
func insideTemp(t *testing.T, dir string) {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err, "git runs in a folder that is there: %s", dir)
	temp, err := filepath.EvalSymlinks(os.TempDir())
	require.NoError(t, err)
	rel, err := filepath.Rel(temp, resolved)
	require.NoError(t, err)
	require.False(t, rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)),
		"git runs only inside the temporary folder of the test, not in %s", dir)
}

// git runs git in dir, a folder of the test's own temporary repositories, in an environment that holds nothing of the
// person who runs the tests.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	insideTemp(t, dir)
	cmd := exec.CommandContext(t.Context(), "git",
		append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
			"-c", "tag.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Env = isolatedEnvironment(t)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// surface is a snapshot of one surface with the given keys, all introduced at revision 0 but the last, which is
// introduced at the revision.
func surface(id string, revision int, keys ...string) contract.Snapshot {
	items := make([]contract.Item, len(keys))
	for i, key := range keys {
		items[i] = contract.Item{Key: key}
	}
	if revision > 0 && len(items) > 0 {
		items[len(items)-1].Since = revision
	}
	snapshot := contract.Snapshot{
		ID: id, Native: "Native", Revision: revision, Kind: []string{contract.KindProto}, Direction: contract.Both,
		Items: items,
	}
	snapshot.Digest = contract.ItemsDigest(items)
	return snapshot
}

// commitSnapshots replaces the snapshot files and the index of the repository with the given surfaces and commits.
func (f *fixture) commitSnapshots(message string, surfaces ...contract.Snapshot) {
	f.t.Helper()
	require.NoError(f.t, os.RemoveAll(filepath.Join(f.dir, "pkg", "contract", "snapshots")))
	for _, s := range surfaces {
		data, err := contract.MarshalSnapshot(s)
		require.NoError(f.t, err)
		write(f.t, f.dir, filepath.Join("pkg", "contract", "snapshots", contract.SnapshotFile(s.ID)), string(data))
	}
	index, err := contract.MarshalIndex(contract.Index{
		Format: contract.IndexFormat, Build: contract.Build{Owner: contract.IndexOwnerSDK, Version: "dev"},
		Surfaces: surfaces,
	})
	require.NoError(f.t, err)
	write(f.t, f.dir, filepath.Join("pkg", "contract", "index.json"), string(index))
	git(f.t, f.dir, "add", "-A")
	git(f.t, f.dir, "commit", "-q", "-m", message)
}

// newFixture is a repository at main with the committed snapshots of two surfaces, tagged v0.1.0 (annotated) and pushed
// to its origin.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	isolateProcess(t)
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	git(t, root, "init", "-q", "--bare", "-b", "main", origin)
	dir := filepath.Join(root, "work")
	git(t, root, "clone", "-q", origin, dir)
	git(t, dir, "checkout", "-q", "-b", "main")
	f := &fixture{t: t, origin: origin, dir: dir}
	write(t, dir, "README.md", "readme\n")
	write(t, dir, templateFile, templateJSON(nightly))
	// The Go template requires the release that is asked for. It is kept out of the history, so that run can write it for
	// each release that a test asks for and leave the tree clean.
	write(t, dir, ".git/info/exclude", "/"+goModFile+"\n")
	write(t, dir, goModFile, goModTemplate("v0.2.0"))
	f.commitSnapshots("first", surface("sdk/a@1", 1, "rpc:a", "rpc:b"), surface("sdk/b@1", 0, "rpc:c"))
	git(t, dir, "tag", "-a", "v0.1.0", "-m", "v0.1.0")
	git(t, dir, "push", "-q", "origin", "main", "--tags")
	return f
}

func (f *fixture) push() {
	f.t.Helper()
	git(f.t, f.dir, "push", "-q", "origin", "main")
}

// refs is every local branch and tag and the commit it names, which a read-only run must leave as it was. (The fetch
// of a run may move the remote-tracking refs, which are not the tree's own.)
func (f *fixture) refs() string {
	return git(f.t, f.dir, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags")
}

func (f *fixture) head() string { return git(f.t, f.dir, "rev-parse", "HEAD") }

// recorder is the tools of a release whose programs all pass: buf, apidiff and the contract check, which records its
// arguments, and fails with err when it is given one.
type recorder struct {
	calls [][2]string
	err   error
}

// tools are the recorder's, over a runner that does what a clean tree gets from buf and apidiff.
func (r *recorder) tools() release.ProtoTools {
	tools := (&commands{}).tools()
	tools.ContractCheck = func(_ context.Context, dir, previous string) error {
		r.calls = append(r.calls, [2]string{dir, previous})
		return r.err
	}
	return tools
}

func (f *fixture) run(options release.Options, tools release.ProtoTools) (release.Plan, error) {
	f.t.Helper()
	options.Dir = f.dir
	if !f.ownGoMod {
		write(f.t, f.dir, goModFile, goModTemplate("v"+strings.TrimPrefix(options.Version, "v")))
	}
	if options.Date == "" {
		options.Date = "2026-01-02"
	}
	var out bytes.Buffer
	options.Stdout = &out
	return release.Run(f.t.Context(), options, tools)
}

func refusal(t *testing.T, err error) release.Reason {
	t.Helper()
	var refused *release.RefusalError
	require.ErrorAs(t, err, &refused, "not a refusal: %v", err)
	require.NotEmpty(t, refused.Error())
	return refused.Reason
}

// The version is checked before anything else, and is text that cannot be anything but a version: semver, with or
// without the v, no leading zero, no shell, no path.
func TestTheVersionIsValidatedFirst(t *testing.T) {
	f := newFixture(t)
	for _, bad := range []string{
		"", "1", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.03", "v", "vv1.2.3", "1.2.3-", "1.2.3+build", "1.2.3-rc 1",
		"1.2.3; touch x", "$(id)", "../1.2.3", "1.2.3\n", "-1.2.3", "1.2.3-é", strings.Repeat("1", 200) + ".0.0",
		"latest", "main",
	} {
		rec := &recorder{}
		_, err := f.run(release.Options{Version: bad, NoFetch: true}, rec.tools())
		require.Equal(t, release.ReasonSemver, refusal(t, err), "%q", bad)
		require.Empty(t, rec.calls, "nothing runs for a version that is not one: %q", bad)
	}
	for _, good := range []string{"0.2.0", "v0.2.0", "0.2.0-rc.1", "1.0.0"} {
		_, err := f.run(release.Options{Version: good, NoFetch: true}, (&recorder{}).tools())
		require.NoError(t, err, good)
	}
}

// A version is above the latest tag: equal and lower are refused, and a release candidate is below its release.
func TestTheVersionIsAboveThePreviousTag(t *testing.T) {
	f := newFixture(t)
	for _, version := range []string{"0.1.0", "v0.1.0", "0.0.9", "0.1.0-rc.1"} {
		_, err := f.run(release.Options{Version: version, NoFetch: true}, (&recorder{}).tools())
		require.Equal(t, release.ReasonNotGreater, refusal(t, err), version)
	}
	git(f.t, f.dir, "commit", "-q", "--allow-empty", "-m", "more")
	git(f.t, f.dir, "tag", "-a", "v0.2.0", "-m", "v0.2.0")
	f.push()
	git(f.t, f.dir, "push", "-q", "origin", "--tags")
	for _, version := range []string{"0.2.0", "0.1.5", "0.2.0-rc.1"} {
		_, err := f.run(release.Options{Version: version, NoFetch: true}, (&recorder{}).tools())
		require.Equal(t, release.ReasonNotGreater, refusal(t, err), version)
	}
	_, err := f.run(release.Options{Version: "0.2.1", NoFetch: true}, (&recorder{}).tools())
	require.NoError(t, err)
	_, err = f.run(release.Options{Version: "0.2.1-rc.1", NoFetch: true}, (&recorder{}).tools())
	require.NoError(t, err, "a release candidate of the next version is above the last release")
}

// The previous tag is the one git describe finds, and the caller may name another; a tag that is not a version is not
// one, and no tag at all is a refusal.
func TestThePreviousTag(t *testing.T) {
	f := newFixture(t)
	git(f.t, f.dir, "commit", "-q", "--allow-empty", "-m", "more")
	git(f.t, f.dir, "tag", "-a", "v0.1.5", "-m", "v0.1.5")
	git(f.t, f.dir, "tag", "-a", "vnext", "-m", "not a version")
	git(f.t, f.dir, "tag", "-a", "v1.x", "-m", "not a version")
	f.push()
	git(f.t, f.dir, "push", "-q", "origin", "--tags")

	rec := &recorder{}
	plan, err := f.run(release.Options{Version: "0.2.0", NoFetch: true}, rec.tools())
	require.NoError(t, err)
	require.Equal(t, "v0.1.5", plan.Previous)
	require.Equal(t, "v0.1.5", plan.Latest)
	require.Equal(t, [][2]string{{f.dir, "v0.1.5"}}, rec.calls)

	// A tag named with --previous is the comparison of the section; the release is still checked against the latest.
	rec = &recorder{}
	plan, err = f.run(release.Options{Version: "0.2.0", Previous: "v0.1.0", NoFetch: true}, rec.tools())
	require.NoError(t, err)
	require.Equal(t, "v0.1.0", plan.Previous)
	require.Equal(t, "v0.1.5", plan.Latest)
	require.Equal(t, [][2]string{{f.dir, "v0.1.5"}}, rec.calls)

	for _, bad := range []string{"v9.9.9", "main", "v0.1.0; id", "--output=x", "HEAD"} {
		_, err = f.run(release.Options{Version: "0.2.0", Previous: bad, NoFetch: true}, (&recorder{}).tools())
		require.Equal(t, release.ReasonNoPrevious, refusal(t, err), bad)
	}

	fresh := t.TempDir()
	git(t, fresh, "init", "-q", "-b", "main")
	git(t, fresh, "commit", "-q", "--allow-empty", "-m", "x")
	options := release.Options{Dir: fresh, Version: "0.1.0", NoFetch: true, Stdout: &bytes.Buffer{}}
	_, err = release.Run(t.Context(), options, (&recorder{}).tools())
	require.Error(t, err)
}

// A dry run, which is the only run without --write, changes nothing: no ref, no file, no index, no tag, no push. It
// says what it would do, and the tag it names is an annotated one on the exact commit of origin/main.
func TestADryRunChangesNothing(t *testing.T) {
	f := newFixture(t)
	before, head := f.refs(), f.head()
	originBefore := git(t, f.origin, "for-each-ref", "--format=%(refname) %(objectname)")

	var out bytes.Buffer
	plan, err := release.Run(t.Context(), release.Options{
		Dir: f.dir, Version: "0.2.0", Date: "2026-01-02", Stdout: &out,
	}, (&recorder{}).tools())
	require.NoError(t, err)

	require.Equal(t, before, f.refs())
	require.Equal(t, head, f.head())
	require.Equal(t, originBefore, git(t, f.origin, "for-each-ref", "--format=%(refname) %(objectname)"))
	require.Empty(t, git(t, f.dir, "status", "--porcelain"))
	require.NoFileExists(t, filepath.Join(f.dir, "CHANGELOG.md"))

	require.Equal(t, "v0.2.0", plan.Tag)
	require.Equal(t, head, plan.Commit)
	require.Equal(t, `git tag -a v0.2.0 `+head+` -m "plugin-sdk v0.2.0"`, plan.TagCommand)
	require.Equal(t, "git push origin v0.2.0", plan.PushCommand)
	text := out.String()
	require.Contains(t, text, "dry run")
	require.Contains(t, text, plan.TagCommand)
	require.Contains(t, text, plan.PushCommand)
	require.Contains(t, text, "## v0.2.0 - 2026-01-02")
	require.Empty(t, git(t, f.dir, "tag", "--list", "v0.2.0"), "the script never tags")
}

// The release refuses a tree that is not exactly origin/main: uncommitted or untracked files, another branch, a commit
// that origin has not, a commit that origin has and the tree lacks. Each refusal names its reason and changes nothing.
func TestTheReleaseRefusesATreeThatIsNotOriginMain(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*fixture)
		reason  release.Reason
	}{
		"a modified file":   {func(f *fixture) { write(f.t, f.dir, "README.md", "changed\n") }, release.ReasonDirty},
		"an untracked file": {func(f *fixture) { write(f.t, f.dir, "new.txt", "x\n") }, release.ReasonDirty},
		"a staged file": {func(f *fixture) {
			write(f.t, f.dir, "staged.txt", "x\n")
			git(f.t, f.dir, "add", "staged.txt")
		}, release.ReasonDirty},
		"another branch":  {func(f *fixture) { git(f.t, f.dir, "checkout", "-q", "-b", "feature") }, release.ReasonBranch},
		"a detached head": {func(f *fixture) { git(f.t, f.dir, "checkout", "-q", "--detach") }, release.ReasonBranch},
		"a commit that origin does not have": {func(f *fixture) {
			git(f.t, f.dir, "commit", "-q", "--allow-empty", "-m", "local only")
		}, release.ReasonNotAtOrigin},
		"a commit that this tree does not have": {func(f *fixture) {
			other := filepath.Join(filepath.Dir(f.dir), "other")
			git(f.t, filepath.Dir(f.dir), "clone", "-q", f.origin, other)
			git(f.t, other, "commit", "-q", "--allow-empty", "-m", "elsewhere")
			git(f.t, other, "push", "-q", "origin", "main")
		}, release.ReasonNotAtOrigin},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			tc.prepare(f)
			rec := &recorder{}
			before := f.refs()
			_, err := f.run(release.Options{Version: "0.2.0"}, rec.tools())
			require.Equal(t, tc.reason, refusal(t, err))
			require.Empty(t, rec.calls, "the contract check does not run on a tree that is refused")
			require.Equal(t, before, f.refs(), "the fetch of the script moves no local ref")
		})
	}
}

// The contract rules decide: the script runs the check against the latest tag, and a failure is a refusal that does not
// print a tag command.
func TestTheContractRulesMustPass(t *testing.T) {
	f := newFixture(t)
	rec := &recorder{err: errors.New("TestContractChanges failed")}
	var out bytes.Buffer
	_, err := release.Run(t.Context(), release.Options{
		Dir: f.dir, Version: "0.2.0", NoFetch: true, Stdout: &out,
	}, rec.tools())
	require.Equal(t, release.ReasonCheck, refusal(t, err))
	require.Equal(t, [][2]string{{f.dir, "v0.1.0"}}, rec.calls)
	require.NotContains(t, out.String(), "git tag", "a refused release names no tag to cut")
}

// A surface whose major moved since the previous tag (a bump, a removal, a second major beside the first) is a break of
// the contract, and a release says so in its version: the breaking level is the major from 1.0.0, and the minor in
// 0.x, as semver has it. A new surface and a revision that moved are not breaks.
func TestAMovedMajorNeedsABreakingVersion(t *testing.T) {
	bump := func(f *fixture) {
		f.commitSnapshots("bump", surface("sdk/a@2", 0, "rpc:a2"), surface("sdk/b@1", 0, "rpc:c"))
		f.push()
	}
	removal := func(f *fixture) {
		f.commitSnapshots("remove", surface("sdk/a@1", 1, "rpc:a", "rpc:b"))
		f.push()
	}
	second := func(f *fixture) {
		f.commitSnapshots("second major", surface("sdk/a@1", 1, "rpc:a", "rpc:b"), surface("sdk/a@2", 0, "rpc:a2"),
			surface("sdk/b@1", 0, "rpc:c"))
		f.push()
	}
	for name, change := range map[string]func(*fixture){"a bump": bump, "a removal": removal, "a second major": second} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			change(f)
			for _, version := range []string{"0.1.1", "0.1.1-rc.1"} {
				_, err := f.run(release.Options{Version: version, NoFetch: true}, (&recorder{}).tools())
				require.Equal(t, release.ReasonMajorMoved, refusal(t, err), version)
			}
			for _, version := range []string{"0.2.0", "1.0.0"} {
				_, err := f.run(release.Options{Version: version, NoFetch: true}, (&recorder{}).tools())
				require.NoError(t, err, version)
			}
		})
	}

	t.Run("from 1.x the major", func(t *testing.T) {
		f := newFixture(t)
		git(f.t, f.dir, "tag", "-a", "v1.2.3", "-m", "v1.2.3")
		git(f.t, f.dir, "push", "-q", "origin", "--tags")
		bump(f)
		for _, version := range []string{"1.2.4", "1.3.0"} {
			_, err := f.run(release.Options{Version: version, NoFetch: true}, (&recorder{}).tools())
			require.Equal(t, release.ReasonMajorMoved, refusal(t, err), version)
		}
		_, err := f.run(release.Options{Version: "2.0.0", NoFetch: true}, (&recorder{}).tools())
		require.NoError(t, err)
	})

	t.Run("an addition and a new surface are not breaks", func(t *testing.T) {
		f := newFixture(t)
		f.commitSnapshots("add", surface("sdk/a@1", 2, "rpc:a", "rpc:b", "rpc:d"), surface("sdk/b@1", 0, "rpc:c"),
			surface("sdk/c@1", 0, "rpc:e"))
		f.push()
		_, err := f.run(release.Options{Version: "0.1.1", NoFetch: true}, (&recorder{}).tools())
		require.NoError(t, err)
	})
}

// The CHANGELOG section is one line per surface that changed, from the snapshots of the previous tag and the tree:
// revision and items added, a surface that is new, a major that moved with the migration log to read, a surface that is
// gone; unchanged surfaces are not mentioned; the order is by id.
func TestTheChangelogSection(t *testing.T) {
	f := newFixture(t)
	f.commitSnapshots("changes",
		surface("sdk/a@1", 3, "rpc:a", "rpc:b", "rpc:d", "rpc:e"), // revision 1 -> 3, two items added
		surface("sdk/b@2", 0, "rpc:c2"),                           // major 1 -> 2
		surface("sdk/n@1", 0, "rpc:n1", "rpc:n2", "rpc:n3"),       // new
	)
	f.push()
	plan, err := f.run(release.Options{Version: "0.2.0", NoFetch: true}, (&recorder{}).tools())
	require.NoError(t, err)
	require.Equal(t, strings.Join([]string{
		"## v0.2.0 - 2026-01-02",
		"",
		"### Contract changes",
		"",
		"- `sdk/a@1`: revision 1 → 3, 2 items added",
		"- `sdk/b@1` → `sdk/b@2`: the major moved; see the heading ``### `sdk/b@1` → `sdk/b@2` `` in " +
			"[docs/plugins/MIGRATING.md](docs/plugins/MIGRATING.md)",
		"- `sdk/n@1`: new, revision 0, 3 items",
		"",
	}, "\n"), plan.Section)

	// Nothing changed: the section says so.
	same := newFixture(t)
	plan, err = same.run(release.Options{Version: "0.1.1", NoFetch: true}, (&recorder{}).tools())
	require.NoError(t, err)
	require.Equal(t, "## v0.1.1 - 2026-01-02\n\n### Contract changes\n\nNo contract changes.\n", plan.Section)

	// A surface that is gone.
	gone := newFixture(t)
	gone.commitSnapshots("drop", surface("sdk/a@1", 1, "rpc:a", "rpc:b"))
	gone.push()
	plan, err = gone.run(release.Options{Version: "0.2.0", NoFetch: true}, (&recorder{}).tools())
	require.NoError(t, err)
	require.Contains(t, plan.Section, "- `sdk/b@1`: removed\n")
}

// tagBeforeTheSnapshots adds the tag v0.0.5 on a commit from before the snapshots existed (v0.59.0 is such a tag), and
// leaves the work tree on main.
func (f *fixture) tagBeforeTheSnapshots() {
	f.t.Helper()
	git(f.t, f.dir, "checkout", "-q", "--orphan", "old")
	git(f.t, f.dir, "rm", "-rq", "--cached", ".")
	require.NoError(f.t, os.RemoveAll(filepath.Join(f.dir, "pkg")))
	write(f.t, f.dir, "README.md", "old\n")
	git(f.t, f.dir, "add", "-A")
	git(f.t, f.dir, "commit", "-q", "-m", "before snapshots")
	git(f.t, f.dir, "tag", "-a", "v0.0.5", "-m", "v0.0.5")
	git(f.t, f.dir, "checkout", "-q", "-f", "main")
	git(f.t, f.dir, "push", "-q", "origin", "--tags")
}

// A tag from before the snapshots existed holds none: every surface is new, the section says why, the checks still run
// against the tag, and no major is taken to have moved.
func TestAPreviousTagWithNoSnapshots(t *testing.T) {
	f := newFixture(t)
	f.tagBeforeTheSnapshots()
	// It is the only release tag, as v0.59.0 was.
	git(t, f.dir, "tag", "-d", "v0.1.0")
	git(t, f.dir, "push", "-q", "origin", ":refs/tags/v0.1.0")

	rec := &recorder{}
	plan, err := f.run(release.Options{Version: "0.2.0", Previous: "v0.0.5", NoFetch: true}, rec.tools())
	require.NoError(t, err)
	require.Equal(t, [][2]string{{f.dir, "v0.0.5"}}, rec.calls)
	require.Contains(t, plan.Section, "The previous tag, v0.0.5, holds no contract snapshots: every surface is new.")
	require.Contains(t, plan.Section, "- `sdk/a@1`: new, revision 1, 2 items\n")
	require.Contains(t, plan.Section, "- `sdk/b@1`: new, revision 0, 1 item\n")
	require.True(t, plan.NoBaseline)
}

// --write writes the one section into CHANGELOG.md, above the sections that are there, and, when asked, the index of
// this release: the committed index with the version and the commit stamped, which cannot be in the committed file. It
// writes nothing else and touches no ref; and a version that already has its section is refused.
func TestWriteInsertsTheSectionAndStampsTheIndex(t *testing.T) {
	f := newFixture(t)
	refs, head := f.refs(), f.head()
	committedIndex, err := os.ReadFile(filepath.Join(f.dir, "pkg", "contract", "index.json"))
	require.NoError(t, err)
	stamped := filepath.Join(t.TempDir(), "contract-index.json")

	plan, err := f.run(release.Options{Version: "v0.2.0", Write: true, IndexOut: stamped, NoFetch: true},
		(&recorder{}).tools())
	require.NoError(t, err)

	changelog, err := os.ReadFile(filepath.Join(f.dir, "CHANGELOG.md"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(changelog), "# Changelog\n"))
	require.Contains(t, string(changelog), plan.Section)

	data, err := os.ReadFile(stamped)
	require.NoError(t, err)
	index, err := contract.ParseIndex(data)
	require.NoError(t, err)
	require.Equal(t, contract.Build{Owner: contract.IndexOwnerSDK, Version: "0.2.0", Commit: head}, index.Build)
	var committed contract.Index
	committed, err = contract.ParseIndex(committedIndex)
	require.NoError(t, err)
	require.Equal(t, committed.Surfaces, index.Surfaces, "only the build record differs")

	after, err := os.ReadFile(filepath.Join(f.dir, "pkg", "contract", "index.json"))
	require.NoError(t, err)
	require.Equal(t, committedIndex, after, "the committed index stays what the tree generates")
	require.Equal(t, refs, f.refs())
	require.Equal(t, head, f.head())
	require.Equal(t, "?? CHANGELOG.md", git(t, f.dir, "status", "--porcelain"), "CHANGELOG.md is the only change")

	// Committed and merged, the section is there and is right: the release is clear to tag, and nothing more is
	// written. A section that is there and says something else is refused.
	git(t, f.dir, "add", "CHANGELOG.md")
	git(t, f.dir, "commit", "-q", "-m", "changelog")
	f.push()
	again, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, (&recorder{}).tools())
	require.NoError(t, err)
	require.True(t, again.InChangelog)
	require.Empty(t, git(t, f.dir, "status", "--porcelain"), "the section is not written twice")
	other := strings.Replace(string(changelog), "No contract changes.", "- `sdk/x@1`: made up", 1)
	require.NotEqual(t, string(changelog), other)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "CHANGELOG.md"), []byte(other), 0o600))
	git(t, f.dir, "commit", "-q", "-am", "edited by hand")
	f.push()
	_, err = f.run(release.Options{Version: "0.2.0", NoFetch: true}, (&recorder{}).tools())
	require.Equal(t, release.ReasonExists, refusal(t, err))
	git(t, f.dir, "reset", "-q", "--hard", "HEAD~1")
	git(t, f.dir, "push", "-q", "-f", "origin", "main")

	// A second release puts its section above the first.
	_, err = f.run(release.Options{Version: "0.3.0", Write: true, NoFetch: true}, (&recorder{}).tools())
	require.NoError(t, err)
	changelog, err = os.ReadFile(filepath.Join(f.dir, "CHANGELOG.md"))
	require.NoError(t, err)
	text := string(changelog)
	require.Less(t, strings.Index(text, "## v0.3.0"), strings.Index(text, "## v0.2.0"))
	require.Equal(t, 1, strings.Count(text, "# Changelog\n"))
}

// A release is never made on a tag that exists already, whatever the version looks like, and a tag that is not
// reachable from main (another branch's) counts: the version is above every tag of the repository.
func TestAnExistingTagIsRefused(t *testing.T) {
	f := newFixture(t)
	git(f.t, f.dir, "tag", "-a", "v0.3.0", "-m", "another branch's tag")
	git(f.t, f.dir, "tag", "-a", "v0.4.0-rc.1", "-m", "rc")
	git(f.t, f.dir, "push", "-q", "origin", "--tags")
	for _, version := range []string{"0.4.0-rc.1", "0.3.5", "0.4.0-beta.1"} {
		_, err := f.run(release.Options{Version: version, Previous: "v0.1.0", NoFetch: true}, (&recorder{}).tools())
		require.Equal(t, release.ReasonNotGreater, refusal(t, err), version)
	}
}

// The command line: the version, then flags in any order; one place for every refusal (stderr, exit 1, nothing on
// stdout); a dry run prints and exits 0; usage mistakes exit 2.
func TestTheCommandLine(t *testing.T) {
	f := newFixture(t)
	t.Chdir(f.dir)
	var stdout, stderr bytes.Buffer
	tools := (&recorder{}).tools()

	require.Equal(t, 2, release.Main(t.Context(), nil, tools, &stdout, &stderr))
	require.Contains(t, stderr.String(), "usage:")
	stderr.Reset()
	require.Equal(t, 2, release.Main(t.Context(), []string{"0.2.0", "--nope"}, tools, &stdout, &stderr))
	require.Equal(t, 2, release.Main(t.Context(), []string{"0.2.0", "0.3.0"}, tools, &stdout, &stderr))
	require.Equal(t, 2, release.Main(t.Context(), []string{"--write"}, tools, &stdout, &stderr))
	require.Empty(t, stdout.String())

	stderr.Reset()
	require.Equal(t, 1, release.Main(t.Context(), []string{"0.1.0", "--no-fetch"}, tools, &stdout, &stderr))
	require.Contains(t, stderr.String(), "not above")
	require.Empty(t, stdout.String())

	stderr.Reset()
	args := []string{"--no-fetch", "0.2.0", "--date", "2026-01-02"}
	require.Equal(t, 0, release.Main(t.Context(), args, tools, &stdout, &stderr))
	require.Contains(t, stdout.String(), "git tag -a v0.2.0 ")
	require.Empty(t, stderr.String())
	require.Equal(t, 2, release.Main(t.Context(), []string{"0.2.0", "--date", "yesterday"}, tools, &stdout, &stderr))
}

// The releases that the tests above cannot reach by name: the options hold nothing that is read from the environment.
func TestNothingIsReadFromTheEnvironment(t *testing.T) {
	f := newFixture(t)
	t.Setenv("GITHUB_TOKEN", "secret-token-123")
	t.Setenv("GH_TOKEN", "secret-token-123")
	var out bytes.Buffer
	options := release.Options{Dir: f.dir, Version: "0.2.0", NoFetch: true, Stdout: &out, Date: "2026-01-02"}
	_, err := release.Run(t.Context(), options, (&recorder{}).tools())
	require.NoError(t, err)
	require.NotContains(t, out.String(), "secret-token-123")
}
