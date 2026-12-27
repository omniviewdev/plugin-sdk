// Package checktest runs the checks of a plugin against the fixtures that they name, with the evaluator that the
// host runs. A plugin tests its pack with one call:
//
//	func TestChecks(t *testing.T) { checktest.Run(t, []check.Pack{pack}, ".") }
//
// It reads only the files under dir, writes nothing and uses no clock: the time of an evaluation is the now of
// its fixture. It refuses to run in a build without the host's CEL library.
//
// # What fails
//
// Every issue of the packs, and every issue of a check for a type that a fixture declares, the advice to an author
// and a disabled fix included. A check that lacks a fires, a clears or an unknown fixture. A fixture with a
// member that is not known, or a value that its type does not declare. A result that is not what is expected, a
// result of a check that names the fixture that is not expected, and an outcome that the check names the fixture
// for that no expected result has.
//
// # Fixtures
//
// A fixture is evaluated for the checks that name it, those that it expects a result of and those at the other end
// of a link that it expects. An expectation with links, an empty list included, also has every check judged that
// the finding could be linked to, by explains or same_as. A fixture declares its types whole, with the facts that
// those checks read.
//
// One YAML document. Every YAML file under fixtures/, and beside a fixture that a check names, must be named by a
// check, so keep fixtures in a directory of their own:
//
//	types:            # the resource types of the subjects, as a catalog declares them, with a strong environment
//	now: 2026-12-01T00:00:00Z
//	params:           # optional: overrides, by check id
//	subjects:
//	  - id: web
//	    type: widget
//	    provider: demo      # optional: the owner of the checks
//	    address: {id: web, scope: {namespace: default}}
//	    sensitive: false    # optional
//	    facts: {status: failed}     # name, type and the scope are filled in where left out
//	    body: {...}                 # optional
//	    bindings:                   # optional, by name: a status, or the value of its kind
//	      owners: {related: [{subject: api, relation: owns, direction: in}]}
//	      cpu: {status: unavailable}
//	    fired: {demo/widget.ports: [http]}   # optional: parts with an open finding
//	expect:
//	  - subject: web
//	    check: demo/widget.failed
//	    part: ""            # optional
//	    outcome: fire       # fire, clear or unknown
//	    reason: ""          # optional, for unknown
//	    message: ...        # optional
//	    reasons: [...]      # optional: the reason of each link of cause, filled
//	    evidence: {name: value}   # optional: every item that has a value
//	    no_evidence: {name: forbidden}   # optional: every item that has none, and why
//	    fingerprint: ...    # optional
//	    links: [{kind: causes, subject: api, check: demo/widget.slow}]   # optional: every link from the finding
//
// A related value holds type, name, relation, direction and facts, and subject, which names the subject of the
// fixture that the object is and is what a link is made to; such a value takes type and name from the subject.
// The other values are those of eval.BindingValue: changes, count, versions, metric, events, findings and
// detector. A subject that gives no binding has no reader, as a host that serves none; one that gives some cannot
// read the others.
package checktest
