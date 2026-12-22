// Package visuals is the rule language of resource visuals: which resources,
// connections or folders a rule targets, the conditions on their facts and the
// style it gives them. Visual packs of plugins and the rules a person writes
// use the same language; a host evaluates the rules, this package only decodes
// and checks them.
//
// A plugin that declares the visuals capability ships packs: files in its
// visuals folder that hold the styles of its resource types, its connection and
// resource rules, its graph hints and the artwork beside them. [ParsePack] reads
// one pack. [ValidateDeclared] checks all that a manifest declares, as a host
// does before it installs the plugin, and reports what it accepted; a plugin's
// own tests can call it on the plugin's folder.
//
// A pack also holds graph hints: how a plugin's relations are drawn, where its
// resource types rank, which facts their cards show and which lenses it adds.
// [DecodeGraphHints] decodes and checks one pack's, and [GraphBudget] holds the
// limits the packs of one plugin share. A refusal of graph hints is a
// [*GraphHintError].
//
// The threat model: rules and packs are untrusted data. [DecodeRule] bounds a
// rule's size, and the length of its lists and strings, before it decodes them,
// and [ValidateRule] checks each against the language's own bound. A pack is
// bounded the same way: its file and each asset by size before they are read,
// each list by length and each string outside the graph section before they are
// built. The graph section is bounded as a whole, and its lists are counted: the
// style budget measures its strings and names them. Nothing in a rule or a pack
// is run, expanded or fetched: there are no expressions and no regular
// expressions, and artwork is kept as bytes. No function here uses the network,
// and a file is read only through the [io/fs.FS] or [ReadFunc] the caller passes.
//
// An error message is a fixed sentence, with where the fault is: the file, the
// section and the position in it. Some also name what is wrong: a path, an id,
// an unknown field, an undeclared asset or a resource type with too many graph
// hints. That text is quoted and cut when it is long.
//
// The files testdata/*.golden record what the host's validator did with each
// rule, graph section, pack and declaration of a corpus before this code moved
// here. The command internal/visualsgolden writes them from the host's code, at
// a commit it names; this package never does.
package visuals
