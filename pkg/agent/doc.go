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
// reads SKILL.md, every reference (and keeps only its name and size) and
// evals/evals.json, by the same reader and the same rules of every file. In
// the evals folder it lists the files evals.json may name and reads nothing
// else; it does not list the folders there, where an eval run writes results.
//
// The text of a pack is plugin-authored data. Load refuses text that imitates
// the host (the envelope tag and the sentences the host writes around plugin
// text, see [EnvelopeTag], [HeaderLead], [HeaderNotice] and [Footer]). That is
// an authoring rule, not a safety property: a host still quotes every byte of
// plugin text it shows an agent.
package agent
