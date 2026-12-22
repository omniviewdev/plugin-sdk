// Package visuals is the rule language of resource visuals: which resources,
// connections or folders a rule targets, the conditions on their facts and the
// style it gives them. Visual packs of plugins and the rules a person writes
// use the same language; a host evaluates the rules, this package only decodes
// and checks them.
//
// The threat model: a rule is untrusted data. [DecodeRule] bounds its size and
// the length of its lists before it decodes them, and [ValidateRule] bounds
// every string. Nothing in a rule is run, expanded or fetched: there are no
// expressions and no regular expressions, and no function here reads a file or
// the network. An error message is a fixed sentence, with the position of the
// condition at fault. Two of them name the text that is wrong, an unknown field
// and an undeclared asset; that text is quoted and cut when it is long.
package visuals
