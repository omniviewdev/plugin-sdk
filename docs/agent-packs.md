# Agent packs

A plugin can ship guidance for an agent as files in its bundle: instructions, prompts and skills. This page is the format, the rules that `ov agent lint` checks, and the two commands that help you write a pack.

The text of a pack is plugin text. It is data. A pack that passes the lint is well formed. That does not make its text safe, and the host still quotes every byte of it as data when it shows it to an agent.

## Declare a pack

Add the `agent` capability and the `agent:` key to `plugin.yaml`. The key lists each member by explicit path under `agent/`:

```yaml
capabilities: [agent]
agent:
  instructions: agent/instructions.md   # optional
  prompts:
    - agent/prompts/explain_resource.prompt.md
  skills:
    - agent/skills/inspect_resource
```

The capability and the key go together, and the key names at least one of the three members. [Capabilities](capabilities.md#the-agent-capability) lists the path rules. A plugin whose capabilities are all data capabilities, `agent` included, is data-only.

The plugin id must pass `ident.CheckPluginID`, because a prompt or a skill is served as `<plugin id>_<local name>`.

## Files

```text
agent/
  instructions.md
  prompts/
    explain_resource.prompt.md
  skills/
    inspect_resource/
      SKILL.md
      references/
        notes.md
      evals/
        evals.json
```

Every file under `agent/` has to be declared in the manifest or belong to a declared skill: its `SKILL.md`, its `references/`, and its `evals/`. A file that is not is an `undeclared` error. Paths are explicit on purpose. Nothing is found by a glob.

### Rules for every file

- Valid UTF-8, with no byte-order mark and no shebang.
- No control character except newline and tab. A carriage return is refused: use LF line endings.
- No invisible formatting character. That covers the directional controls, zero-width characters, variation selectors, tag characters and the line and paragraph separators. An emoji that is built with U+FE0F (the emoji variation selector) or with a zero-width joiner (U+200D) is refused for this reason. Write the plain character, or leave it out.
- No tag whose name starts with `omniview`, open or close, in any case and with any white space or slash before the name. That covers `</omniview-data>` and `<omniview-data>`, the tag the host uses to mark data for an agent, and any other tag that begins the same way, such as `<omniview>` or `</omniview-data-v2>`. The word `omniview-data` alone, with no `<` before it, is text.
- No sentence that the host writes around plugin text (`agent.HeaderLead`, `agent.HeaderNotice` and `agent.Footer`).
- No symbolic link, and no file with a second name.

The same rules apply to every string in front matter and to every `.json` file that `evals.json` names, after YAML or JSON escapes are decoded.

### Size

The whole `agent/` folder is at most 1 MiB. The bound covers every file under `agent/`: the declared files, the references, the eval files, and any file that does not belong. A file that is refused as undeclared still counts. No file is read before its size is checked against its own bound and against what is left of the folder.

| File | Bound |
| --- | --- |
| `instructions.md` | 1 KiB |
| a prompt | 16 KiB of front matter at most, and 8 KiB of body |
| a `SKILL.md` | 16 KiB of front matter at most, and 12 KiB of body |
| one reference | 32 KiB, at most 8 per skill |
| `evals.json` and each file it names | 64 KiB each |

A pack has at most 32 prompts and 64 skills, and at most 4,096 folder entries under `agent/`. The lint reports at most 255 findings and says when it cut the list.

### Instructions

`instructions.md` is plain text. It has no front matter. It has no heading above level 3, so `#` and `##` are refused. Use `###` or lower. Instructions are read in every conversation that uses the plugin, so keep them short.

### Prompts

A prompt is a Markdown file named `<name>.prompt.md` in `agent/prompts/`, with front matter between two `---` lines:

```markdown
---
name: explain_resource
title: Explain a resource
description: Use when the person asks what a resource is for and how it is set up.
arguments:
  - name: resource
    description: The resource to explain.
    kind: resource
    types: ["example:/widgets"]
    required: true
---
Explain the resource {{resource}}.
```

| Key | Rule |
| --- | --- |
| `name` | Equals the file name without `.prompt.md`. A content name: `^[a-z0-9_]{1,48}$`. Does not start with `skill_`. |
| `title` | One line, at most 80 characters. |
| `description` | Starts with `Use when `. At most 1,024 characters. |
| `arguments` | At most 8. Each has a unique content `name`, a `description`, a `kind` (`connection`, `resource` or `text`), and `required`. `types` is for a `resource` argument only. |

An unknown key is an error with its line. Front matter is strict YAML: no anchor, alias, tag or merge key.

The body is at most 8 KiB. The only placeholders are `{{argument}}` for an argument that the prompt declares. Any other `{{` form is refused, such as `{{#if}}`, `{{> x}}`, `{{ name }}` with spaces and the name of an argument that does not exist. Every argument must be used at least once.

### Skills

A skill is a folder in `agent/skills/` with a `SKILL.md`. The folder name is a content name, or the same with hyphens in place of some underscores. The host maps `-` to `_` for the served name, and two folders that map to the same name are refused.

```markdown
---
name: inspect_resource
title: Inspect a resource
description: Use when the person asks why a resource is in an unexpected state.
applies_to: ["example:/widgets"]
signals: [failed, pending]
uses:
  list: {op: list, type: "example:/widgets"}
---
Find the cause before you suggest a change.

1. List the resources with [[list]] and find the one the person means.
2. Read its status and its recent events.
```

`name` equals the folder name. `title` and `description` follow the rules of a prompt. `applies_to` holds resource type keys and `signals` holds short words, both bounded.

The body is at most 12 KiB and gives numbered steps (`1.` at the start of a line). It cites a use as `[[key]]`. A citation of a key that `uses` does not have is an error. A `uses` key that the body never cites is a warning.

`uses` has at most 32 entries. Each entry names exactly one of `op`, `action`, `metric`, `query` or `host`. Every kind but `host` also takes a `type`, a resource type key. A `host` value looks like `omniview/<area>.<verb>.v<major>`. The lint checks the shape of each value only. Whether a host offers what a use names is checked when the skill is served.

References are files in `references/`. A reference is a `.md` file with no front matter. Its name has only letters, digits, `.`, `_` and `-`. A skill has at most 8 of them, at most 32 KiB each. They are read on demand, so the loader keeps their names, sizes and digests, not their text.

### Evals

`evals/evals.json` holds the test cases of a skill. It is for you. It is not guidance for an agent, and a host does not serve it.

```json
{
  "skill_name": "inspect_resource",
  "fixture": "evals/fixture.json",
  "evals": [
    {
      "id": 1,
      "name": "unexpected-state",
      "prompt": "The widget big-one is pending. Why?",
      "expected_output": "Reads the status of big-one and names the cause.",
      "assertions": ["Reads the status of big-one before it suggests a change"],
      "files": ["evals/inputs/big-one.json"]
    }
  ]
}
```

- `skill_name` equals the folder name.
- `fixture` and each entry of `files` are paths relative to the skill folder. They must sit inside the skill's `evals/` folder: `evals/fixture.json` is allowed, and `../../evals/fixture.json` is not. Every file under `agent/` has to be declared or named, and `references/` holds guidance only.
- The file `evals.json` names must exist. A file in `evals/` that `evals.json` does not name is `undeclared`. A `.json` file it names must hold one JSON value, and every string in it is checked by the rules for every file.
- There is at least one case. A case has a unique whole-number `id`, a unique `name`, a `prompt` and at least one assertion. At most 32 cases, 16 assertions per case and 8 files per case.

## Commands

### `ov agent new`

```sh
ov agent new <plugin-id>
ov agent new --dir <plugin-folder>
```

`ov agent new widgets` creates the folder `widgets/`: an agent-only `plugin.yaml`, a `README.md`, and an `agent/` folder with instructions, one prompt, one skill with one reference, and an `evals.json` with one case. It refuses an id that fails `ident.CheckPluginID` and a folder that already exists. Every example in the files is a placeholder: replace the text and the `example:/widgets` resource type before you ship it.

`ov agent new --dir <plugin-folder>` writes the same `agent/` files inside an existing plugin. It adds `agent` to `capabilities` and adds the `agent:` key by editing the YAML nodes of `plugin.yaml`, so its comments and the order of its keys stay. It refuses, and writes nothing, when:

- the plugin folder is a link, as `lint` refuses it: pass the resolved folder;
- `plugin.yaml` fails the strict manifest decode, or is a link, or is larger than 1 MiB, or would be larger than 1 MiB with the agent key added;
- the plugin already declares an agent pack;
- the folder already has an `agent` entry, even a file or a link.

Files are written through `os.Root`, so a link cannot send a write outside the plugin folder. If a write fails, `ov` removes only the files and folders it made itself, and a folder only when it is empty. It never removes a file that was there before it ran, that another program made in the meantime, or that another program put in place of one of its own. `plugin.yaml` is replaced by renaming a new file with a random name over it, and it keeps its file mode. Just before the rename, `ov` reads `plugin.yaml` again. If it is not the text that `ov` read and edited, `ov` stops with `manifest_changed` and writes nothing. The result always passes `ov agent lint`.

### `ov agent lint`

```sh
ov agent lint [path]
ov agent lint [path] --json
```

`path` is a plugin folder and defaults to the current directory. `lint` prints what `pkg/agent` finds when it loads the pack that `plugin.yaml` declares. It does not check anything of its own.

Each finding is one line, `file:line: rule: message`, sorted by file and then line. `file` is the bundle path. `line` is 1-based, and 0 is a rule about the whole file, such as a size. A warning has `warning:` before its message. A file name is escaped: every byte outside printable ASCII is shown as `\xNN`.

```text
agent/instructions.md:2: heading: a heading above level 3; use ### or lower
agent/instructions.md:3: envelope-tag: a tag named like the host's omniview-data envelope; plugin text may not open or close it
agent/skills/inspect/SKILL.md:7: unused-use: warning: the body never cites a use
```

With `--json` the output is `{"findings":[{"file","line","rule","severity","message"}]}`, and `{"findings":[]}` for a clean pack.

| Status | Meaning |
| --- | --- |
| `0` | No error. Warnings alone do not fail the command. |
| `1` | The pack has an error, or `plugin.yaml` fails the strict decode or declares no agent pack. |
| `2` | The command was used wrongly. |
| `5` | A tool or I/O failure, such as a plugin folder that cannot be opened. |

A `plugin.yaml` that fails the decode is reported as one error line, `invalid_manifest: <message>`, or as an error object with `--json`. Text of the manifest in that message is escaped.

### `ov agent eval`

```sh
ov agent eval [path] --runner <command> [--runner-arg <arg>]... [--grader <command> [--grader-arg <arg>]...]
              [--skill <name>]... [--out <folder>] [--run <name>] [--timeout <duration>] [--json]
```

`eval` shows whether a skill helps. For each case of each skill's `evals.json` it asks for two answers to the same prompt: the baseline, with the fixture's system text and the prompt only, and one with the text of the skill and its references added. Then it grades each answer against the assertions of the case. It prints one line for each skill, such as `inspect_resource: 2 assertions, baseline 0 met, with skill 2 met`, and the folder of the results.

**`ov` has no model.** It holds no key, reads no credential and opens no network connection. The `--runner` command is your own tool, and it picks the model. `ov` runs it directly, never through a shell, once for each request, with the environment of the `ov` process and nothing added. `--runner-arg` and `--grader-arg` give it arguments. Its standard error is discarded. `--grader` names another command for grading; the runner is the grader by default.

The command runs in a process group of its own (a job object on Windows). An interrupt (Ctrl+C or SIGTERM) of `ov` cancels the run, and `ov` then kills the whole group: the command and everything it started. So does `--timeout`, which bounds each call of the runner or grader and is 10 minutes by default (`0` means no bound). A descendant that outlives the command and keeps its output open does not hold `ov`: it is stopped once the command has gone. A second interrupt ends `ov` at once.

**A request** is one JSON object on the command's standard input, and the answer is the text on its standard output, at most 64 KiB:

```json
{"task":"answer","system":"You answer questions about widgets.","prompt":"Why does big-one restart?","files":[{"name":"evals/inputs/big-one.json","text":"..."}]}
```

- `task` is `answer` or `grade`. `system` is the `system` key of the fixture, when the fixture is a `.json` file, or the whole fixture when it is another file. `files` are the files the case names.
- The with-skill request has a `skill` key: the body of `SKILL.md`, then each file of the skill's `references/` under a `## Reference: <name>` heading, in name order. A reference is read again for this, opened as the loader opens a file (without blocking, regular files only), and must have the digest the loader checked. (`SKILL.md` has no machine-readable citation of a reference, so every reference of the skill is added.)
- A `grade` request has `answer`, `expected_output` and `assertions`, and the same `system`, `prompt` and `files`. It must answer with one JSON object, `{"results":[{"met":true,"evidence":"..."}]}`, with one result for each assertion, in order. `evidence` is optional, at most 1 KiB. Any other key, a missing or extra result, or text that is not that object is an error.

**What it reads** is what the loader kept: `ov agent eval` loads the pack as `ov agent lint` does and runs nothing if there is an error. It never runs a file of the pack, and never fetches an address that appears in pack text.

**Where results go.** Never under `agent/`. A run changes no file there, and a file under `agent/` that is not declared would fail lint and count against the 1 MiB bound. By default results go to `.ov/agent-evals/<skill>/<run>/` in the plugin folder, where `<run>` is the UTC start time, such as `20261221T153045Z`. `--run <name>` picks another name, and a run folder that exists is never replaced. `--out <folder>` puts `<skill>/<run>/` in a folder you name instead. It must exist, and it may not be the agent folder or inside it. That is checked on the folder that `ov` has open, not on the text of the path, so a path through a link (`link/..`) cannot lead into `agent/`; a skill named `agent` with `--out <plugin folder>` is refused for the same reason. Both are refused before any runner starts. You may want to add `.ov/` to your `.gitignore`, or commit a run you want to keep.

The run folder holds `baseline.json` and `with-skill.json` (the answers) and `grading.json` (the grades, with the count of assertions met by each). They hold the digest of `SKILL.md` and no time, path or environment value. Every control and format character in a runner's text is written as an escape. They are written through `os.Root` only after every case has run. If anything fails, `ov` removes only the files and folders it made, and only if they are still what it made. A run that fails writes nothing.

`--json` prints `{"skills":[{"name","assertions","baseline_met","with_skill_met","results"}]}`. If the pack has an error, it prints the same `{"findings":[...]}` report as `ov agent lint --json`, and an error object for any other failure: the output is JSON on every exit path.

| Status | Meaning |
| --- | --- |
| `0` | Every case ran and was graded. The counts say how well. |
| `1` | The pack has an error (the findings are printed), declares no pack, or no skill has evals. |
| `2` | The command was used wrongly, such as no `--runner`, or an `--out` inside `agent/`. |
| `5` | A runner or grader failed, answered what is not text or not the grade form, or a file could not be written. The message names the skill and the case, and the exit status of the command at most. It never holds what the command wrote. |

Evals are run on demand. Nothing in a build or a test runs them.

## Schema

[`schema/agent/v1.json`](../schema/agent/v1.json) describes the front matter of prompts and skills and the shape of `evals.json`, for editors. The loader is the rule. The schema never refuses what the loader accepts.

## What `ov` does not do yet

The host does not load or serve a pack. `ov agent pack` and `ov agent lint --dev` come with the host side.
