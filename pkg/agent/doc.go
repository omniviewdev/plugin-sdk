// Package agent reads the agent pack of a plugin: the instructions, prompts and
// skills it ships under agent/ and lists in the agent key of plugin.yaml.
//
// [Load] reads only the files the manifest declares, through the given fs.FS,
// and only after it has checked each file's size against its bound. It refuses
// a symbolic link anywhere under agent/ and never follows one. It lists the
// folders on the way to the declared paths, so it can report a file that the
// manifest does not declare, but it never opens one. Nothing in a pack is run,
// expanded or rendered: a prompt's {{argument}} placeholders are checked, not
// filled.
//
// The text of a pack is plugin-authored data. Load refuses text that imitates
// the host (the envelope tag and the sentences the host writes around plugin
// text, see [EnvelopeTag], [HeaderLead], [HeaderNotice] and [Footer]). That is
// an authoring rule, not a safety property: a host still quotes every byte of
// plugin text it shows an agent.
//
// Skills are read by a later part of this package; this part checks that a
// declared skill folder exists.
package agent
