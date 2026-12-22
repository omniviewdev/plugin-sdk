// Package visuals is the rule language of resource visuals: which resources,
// connections or folders a rule targets, the conditions on their facts and the
// style it gives them. Visual packs of plugins and the rules a person writes
// use the same language; a host evaluates the rules, this package only decodes
// and checks them.
//
// A pack also holds graph hints: how a plugin's relations are drawn, where its
// resource types rank, which facts their cards show and which lenses it adds.
// [DecodeGraphHints] decodes and checks one pack's, and [GraphBudget] holds the
// limits the packs of one plugin share. A refusal of graph hints is a
// [*GraphHintError].
//
// The threat model: a rule is untrusted data. [DecodeRule] bounds its size, and
// the length of its lists and strings, before it decodes them, and
// [ValidateRule] checks each against the language's own bound. Nothing in a rule
// is run, expanded or fetched: there are no expressions and no regular
// expressions, and no function here reads a file or the network. An error
// message is a fixed sentence, with the position of the condition at fault.
// Three of them name the text that is wrong: an unknown field, an undeclared
// asset and a resource type with too many graph hints. That text is quoted and
// cut when it is long.
//
// testdata/refusals.golden and testdata/graph.golden record what the host's
// validator did with each rule and graph section of a corpus before this code
// moved here. The command internal/visualsgolden writes them from the host's
// code, at a commit it names; this package never does.
package visuals
