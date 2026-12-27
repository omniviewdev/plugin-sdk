# Releasing the SDK

Two commands, run by hand by whoever cuts a tag. No workflow calls them. Both are read-only by default; the checks are
in `internal/release` and are tested against throwaway git repositories.

```sh
hack/proto-check.sh [--previous <tag>]
hack/release.sh <version> [--previous <tag>] [--write] [--index-out <file>] [--date YYYY-MM-DD] [--no-fetch]
```

## `hack/proto-check.sh`: what would this tree break?

One command, four steps. Every step runs whatever an earlier one said, so one run shows everything. The previous tag is
the one `git describe` finds, or the one named with `--previous`. Every tool is required: a `buf` or an `apidiff` that
is not installed or does not run fails its step, it is never skipped.

| Step | Decides the exit code | What it does |
| --- | --- | --- |
| `buf lint` | yes, for new findings only | Lints the tree and the previous tag (`buf lint .git#tag=<tag>`) and fails on a finding the tag did not have. The tree carries a backlog of findings (262 at v0.59.0), so lint cannot gate on its own; a finding that only moved to another line is not new. buf's answer is trusted only whole: exit 0 with no output, or exit 100 (buf's findings status) with every line a finding; any other status, a cut or oversized output, or a crash after a finding fails the step. |
| `buf breaking` | yes | `buf breaking --against .git#tag=<tag>` with the `WIRE_JSON` rule set, since several services carry JSON. |
| contract rules | yes | All of `internal/contractgen`: the committed files (the snapshots and the index) are a fresh generation, the change control passes, and, when the previous tag holds snapshots, the tree is compared with them (`-against=<tag> -against-required`). A tag whose snapshots cannot be read fails. |
| `apidiff` | what it lists, no; that it runs, yes | The incompatible changes of the module's Go API since the tag are information and do not fail the check. The tag is unpacked in a temporary folder that is removed; an `apidiff` that is not installed or fails fails the step. |

`buf` and `apidiff` must be on `PATH`, and `buf` able to read its dependencies (`buf.lock`). Nothing else uses the network.

### A previous tag with no snapshot

Tags before the contract snapshots (v0.59.0 is the baseline) hold none. There is then nothing to compare: the contract
step says so and runs the rules that need no baseline (a fresh generation, the change control) with `-against=` given
empty, since left out it defaults to `origin/main`, and `-against <tag>` would fail every surface for not starting at
revision 0. The first snapshot is whatever the next tag carries; the release's CHANGELOG section says "the previous tag
holds no contract snapshots: every surface is new" and lists each surface.

## `hack/release.sh`: is this version clear to tag?

A dry run (no flag) prints what it would do and changes nothing: no file, no ref, no tag. It refuses, in this order:

1. a version that is not `MAJOR.MINOR.PATCH` with an optional `-prerelease` (the leading `v` is optional; no build
   metadata, no leading zero, nothing a shell could read as more);
2. a tree with uncommitted or untracked files;
3. a branch that is not `main`;
4. a `main` that is not exactly `origin/main` (it fetches `origin main` and the tags);
5. no release tag, or a `--previous` that is not a release tag of the repository;
6. a version that is not above the latest release tag (the highest of all of them);
7. without `--write`, a latest release tag whose files are not in `internal/compat/released`
   ([hosts and plugins of different releases](compatibility.md)): `--write` adds them;
8. a surface major that moved since the latest tag (a bump, a removal, a second major beside the first) under a version
   that does not break. The breaking level is the major from 1.0.0 and the minor in 0.x, as semver has it for the SDK
   today: a moved major needs at least the next minor. This is always judged against the latest tag; `--previous` only
   names the tag that the CHANGELOG section compares with and cannot make a moved major pass;
9. a UI template whose pinned version is gone, old or does not fit the newest app build (see
   [The UI template](#the-ui-template)), or an `npm` that does not say what it holds;
10. the whole `proto-check` against the latest tag, before anything is written or printed: a new lint finding, a wire
   break, a failing contract rule, or a `buf`, `apidiff` or `git` that is missing or does not run. Run
   `hack/proto-check.sh` for the report;
11. a `--index-out` that is not a new file outside the working tree and the git directory, by an absolute path (a
   relative one is taken from the current directory), in a folder that is there, never through a link and never over a
   file that exists; a CHANGELOG.md that is not a regular file (a link, a folder);
12. a CHANGELOG.md that has a section of the version that is not the contract changes of this tree (one that is, written
    by an earlier `--write` and merged, is clear: the script says so and writes nothing).

When clear it prints the CHANGELOG section ("Contract changes": one line per surface that changed, with the old and new
revision and the items added, a new surface, a removed one, or a moved major with the heading to read in
`docs/plugins/MIGRATING.md`) and the two commands for the person who cuts the tag:

```sh
git tag -a v0.60.0 <the commit of origin/main> -m "plugin-sdk v0.60.0"
git push origin v0.60.0
```

The tag is annotated, on the exact commit that was checked. **The script never commits, tags or pushes**; there is no flag
that makes it. `--write` adds the files of the latest release to `internal/compat/released`, moves the pins of the UI template and writes the section into `CHANGELOG.md` (above the older sections; the file is created with
its header when it is not there; it is written to a new file that is renamed over the old one), and `--index-out
<file>` writes the index of the release: `pkg/contract/index.json`
with `build.version` set to the version and `build.commit` to the commit. The committed index keeps `dev` and no
commit: the tree generates it, a test compares it, and a commit cannot hold its own hash, so the stamped copy is an
artifact to attach to the release.

### How the orchestrator uses them

1. `hack/proto-check.sh` on `main`: fix what it reports, by a pull request.
2. `hack/release.sh 0.60.0` (dry run): read the section and the refusals.
3. `hack/release.sh 0.60.0 --write`: commit `CHANGELOG.md`, the two files it added to `internal/compat/released`, and
   `templates/ui/ui/package.json` if it moved, through a pull request and merge it.
4. `hack/release.sh 0.60.0 --index-out /tmp/contract-index.json` on the merged `main`, which is `origin/main` again: it
   says the section is already there and prints the tag command for that exact commit. Run the two commands it prints.
5. Attach `/tmp/contract-index.json` to the release.

## The UI template

`templates/ui`, which `ov plugin new` writes from, pins `@omniviewdev/kit`, `@omniviewdev/runtime` and
`@omniviewdev/vite-plugin` at one exact version. The packages are published daily, so a pin that is behind does not stop a
release. `hack/release.sh` refuses a tag when:

- the pinned version is not on npm;
- it was published more than 30 days ago;
- a new plugin made with it does not install, type-check, test and build, or uses something that the app build of the
  newest `@omniviewdev/runtime` does not have (`hack/templates-check.sh --app`, which needs Go, Node and pnpm);
- `npm` does not say what it holds.

Otherwise it prints one line, which says when the pin is behind. `--write` brings the three pins to the newest of their
line, checks a plugin made with that version first, and changes nothing else of the file. Merge that through a pull
request. When the newest cannot be used (it does not fit, npm does not hold it whole, or the three differ there),
`--write` keeps the pin, judges it as a dry run does, and says why. The line is npm `latest` once all three have a stable release of 0.37.0 or newer under it, and `nightly` until
then. When it first becomes `latest`, take "nightly" out of `templates/ui/README.md`.

The Go template of `ov plugin new --kind resource`, `templates/resource/go.mod.txt`, requires the plugin-sdk of the release itself. A dry run refuses another version; `--write` sets it, in the pull request that writes the CHANGELOG.
