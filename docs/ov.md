# The `ov` command

`ov` is the plugin author's tool. It is one binary with command groups. It needs no Omniview checkout, reads no credential and opens no network connection of its own.

```sh
ov --help
ov --version
```

| Group | What it does | Guide |
| --- | --- | --- |
| `theme` | Create, lint, report on, preview, pack, import and export theme plugins. | [Author an Omniview theme plugin](themes.md), [theme import and export](theme-interchange.md) |
| `agent` | Create an agent pack (instructions, prompts and skills), check it with the loader's rules, and run its evals with a command you name. | [Agent packs](agent-packs.md) |
| `plugin` | Start a plugin, check it, pack it with what it uses, verify an archive and describe a binary. | [Start a plugin](#start-a-plugin), [check it](#check-a-plugin), [pack it](#pack-a-plugin), [verify an archive](#verify-an-archive) |
| `view` | Check view files, the Overview of a type written as data, and write their JSON Schema. | [Check a view](#check-a-view) |

More groups are added to this table as they ship.

## Start a plugin

```sh
ov plugin new release-notes                       # ./release-notes, named Release Notes
ov plugin new notes-api --kind resource           # with a Go backend and a list
ov plugin new release-notes --name "Ship log"
ov plugin new release-notes --dir ../notes-repo   # a folder of your choice
```

It writes a plugin that is only UI, from [`templates/ui`](../templates/ui/README.md): one page, one tab on each Kubernetes Deployment, their tests and a short README. Then it runs `pnpm install` in `ui/`, which needs Node 22.12 or newer, pnpm and the npm registry. For a theme use [`ov theme new`](themes.md), for an agent pack [`ov agent new`](agent-packs.md).

With `--kind resource` it writes a plugin with a Go backend: one connection, one type that the app lists, and a page. Then it runs `go mod tidy`, which needs Go and the module proxy, before `pnpm install`. `--module` names the Go module; by default it is `omniview.local/<id>`. The [quickstart](quickstart.md) walks through it.

The id is the one argument: two to 63 lower-case letters, digits and hyphens. It cannot change after the plugin is first installed. `--name` is what people see, by default made from the id.

A folder that exists is refused. With `--dir` it may exist when it holds nothing but `.git`, `README.md`, `LICENSE` and `.gitignore`, such as a fresh repository; those are kept. `.DS_Store`, `Thumbs.db` and `desktop.ini` do not count. A run that cannot write the plugin takes back what it made. If the install fails the files stay, the status is 5 and the message names the command to run; `--no-install` leaves it out.

No `LICENSE`, repository or website is written: they are yours to choose before you publish. `min_ide_version` is the version of the template's `@omniviewdev/runtime`; see [below](#say-which-omniview-the-plugin-needs).

## Check a plugin

```sh
ov plugin check                 # the folder you are in
ov plugin check ./release-notes
ov plugin check --quick         # reads files only: no go, no pnpm
ov plugin check --publish       # what would keep it from being published is an error
ov plugin check --source-maps   # your build writes source maps and you publish them, as pack --source-maps does
ov plugin check --owner ../omniview-plugin-kubernetes   # warn of what a required plugin does not export
ov plugin check --app 0.37.0 --app nightly               # does it run in these builds of Omniview?
```

One run says all that is wrong, one line each with file, line and what to do:

```text
ui/src/page.tsx:8: error ui.type: TS2322: … Did you mean 'title'? Fix: Run pnpm run typecheck in ui/.
README.md: warning publish.placeholder: The text of the template is still in the README. Fix: Say what your plugin does in the description of plugin.yaml and in README.md.
```

| Stage | What it does | `--quick` |
| --- | --- | --- |
| `manifest` | Loads `plugin.yaml` as the app does, and the data files it names. A backend needs a main package in `pkg/`. With `--owner`, it warns of what the manifest asks of that plugin and the plugin does not export. | yes |
| `versions` | The fork `replace` lines of `go.mod` against those of your `plugin-sdk`, one version of the three `@omniviewdev` packages, a lockfile. | yes |
| `go` | `go build ./pkg`, `go vet` and `go test`, with `GOWORK=off` as the app builds a linked folder. | no |
| `ui` | `pnpm install --frozen-lockfile` where the packages are missing or behind, then your `typecheck`, `test` and `build` scripts. A `typecheck` that `build` names is not run twice. | no |
| `archive` | Packs what was built into a temporary folder and verifies it, as `pack` and `verify` do. | no |
| `contract` | Compares what the plugin uses with an app build: those of `--app`, else the one of your installed `@omniviewdev/runtime`. See [Which app](#which-app). | no |
| `publish` | What a listing needs: the catalog keys, a GitHub repository, a README, `LICENSE`, an icon, your own words in place of the template's. Warnings, errors with `--publish`. | yes |

### Mistakes that say nothing

A wrong type, plugin name, label or action passes the type check and the build, and the offer just never shows. After the builds, `check` reads `plugin.yaml`, the visual and check packs, the offers that this build of the UI wrote, and the actions that the backend declares. It never parses TypeScript, and it never claims to know every type of a cluster: a name that stands alone and looks odd is not reported.

| Rule | When |
| --- | --- |
| `types.near`, warning | Two types, two groups, two plugin names or two label keys of the plugin differ by one letter. A label key is also compared with the keys that your Go code names. Two that `requires` both asks for, or that an owner given with `--owner` exports, are two names, and so is a label key without a domain that is shorter than five letters. |
| `action.unknown`, error | A menu item with `fill` runs an action that your backend does not declare. |
| `action.parameter`, error | It fills a parameter that the action does not take, or one that is not text. A required text parameter that it leaves out is a warning: the person is asked for it. |
| `offers.same-label`, warning | Two tabs, items, panels or columns at one point have the same label and can stand on one page: not where their conditions want two values of one label or field, two providers or two types. |
| `check.not-run`, warning | A check is of a type of another plugin that `requires` does not ask to `enumerate`, so it never runs. See [checks on a shared type](connections.md#checks-on-a-shared-type). |
| `views.provider`, warning | A view names another plugin as `provider`. The app draws a view only of a plugin's own types yet, so it draws this one nowhere. |

What could not be looked at is named in a `not compared:` line, and the verdict is then not `pass`: the offers of a UI that was not built (`--quick`), the actions of a backend built with an SDK before v0.82.0 or whose description cannot be used, or an action without `fill` that your backend does not declare, which may belong to the plugin of the page. A mistake written the same way everywhere, or one that stands alone, is not found.

A check writes what `pnpm install` and `pnpm run build` write (`node_modules`, `ui/dist`), and nothing else. It runs your build and test scripts with your environment, so check only code that you would run.

The verdict is `fail` when there is an error. It is `pass` only when every stage ran and an app build was compared with all that the plugin uses. What a build's package says nothing about is listed as not compared, and the verdict is then `unverified`; exit status 0 either way.

The exit status is 1 with an error, and 5 when a stage could not run (no `go` or `pnpm`, no network, a program that ran for ten minutes or wrote without end, an app of `--app` that nothing is known of). An error that was found is said first: the status is then 1, whatever else could not run. `--verbose` writes what the programs say to standard error. `--format json` prints one [`omniview.check-report/v1`](../schema/contract/check-report/v1.json) document.

### Which app

```sh
ov plugin check --app 0.37.0                 # a release
ov plugin check --app nightly                # a tag of @omniviewdev/runtime
ov plugin verify dist/notes.tar.gz --app 0.37.0   # an archive; one app
```

The contract of an app build is in its `@omniviewdev/runtime` package. `ov` gets it with `npm pack`, so npm's own settings (registry, proxy) apply. A version is fetched once and kept in your cache folder (`omniview/ov/apps`): a published version does not change. Delete that folder to fetch anew, such as after you point npm at another registry. A tag is asked for each time, and when the registry is not reached nothing is known of it. A package whose contract calls itself by another version is refused.

- A build refuses a plugin whose `min_ide_version` is newer than what it compares itself as: that is the error `app.too-old`.
- With `--app`, an app that nothing is known of (not published, no network, no npm, a release up to 0.36.0, which carries no contract) is never a pass: the exit status is 5, or 1 when an error was found too.
- Without `--app`, `check` opens no connection, needs no npm and reads no cache: it compares with the installed runtime. With `min_ide_version` it says `Not compared with 0.37.0, the min_ide_version; run with --app 0.37.0.` An installed runtime that is older than `min_ide_version` is not compared with.
- Packages from before they named their SDK hold the app's own parts alone: what the plugin uses of the SDK is then listed as not compared.

## Pack a plugin

`ov plugin pack` makes the archives of a plugin. It compiles nothing: build first.

```sh
GOOS=linux GOARCH=amd64 go build -o build/linux_amd64/plugin ./pkg   # one folder per platform
(cd ui && pnpm run build)                                             # omniviewBundleV1() writes ui/dist/ui-facts.json
ov plugin pack --binaries build --version 1.2.3
```

It writes `dist/<id>-<os>_<arch>.tar.gz` for each binary, or `dist/<id>.tar.gz` for a plugin with no backend, and never replaces a file. Each archive holds `plugin.yaml`, `contract.json`, the README and licence files, the files that the manifest declares, the `docs` and `steps` files that its check packs name (paths from the folder of `plugin.yaml`, at most 64 KiB each), the files that the UI build listed and the binary. A file that nothing declares is not packed, and a link is refused. The same inputs give the same bytes with the same Go version.

`contract.json` says which surfaces and items the plugin uses. `pack` computes it: from the binary of your system, run in describe mode, from the manifest, and from `ui-facts.json`. One binary for your system is therefore needed beside any other, built from the same SDK module and Go version as they are.

| Flag | Meaning |
| --- | --- |
| `--dir` | Root of the plugin's source, `.` by default. `pack` runs `go list` here to find the SDK module. |
| `--binaries` | Folder of `<os>_<arch>/plugin[.exe]`. |
| `--ui`, `--out` | The built UI (`<dir>/ui/dist`) and the folder for the archives (`<dir>/dist`). |
| `--version`, `--id` | Stamp a version or another id into the packed files. Build the binary and the UI with that id. |
| `--host` | Check against a host: a `@omniviewdev/runtime` package folder or its `dist/contract`. With `--host-sdk`: the contract index folder of a host. |
| `--host-sdk` | The `plugin-sdk` module folder that the host pins, where `--host` does not hold it: the index of a checkout, or a package that holds its app's index alone. Releases up to 0.36.0 carry no contract at all, so nothing is known of those. |
| `--facts-only` | Write `<out>/contract.json` and no archive. |
| `--source-maps` | Pack source maps. Without it `pack` refuses a `*.map` file and a script or stylesheet with an inline `data:` map: anyone can download an archive, and a map holds your source. It does not look further: a map named `.json` or `.txt`, or inline in an `.html` file, is still packed. |

`ov plugin describe <binary>` prints what a binary registered. It runs only a binary that links the SDK module of `--dir`, and only when that SDK can describe.

A binary in describe mode gets `PATH`, the temporary folders and an empty home, and is killed after 10 seconds. That bounds a run; it is not a sandbox. Run `pack` and `describe` only on binaries you built.

## Say which Omniview the plugin needs

```yaml
# plugin.yaml
min_ide_version: 0.37.0
```

Set `min_ide_version` when the plugin needs something that an older Omniview does not do. It is a release such as `0.37.0`: three numbers and nothing else. Leave the key out when any Omniview runs the plugin.

Omniview reads it when a plugin is installed (from a registry, a file or a source folder) and when it starts. An older one says `<plugin> needs Omniview 0.37 or newer` and installs nothing. A development, nightly or prerelease build of Omniview is compared as the release that its source holds.

A plugin with a backend needs a plugin SDK that knows the key. The SDK in the plugin's process reads `plugin.yaml`, and up to v0.69.0 it ends the process at a key that it does not know. `ov plugin pack` refuses a manifest with any key that the plugin's SDK does not have, and `ov plugin verify` fails an archive with `min_ide_version` and such a binary. From the SDK that has `min_ide_version`, a plugin's process leaves out a key that it does not know and logs its name. An Omniview 0.36 or older ignores `min_ide_version`.

A registry has its own `min_ide_version` for each release. Give it the same value.

## Verify an archive

```sh
ov plugin verify dist/example-linux_amd64.tar.gz
ov plugin verify dist/example-linux_amd64.tar.gz --host node_modules/@omniviewdev/runtime --format json
ov plugin verify dist/example-linux_amd64.tar.gz --host <contractindex> --host-sdk <plugin-sdk module>
```

To ask about another app than the installed one, install its package beside it and name it: `npm i -D omniview-0.37@npm:@omniviewdev/runtime@0.37.0`, then `--host node_modules/omniview-0.37`. A runtime package holds the index of its app and of the SDK the app is built with, so `--host` alone is then enough, and no connection is opened. It is read as `--app` reads the package it fetches, `min_ide_version` included (`pack` does not look at that). A folder that does not hold the SDK, or a package whose contract calls itself by another version, is never a verdict: the exit status is 5.

`verify` reads the archive, or the folder of an unpacked one, once. It extracts nothing and executes nothing, so it can be run on an archive from anywhere. It checks the manifest, the theme, visual, check and agent files by the rules that a host has for an install, that the binary and `assets/` that the capabilities need are there, and that `contract.json` says what the archive holds: the plugin's id and version, the digest of the manifest and of the binary, and the SDK the binary was built with. With `--host` it also checks that the host offers what the plugin uses. `--app <version or tag>` takes the two from that build's package instead (see [Which app](#which-app); `pack` has no such flag). Without either, the surfaces are not judged and the verdict is `unverified`.

The exit status is 1 when the verdict is `fail` or the archive is not one that can be read, and 0 for `pass` and `unverified`. `--format json` prints an [`omniview.verify-report/v1`](../schema/contract/verify-report/v1.json) report.

When the plugin does not fit the host, the first line says which way, in the words Omniview uses, with the one surface or item that decides it:

```text
needs a newer Omniview: host/kit@0 needs 19, has 17
```

The report's `fit` says the same:

| `fit` | The first line | Meaning |
| --- | --- | --- |
| `fits` | none | everything the plugin uses is there |
| `too-new` | `needs a newer Omniview` | the host has the part, in an older form |
| `too-old` | `is for an older Omniview` | the host has the part only in a newer major |
| `missing` | `uses something this Omniview does not have` | a part is not there and nothing says whether the host is older or newer, or the parts point both ways |
| `unknown` | none | not judged: no host, no `contract.json` or one that cannot be read, an item that cannot be looked up, or nothing amiss but a surface that another plugin owns |

Omniview goes by `fit`, not by the verdict: it does not refuse a plugin whose `contract.json` it cannot read, while `verify` calls that an error, because there you can fix it. A surface whose entry in the host's index holds `negotiated:additions` is one of which that host leaves out what it does not know: a later revision or a missing item of it is a warning.

An archive may be 1 GiB, compressed and not, and hold 16,384 entries of regular files and folders with names of at most 255 bytes, 64 MiB of data files, and 256 KiB of `plugin.yaml` and of `contract.json`.

## Check a view

A view file is the Overview of one type of object, written as data in YAML: no code, no Node, no backend. `ov view check` says whether a file holds to the format, and what a sample object has at each of its paths. A plugin [names its view files in `plugin.yaml`](capabilities.md#the-views-capability). Omniview 0.37 is the first release that reads view files: `min_ide_version` must be `0.37.0` or higher (keep a higher one that the plugin has already).

**In TypeScript.** A plugin with a `ui/` may write a view as `ui/src/views/<name>.view.ts`, whose default export is `defineView({type, sections})` from `@omniviewdev/runtime/ui/extensions/v2`, with the members of the YAML by the same names. The build (`omniviewBundleV1()`) writes `views/<name>.yaml` from it: that file is what `ov` and Omniview read, so commit it, and name it under `views.files` as any view. The module is read as data and none of it runs. With `CI` or `OMNIVIEW_VIEWS=check` set, as under `ov plugin check`, the build writes no view file and fails where one is behind its source.

**A file of a later version.** A later Omniview may add kinds, members, cells, units and roles. Where a section has a word that this Omniview does not know, it leaves out that section alone, says so on the plugin's page and draws the rest. The conditions and the identity are never left out, and an unknown member of the view itself, or one that would leave no section, means that Omniview draws its own Overview. To you each of these is an error of `ov view check` and `ov plugin check`: write only what the `ov` you have knows.

**The app draws a view only of a plugin's own types yet.** The example below is of a type of the `kubernetes` plugin, so a file of another plugin with these lines is not drawn: `ov view check` and `ov plugin check` warn of it. For a type of your own plugin, leave `provider` out.

```yaml
# yaml-language-server: $schema=view.schema.json
format: omniview.view/v1
kind: detail
provider: kubernetes                 # left out: a type of your own plugin
type: k8s:karpenter.sh/nodepools     # one exact type
sections:
  - id: limits
    kind: meters
    title: Limits
    meters:
      - {id: cpu, label: CPU, value: /status/resources/cpu, of: /spec/limits/cpu, unit: cores}
  - id: machines
    kind: facts
    title: Machines
    rows:
      - {id: weight, label: Weight, value: /spec/weight, cell: number}
  - id: requirements
    kind: table
    title: Requirements
    items: /spec/template/spec/requirements
    columns:
      - {id: key, title: Key, value: /key}
      - {id: values, title: Values, value: /values, cell: tags}
  - {id: conditions, kind: conditions}
  - {id: fields, kind: fields}
```

```sh
ov view schema view.schema.json              # for your editor
ov view check                                # every .yaml and .yml file of views/
ov view check views/ --object sample.yaml    # sample.yaml: kubectl get <type> <name> -o yaml
ov view check views/ --object sample.yaml --values   # whole values
ov view check views/ --json
```

The problems of a file are said at once, at most 64, each with file, line, the place in the file and what to write. A fault of the YAML itself, such as an anchor, a tag or a repeated key, is said one at a time:

```text
views/nodepool.yaml:16: error: /sections/1/rows/0/label: A label is at most 3 words. Fix: Shorten the label.
views/nodepool.yaml: warning: /type: Not checked: the type. Fix: Compare it with the plugin's catalog: this check is offline.
failed · 1 view, 1 error, 1 warning
```

With `--object`, each path says what the sample has: the first 40 characters of the value and how it is read, `nothing there`, `not known` for a value of another form than the cell says (`is a number, cell says text`), or `(hidden)` for a value that may be secret. `--values` shows whole values, and nothing that is hidden without it.

`--object` fails, with status 1, when the sample is not one of the view's type: its `apiVersion` and `kind` are those of another type, or it has nothing at any path of the view. A plural need not follow the rules of English: where only the plural differs and some path has a value, the type is warned of and not refused. With several views, those of other types are left out and named. It fails too when a key of digits lands in a list, since a path has no index. A value that is absent or of another form does not fail the command.

```text
views/nodepool.yaml  /sections/0/meters/0/value  /status/resources/cpu  "40"  amount, cores
views/nodepool.yaml  /sections/0/meters/0/of     /spec/limits/cpu       nothing there
```

What no rule hides is printed. A value is hidden when its name, or a name beside or above it, is one of a secret, when it has the form of a credential, when it is under `data` or `stringData`, or when the object is of a kind such as `Secret`. These are rules of names and forms, not a guarantee: do not paste the output of a sample that holds real secrets into a place where they must not be.

### The type

`type` is one exact type: the `Type` that the plugin of `provider` declares in its catalog, such as `k8s:karpenter.sh/nodepools` or `elbv2::v1::LoadBalancer`. A catalog sets no form for it, so any text of at most 256 bytes with no space and no `*` is taken.

Leave `provider` out for a type of your own plugin: `ov plugin pack --id` does not rewrite it.

The check is offline and cannot tell whether there is such a type, so it warns: `Not checked: the type`. The warning says so too where a type is not written as most catalogs write one, as `namespace:name` or a plain word. A warning fails nothing. There is none where `--object` gives a sample whose `apiVersion` and `kind` are those of a type written `<namespace>:<group>/<plural>`.

### Sections

| Section | Members |
| --- | --- |
| `facts` | `title`, `rows`: each `id`, `label`, `value`, `cell`, `unit`, `roles` |
| `meters` | `title`, `meters`: each `id`, `label`, `value`, `of`, `unit` |
| `table` | `title`, `items` (the path of a list of objects), `columns`: each `id`, `title`, `value` (a path from an item), `cell`, `unit`, `roles` |
| `tags` | `title`, `items` (the path of a list of texts, or of an object of texts) |
| `identity`, `conditions`, `fields` | The app's own: a view only places them. Conditions are shown also where a view does not place them. |

A section never disappears for lack of a value. Every row and every amount of the file is drawn: `—` where the object has nothing, `?` ("Not known") where it has another form than the cell says. A table or a `tags` section whose list is missing or empty keeps its title and reads `—`.

### Cells

Without a `cell`, a row or a column draws any plain value as it stands: a text, a number or a boolean. A `cell` draws its own form only.

| `cell` | Draws | `unit` |
| --- | --- | --- |
| `text` | A text | |
| `number` | A number | Optional, any unit: `percent` is 0 to 100, `ratio` 0 to 1 |
| `bool` | `true` or `false`, also as the texts `"true"` and `"false"` | |
| `age`, `time` | A time of RFC 3339 with its zone, such as `2026-11-17T02:08:43Z` or `2026-11-17T03:08:43+01:00`: a capital `T` and `Z`, and no leap second | |
| `duration` | A text such as `30s`, `1m` (a minute), `720h` or `1h30m`, or ISO 8601 without years and months (`PT1M`, `P1D`) | `seconds`, for a field that is a number |
| `status` | A word, with the role that `roles` gives it | |
| `quantity` | A number, or a text such as `1500m` or `384Gi` | Required |
| `tags` | A list of texts, or an object of texts | |

- The units are those of [`pkg/signals/unit`](../pkg/signals/unit): `none`, `cores`, `bytes`, `seconds`, `count`, `ratio`, `percent`, `bytes_per_second`, `count_per_second`.
- Under `unit: seconds` an amount takes no suffix: `1m` would be a thousandth of a second to an amount and a minute to a person. Use `cell: duration`.
- `roles` maps each status word to one of `healthy`, `running`, `progress`, `attention`, `error`, `stopped` or `info`. Put a word such as `"True"` in quotes: `roles: {"True": healthy, "False": error}`. A wrong role is said by name when it is a bare word of at most 16 letters: it is the one value of a file that a message holds.

### Paths, names and limits

- A path is an [RFC 6901](https://www.rfc-editor.org/rfc/rfc6901) pointer of plain keys: no `-`, no wildcard, and no index into a list. A key of digits, as in `/status/ports/8080`, is a key of an object. A `/` in a key is written `~1`.
- A title or a label is at most 3 words and 24 characters, with no invisible character and no space at an end.
- `representations`, optional, lists the versions that the view fits.
- A file is at most 64 KiB; a plugin has at most 16 view files of 256 KiB together and one view of a type. A view has at most 16 sections, a section 32 rows or amounts, a table 8 columns.
- No alias, anchor, tag, repeated key or unknown member.

## Install

`ov` has no download yet: no SDK release holds its files. Build it, with [Go](https://go.dev/dl/), from a clone of the SDK:

```sh
git clone --depth 1 https://github.com/omniviewdev/plugin-sdk
cd plugin-sdk
GOWORK=off go install ./cmd/ov
```

That puts `ov` in `$(go env GOPATH)/bin` (or in `GOBIN`, if you set it), which has to be on your `PATH`.

A plugin can instead hold `ov` as a tool of its own, in a `tools/ov` module, without a clone. In the plugin's folder:

```sh
mkdir -p tools/ov
(cd tools/ov && go mod init tools/ov && go get -tool github.com/omniviewdev/plugin-sdk/cmd/ov@latest)
go build -C tools/ov -o "$PWD/ov" github.com/omniviewdev/plugin-sdk/cmd/ov
```

The `go.mod` and `go.sum` of `tools/ov` hold the SDK release, so commit them; a plugin that has them needs the last command alone. Run this one as `./ov`.

`go install github.com/omniviewdev/plugin-sdk/cmd/ov@<version>` does not work: the SDK's [`go.mod`](../go.mod) replaces modules with the omniviewdev forks, and `go install` refuses such a module.

`ov --version` prints the module version that Go records for the build, or `(devel)`.

## Exit status and errors

Every group uses one contract.

| Status | Meaning |
| --- | --- |
| `0` | Success. Warnings alone do not fail a command. |
| `1` | The input is invalid, such as a theme that fails lint or an agent pack with an error. |
| `2` | The command was used wrongly: an unknown group or command, a bad flag or a bad argument. |
| `5` | A tool or I/O failure, such as a missing Node.js or a file that cannot be written. |

On failure `ov` writes one line, `code: message`, to standard error. A command that has a `--json` flag writes `{"error":{"code":"...","message":"..."}}` to standard output instead when `--json` is set. A command that has reported its own findings, such as `ov theme lint`, writes only those and exits with the status above.

## Releases

No SDK release holds `ov` archives yet, and no workflow builds them. A person builds them by hand for a tag and uploads them:

```sh
scripts/release-ov.sh <version> dist
gh release upload <tag> dist/*
```

Run `go mod download` once in the checkout first. It fetches every module in `go.sum`, including the ones only windows uses, so all six targets build offline. Then run it from a clean checkout of the tag: it refuses a tree with uncommitted or untracked files. It builds `ov` for darwin, linux and windows on amd64 and arm64 with `-trimpath`, `-buildvcs=false` and `CGO_ENABLED=0`, stamps the version into the binary, and writes the six archives and `SHA256SUMS` into `dist`. The build needs no network: unless you set `GOPROXY` or `GOTOOLCHAIN` yourself, a missing module or an older Go fails instead of downloading. Archive files carry no owner and one file time, `SOURCE_DATE_EPOCH` or the time of the commit, so the same commit gives the same archives. The script does not tag and does not upload.
