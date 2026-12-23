// Package recipe fills a PromQL recipe for the subjects of a query, for the provider that evaluates it: one query for
// them all, and the function that says which subject each series of the answer is of. It sends nothing and sees no URL.
//
// # The recipe
//
// The expression is the owner's PromQL, which this package does not parse. A placeholder {{name}} is the whole value of
// a regular expression matcher of the label name, written name=~"{{name}}" among the matchers of a selector, and may be
// there more than once. Each placeholder has a param of its name and each param a placeholder. A param's value says
// where its text comes from: SubjectID, SubjectScope followed by a dimension, or anything else that does not begin with
// "subject.", which is the text of an input that a person gives. An input that has no value is the empty text, which
// matches only a series without the label. At least one param takes something of the subject, and the labels of the
// params are what a series is matched by, so the expression keeps them in its result.
//
// # What a value can do
//
// A value of a subject or of a person is untrusted. It is written as a regular expression that matches it and nothing
// else, inside a double quoted string that it cannot end, and with no quote of any other kind and no line break, so
// that it stays text wherever the owner put its matcher. Nothing else of a subject is written into a query.
package recipe
