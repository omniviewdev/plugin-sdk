// Package agent reads the agent pack of a plugin: the instructions, prompts and
// skills it ships under agent/ and lists in the agent key of plugin.yaml.
//
// The threat model: reading a pack must not read outside the plugin's folder
// or beyond the files its manifest declares. A plugin that can already read a
// file gains nothing by linking it, but an installed archive must not smuggle
// in a link, so a pack holds no symbolic link and no file with a second name.
//
// Two limits are stated, not closed. A folder swapped for a link inside the
// bundle between its listing and its open leads the walk to other files of
// the same bundle: os.Root keeps everything inside it, and a plugin that swaps
// its own files reads nothing it could not have written into its declared
// files. The second-name check is defence in depth for the same reason, so it
// runs only where the system reports a link count (Unix, and Windows through
// the open handle).
//
// [Load] reads only the files the manifest declares, through the given fs.FS,
// and only after it has checked each file's size against its bound. It refuses
// a symbolic link anywhere under agent/ and never follows one. It lists the
// folders on the way to the declared paths, so it can report a file that the
// manifest does not declare, but it never opens one. [LoadDir] is the way to
// load from disk: it reads through an os.Root, so nothing swapped in while it
// reads can lead outside the folder. Nothing in a pack is run, expanded or
// rendered: a prompt's {{argument}} placeholders and a skill's [[key]]
// citations are checked, not filled, and a skill's uses are checked for their
// shape only, never looked up or fetched.
//
// A skill folder holds SKILL.md, a references folder and an evals folder. Load
// reads SKILL.md, every reference (and keeps only its name and size),
// evals/evals.json and each file evals.json names, once, by the same reader
// and the same rules of every file; a named .json file is also decoded, and
// every string in it checked. Every other file under agent/ is a finding,
// and its listed size counts against MaxFolderBytes with the files read: the
// bound is on the whole folder.
//
// Each prompt, skill and reference carries the SHA-256 of the bytes Load
// checked. A host that reads a file again later, as a reference is read on
// demand, must refuse bytes whose digest differs: the rules held for those
// bytes only.
//
// Resource types (a skill's applies_to, a prompt argument's types and a use's
// type) are resource type keys, and signals are identifiers (see [Use] and
// the schema README).
//
// # Rules added to the plan
//
// The plan (doc 07, "Files in agent/") leaves these open; the loader is
// stricter, for the reason given:
//
//   - A reference file name is letters, digits, ".", "_" and "-", ending in
//     .md, not starting with ".": a host serves it under a URI by its name.
//   - fixture and the files of a case are paths relative to the skill folder,
//     inside its evals folder (evals/...), in the same names: every file under
//     agent/ is declared or named, and references/ holds guidance only. The
//     developer skills' fixture, ../../evals/fixture.json, leaves the skill
//     folder and is refused; their evals load otherwise.
//   - evals.json holds at least one case, and a case at least one assertion,
//     a unique whole-number id, a unique name and a prompt: an eval with
//     nothing to run or grade is a mistake.
//   - Every list and string has a bound (see the Max constants), checked
//     before it is kept.
//
// The text of a pack is plugin-authored data. Load refuses text that imitates
// the host (the envelope tag and the sentences the host writes around plugin
// text, see [EnvelopeTag], [HeaderLead], [HeaderNotice] and [Footer]). That is
// an authoring rule, not a safety property: a host still quotes every byte of
// plugin text it shows an agent.
package agent
