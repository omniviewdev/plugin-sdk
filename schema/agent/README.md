# Agent pack schema

`v1.json` checks the structure of the front matter of a prompt file under `agent/prompts/`: its keys, their nesting and the keys of each argument. It is generated from the key table of `agent.Prompt`, the same table the loader (`pkg/agent.Load`) walks, so the two name the same keys. Skill front matter and `evals.json` are added when `pkg/agent` reads skills.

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

The schema marks an unknown key. It never refuses front matter that the loader accepts: every scalar accepts any YAML scalar, and any key may be null.

A schema pass does not mean the prompt loads. The loader also requires `name`, `title` and `description` as strings, `required` as a boolean, and checks:

- the name: a content name (`^[a-z0-9_]{1,48}$`) equal to the file name without `.prompt.md`, not starting with `skill_`;
- the bounds: a title of at most 80 characters on one line, descriptions of at most 1,024 characters, at most 8 arguments, at most 16 types of at most 256 bytes each, front matter of at most 16 KiB and a body of at most 8 KiB;
- that `description` starts with `Use when `;
- that an argument `kind` is `connection`, `resource` or `text`, and that only a `resource` argument names `types`;
- that the body holds only `{{name}}` placeholders naming an argument, and uses every argument;
- the rules of every file of a pack: UTF-8 with no byte-order mark, no shebang, no control character but newline and tab, no invisible formatting character, no tag named like the host's `omniview-data` envelope, and none of the sentences the host writes around plugin text.

It refuses anchors, aliases, merge keys (`<<`) and explicit tags other than the core tags the YAML parser would infer.

## Regenerate

`v1.json` is generated; do not edit it by hand. After you change `agent.Prompt` or `agent.Argument`:

```sh
go test ./schema/agent -update
```

A test regenerates the schema in memory and fails when the file differs.
