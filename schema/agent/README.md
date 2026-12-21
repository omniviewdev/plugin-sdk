# Agent pack schema

`v1.json` checks the structure of three documents of an agent pack: their keys, their nesting and the keys of each object in them. It is generated from the key tables of `agent.Prompt`, `agent.Skill` and `agent.Evals`, the same tables the loader (`pkg/agent.Load`) walks, so the two name the same keys.

| Document | Schema |
| --- | --- |
| The front matter of a prompt file under `agent/prompts/` | `v1.json` (the root) |
| The front matter of a skill's `SKILL.md` | `v1.json#/$defs/Skill` |
| A skill's `evals/evals.json` | `v1.json#/$defs/Evals` |

The front matter is the YAML between the `---` line that opens the file and the next `---` line:

```markdown
---
name: explain_resource
title: Explain a widget
description: Use when the person asks what a widget is for.
arguments:
  - name: widget
    description: The widget to explain.
    kind: resource
    types: ["widgets:/widgets"]
    required: true
---
Explain the widget {{widget}}.
```

A skill's front matter:

```markdown
---
name: crash-loop
title: Find why a widget restarts
description: Use when a widget restarts again and again and the person asks why.
applies_to: ["widgets:/widgets"]
signals: [CrashLoopBackOff, restarts]
uses:
  widgets: {op: list, type: "widgets:/widgets"}
  neighbours: {host: omniview/graph.find.v1}
---
1. List the widgets with [[widgets]] and find the one that restarts.
2. Find what it depends on with [[neighbours]].
```

The schema marks an unknown key. It never refuses a document that the loader accepts: every scalar accepts any YAML scalar, and any key may be null.

A schema pass does not mean the prompt loads. The loader also requires `name`, `title` and `description` as strings, `required` as a boolean, and checks:

- the name: a content name (`^[a-z0-9_]{1,48}$`) equal to the file name without `.prompt.md`, not starting with `skill_`;
- the bounds: a title of at most 80 characters on one line, descriptions of at most 1,024 characters, at most 8 arguments, at most 16 types of at most 256 bytes each, each a resource type key such as `widgets:/widgets`, front matter of at most 16 KiB and a body of at most 8 KiB;
- that `description` starts with `Use when `;
- that an argument `kind` is `connection`, `resource` or `text`, and that only a `resource` argument names `types`;
- that the body holds only `{{name}}` placeholders naming an argument, and uses every argument;
- the rules of every file of a pack: UTF-8 with no byte-order mark, no shebang, no control character but newline and tab, no invisible formatting character, no tag named like the host's `omniview-data` envelope, and none of the sentences the host writes around plugin text.

It refuses anchors, aliases, merge keys (`<<`) and explicit tags other than the core tags the YAML parser would infer.

A schema pass does not mean the skill loads either. The loader also checks:

- the folder: a content name, or one with hyphens for some of its underscores, unique once hyphens are written as underscores; `name` equals it;
- `title` and `description` as for a prompt; at most 16 types in `applies_to`, each a resource type key; at most 32 signals, each a word of at most 128 characters (a letter, then letters, digits, `.`, `_` and `-`, such as `CrashLoopBackOff`);
- `uses`: at most 32, each key a content name, each entry exactly one stable reference: `op` (a word, `[a-z][A-Za-z0-9_]*`), `action` or `query` (words of `[a-z][a-z0-9_-]*` joined by dots, such as `rollout-restart` or `kubernetes-label-selector.v1`), `metric` (a signal id, words of `[a-z][a-z0-9_]*` joined by dots) or `host` (`omniview/<area>.<verb>.v<major>`). Every kind but `host` needs a `type`, a resource type key `<provider>:<path>` such as `k8s:/pods` or `k8s:apps/deployments`; `host` takes none. Each value is at most 256 bytes; none can be a URL, a file path or a template. Nothing is looked up;
- the body: at most 12 KiB, numbered steps, and only `[[key]]` citations naming a use. A use the body never cites is a warning;
- the folder holds only `SKILL.md`, `references/` (at most 8 `.md` files named with letters, digits, `.`, `_` and `-`, of at most 32 KiB each, no front matter) and `evals/`.

`evals.json` is strict JSON: one object, no unknown or repeated key, each value of its type. `skill_name` equals the folder name; `fixture` and each of a case's `files` are paths relative to the skill folder, inside its `evals/` folder, each read once by the rules of every file (at most 64 KiB each); a `.json` one is also decoded and every string in it checked; every other file in `evals/` is refused. A case needs a unique whole-number `id`, a unique `name`, a `prompt` and at least one assertion. The file is at most 64 KiB, with at most 32 cases, 16 assertions and 8 files a case.

Every file under `agent/` counts against the 1 MiB bound of the folder, whether it is read or refused.

## Regenerate

`v1.json` is generated; do not edit it by hand. After you change `agent.Prompt`, `agent.Skill`, `agent.Evals` or a type they hold:

```sh
go test ./schema/agent -update
```

A test regenerates the schema in memory and fails when the file differs.
