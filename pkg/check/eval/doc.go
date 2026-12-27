// Package eval is the evaluator of checks, one for a host and for a test harness. It compiles the expressions of a pack
// under the profile omniview.check-predicate.v1: package celprofile plus the variables of a check.
//
// Compile takes the packs of one owner and returns a Library of the checks that have no refusal, with every problem of
// the others: the rules of check.Validate and the rules that need CEL. An expression reads self.facts by literal names,
// self.body when the check needs it (self is used in no other way), params and, for a check with a clock, now.
// A problem of an expression is a fixed sentence with its position, since the diagnostics of CEL quote the
// expression.
//
// A check compiles once for each content of the body of a resource type (Check.Program), and any number of
// goroutines may share it.
//
// An Evaluator judges one Subject at a time with those programs. It reads no clock, keeps what a Redactor allows
// of the subject, and ends every evaluation in fire, clear or unknown.
//
// # For the author of a pack
//
// An author does not call this package: package check/checktest compiles the pack and runs it against its
// fixtures, and templates/checks is a sample to start from. In an expression, self.facts holds the facts of the
// subject, self.body its value for a check that needs it, params the params and each binding its own name.
//
// # For the host engine
//
// Evidence is data. It keeps the value of a fact and of a binding as it was, control and format characters
// included, is never escaped in storage and is never drawn unescaped: escaping it is the displayer's duty. A
// part name is the same. Offer no fix that Program.DisabledFixes names.
//
// # Typed facts
//
// Env.Facts, built by NewFacts from the declaration of a resource type, holds a check against what the type
// declares: name, type, labels, one string for each identity or query dimension, and ResourceType.Facts.
// Check.Program refuses a check that reads a fact the type does not declare, and disables a fix that does; a
// host skips the check for that type. A fact read by name, or by a literal name in brackets, is one read.
//
// A declared fact that is compared, or worked on, as something its kind is not draws an AuthorOnly issue and
// refuses nothing: a walk of an expression cannot prove every guard of it. All numbers are one kind.
//
// Typing changes no verdict: CEL sees the facts as dynamic, the programs that run are those of dynamic facts,
// and a declared fact that a subject lacks is missing. Without Env.Facts, nothing is judged.
//
// # Bindings
//
// An expression reads each binding of its check (check.Binding) as a variable with the binding's name. The
// Subject's BindingReader gives the values, and it is asked only when the verdict needs them: the predicate, the
// list of Each and its key are first run with the bindings unknown (CEL partial evaluation). Where the predicate
// is false whatever they hold, the result is clear and nothing is read, so a binding that cannot be read does not
// make it unknown. Else every binding of the check is read, once in an evaluation and in the order of the names,
// and the expression is run again: one that cannot be read then makes the evaluation unknown with its reason,
// never a clear, also where the predicate was true without it, since what a check says of what it found reads
// them. One that only explains names (Read.LinkOnly) is no part of a verdict and is not read. A variable of a
// macro shadows a binding of its name. The shapes are those of package check, and testdata/bindings pins them:
//
//   - related: a list of {type, name, relation, direction, facts}, at most related.max, or
//     check.MaxRelatedNodes
//   - history, changes: a list of {at, before, after}; count: an int; versions: a list of {at, value}. At most
//     MaxHistoryItems
//   - metric: {value, at, unit}
//   - events: a list of {at, reason, severity, message, count}, at most MaxEvents
//   - findings: a list of {fingerprint, check, class, severity, part}
//   - detector: a bool, number or string, or a map of these
//
// at is a timestamp. A list beyond its cap is over-budget, and a value beyond the protocol's rule for one
// (resourcev2.ValidateValue) is over-budget or invalid by that rule. The params of a fix and its rollback also
// read evidence.<name>.
//
// An offer says what the params of each fix read (ParamReads), so that a host can refuse one that reads what it would
// not show. A path is told whole: self.body.items.filter(i, i.ok)[0].name reads every member of the elements it keeps,
// not only the name. A key that is computed reads any member of what it indexes.
package eval
