// Package recipe fills a PromQL recipe for the subjects of a query, for the provider that evaluates it: one query for
// them all, and the function that says which subject each series of the answer is of. It sends nothing and sees no URL.
//
// # The recipe
//
// The expression is the owner's PromQL, which this package does not parse beyond its strings and comments. A
// placeholder {{name}} is the whole value of a regular expression matcher of the label name, written name=~"{{name}}"
// among the matchers of a selector, and may be there more than once. A {{ anywhere else, a comment or a string
// included, is refused. Each placeholder has a param of its name and each param a placeholder. A param's value says
// where its text comes from: SubjectID, SubjectScope followed by a dimension, or anything else, which is the text of
// an input that a person gives. An input that has no value is the empty text, which matches only a series without the
// label. The labels of the params are what a series is matched by, so the expression keeps them in its result.
//
// A recipe takes the whole address of its subjects: a param takes SubjectID, and a subject with a scope that no param
// takes is refused. The match is by name, whatever the incarnation, and a frame says so (signals.ScopeName).
//
// A text that begins "subject." is reserved for these words. The compiler cannot tell a person's from the owner's in a
// filled recipe, so whoever takes the value of an input refuses one (ReservedInput).
//
// What the owner writes around the placeholders, a long range or a subquery included, is the server's to limit, with
// the deadline of the read. A query may be MaxQueryBytes long, so a provider sends it in the body of a POST.
//
// # What a value can do
//
// A value of a subject or of a person is untrusted. It is written as a regular expression that matches it and nothing
// else, inside a double quoted string that it cannot end, and with no quote of any other kind and no line break, so
// that it stays text wherever the owner put its matcher. Nothing else of a subject is written into a query.
package recipe
