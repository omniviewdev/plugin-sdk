package check_test

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// A host decodes a pack strictly, so that a misspelt member is an error, and admits each check by the rules that this
// package holds: a severity that a check may have, and a version that gives the check a major number.
func Example_decodePack() {
	const text = `
schema: omniview.checks/v1
checks:
  - id: user/pod.restarts
    version: 1.0.0
    title: A pod restarts
    category: reliability
    severity: debug
    maturity: stable
    target: { provider: kubernetes, type: core::v1::Pod }
    when: self.facts.restarts > 5
`
	var pack check.Pack
	decoder := yaml.NewDecoder(strings.NewReader(text))
	decoder.KnownFields(true)
	if err := decoder.Decode(&pack); err != nil {
		fmt.Println(err)
		return
	}
	for _, c := range pack.Checks {
		major, err := c.Major()
		fmt.Println(c.ID, major, err)
		fmt.Println(check.ValidSeverity(c.Severity))
	}
	// Output:
	// user/pod.restarts 1 <nil>
	// a check's severity is info, warning, error or fatal: a finding is not a log line
}

// A type that declares a strong environment has a durable identity. Its subjects take the durable key, and a finding on
// one has a fingerprint that is the same on every restart and for every connection to the environment.
func ExampleDurableSubjectKey() {
	environment := []resourcev2.EnvironmentIdentity{
		{Scheme: "env.v1", ID: "1", Strength: resourcev2.EnvironmentStrong, Exclusive: true},
		{Scheme: "host.v1", ID: "h", Strength: resourcev2.EnvironmentWeak},
	}
	address := resourcev2.DurableAddress{Provider: "p", Type: "t", ID: "o"}

	key, ok, err := check.DurableSubjectKey("plugin", environment, address)
	fmt.Println(ok, err)
	fmt.Println(key)

	// A type with no strong fingerprint has no durable identity and gets no key.
	_, ok, err = check.DurableSubjectKey("plugin", environment[1:], address)
	fmt.Println(ok, err)
	// Output:
	// true <nil>
	// ["omniview.finding-subject.v1","plugin",[["env.v1","1"]],"[\"omniview.durable-address.v1\",\"p\",\"t\",[],\"o\"]"]
	// false <nil>
}

// The fingerprint of a finding on the whole subject has no part, and the fingerprint of a finding on one element of a
// list, such as one container of a pod, has it.
func ExampleFingerprint() {
	whole := check.Fingerprint("kubernetes", "kubernetes/pod.no-memory-limit", 1, "subject-1", nil)
	part := check.Fingerprint("kubernetes", "kubernetes/pod.no-memory-limit", 1, "subject-1",
		&resourcev2.Part{Kind: "container", Name: "app"})
	fmt.Println(whole)
	fmt.Println(part)
	// Output:
	// a99d4636eb5f3b1b4056f9e9e5b3999e96a6dddec3fda3fe28c40961fe577e2f
	// a0ff5eb77699fb555039a5d94c6f117d90fa5797a2cbf614c67db1686b1fa848
}
