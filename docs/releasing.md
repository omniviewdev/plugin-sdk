# Releasing the SDK

Two commands, run by hand by whoever cuts a tag. No workflow calls them. Both are read-only by default; the checks are
in `internal/release` and are tested against throwaway git repositories.

```sh
hack/proto-check.sh [--previous <tag>]
hack/release.sh <version> [--previous <tag>] [--write] [--index-out <file>] [--date YYYY-MM-DD] [--no-fetch]
```

## `hack/proto-check.sh`: what would this tree break?

One command, four steps. Every step runs whatever an earlier one said, so one run shows everything. The previous tag is
the one `git describe` finds, or the one named with `--previous`.

| Step | Decides the exit code | What it does |
| --- | --- | --- |
| `buf lint` | yes, for new findings only | Lints the tree and the previous tag (`buf lint .git#tag=<tag>`) and fails on a finding the tag did not have. The tree carries a backlog of findings (262 at v0.59.0), so lint cannot gate on its own; a finding that only moved to another line is not new. |
| `buf breaking` | yes | `buf breaking --against .git#tag=<tag>` with the `WIRE_JSON` rule set, since several services carry JSON. |
| contract rules | yes | The committed snapshots are a fresh generation, the change control (`TestContractChanges`) passes, and, when the previous tag holds snapshots, the tree is compared with them (`-against <tag> -against-required`). |
| `apidiff` | no (a report) | The incompatible changes of the module's Go API since the tag. The tag is unpacked in a temporary folder that is removed; a missing `apidiff` is said, not skipped silently. |

`buf` must be on `PATH` and able to read its dependencies (`buf.lock`). Nothing else uses the network.

### A previous tag with no snapshot

Tags before the contract snapshots (v0.59.0 is the baseline) hold none. There is then nothing to compare: the contract
step says so and runs the rules that need no baseline (a fresh generation, the change control) and leaves out
`-against`, which would otherwise fail every surface for not starting at revision 0. The first snapshot is whatever the
next tag carries; the release's CHANGELOG section says "the previous tag holds no contract snapshots: every surface is
new" and lists each surface.

## `hack/release.sh`: is this version clear to tag?

A dry run (no flag) prints what it would do and changes nothing: no file, no ref, no tag. It refuses, in this order:

1. a version that is not `MAJOR.MINOR.PATCH` with an optional `-prerelease` (the leading `v` is optional; no build
   metadata, no leading zero, nothing a shell could read as more);
2. a tree with uncommitted or untracked files;
3. a branch that is not `main`;
4. a `main` that is not exactly `origin/main` (it fetches `origin main` and the tags, and nothing else uses the network);
5. no previous tag, or a `--previous` that is not a release tag of the repository;
6. a version that is not above the previous tag and above every other tag;
7. a surface major that moved since the previous tag (a bump, a removal, a second major beside the first) under a version
   that does not break. The breaking level is the major from 1.0.0 and the minor in 0.x, as semver has it for the SDK
   today: a moved major needs at least the next minor;
8. contract rules that fail against the previous tag (the same rules as `proto-check`);
9. a CHANGELOG.md that has a section of the version that is not the contract changes of this tree (one that is, written
   by an earlier `--write` and merged, is clear: the script says so and writes nothing).

When clear it prints the CHANGELOG section ("Contract changes": one line per surface that changed, with the old and new
revision and the items added, a new surface, a removed one, or a moved major with the heading to read in
`docs/plugins/MIGRATING.md`) and the two commands for the person who cuts the tag:

```sh
git tag -a v0.60.0 <the commit of origin/main> -m "plugin-sdk v0.60.0"
git push origin v0.60.0
```

The tag is annotated, on the exact commit that was checked. **The script never commits, tags or pushes**; there is no flag
that makes it. `--write` writes the section into `CHANGELOG.md` (above the older sections; the file is created with
its header when it is not there), and `--index-out <file>` writes the index of the release: `pkg/contract/index.json`
with `build.version` set to the version and `build.commit` to the commit. The committed index keeps `dev` and no
commit: the tree generates it, a test compares it, and a commit cannot hold its own hash, so the stamped copy is an
artifact to attach to the release.

### How the orchestrator uses them

1. `hack/proto-check.sh` on `main`: fix what it reports, by a pull request.
2. `hack/release.sh 0.60.0` (dry run): read the section and the refusals.
3. `hack/release.sh 0.60.0 --write`: commit `CHANGELOG.md` through a pull request and merge it.
4. `hack/release.sh 0.60.0 --index-out /tmp/contract-index.json` on the merged `main`, which is `origin/main` again: it
   says the section is already there and prints the tag command for that exact commit. Run the two commands it prints.
5. Attach `/tmp/contract-index.json` to the release.
