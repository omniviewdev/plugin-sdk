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
package eval
