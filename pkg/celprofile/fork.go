package celprofile

import (
	"sync"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// forkReplace is the line of the SDK's go.mod which selects the fork
// (TestForkReplaceIsTheOneInGoMod).
const forkReplace = "replace cel.dev/cel-go => github.com/omniviewdev/cel-go v0.33.2-0.20261028172556-d7bb038d8c7b"

// numericAnswers are the linked cel-go's answers to the three comparisons of
// probeNumeric, in order.
type numericAnswers [3]bool

// exactAnswers are the right ones, which the fork gives.
func exactAnswers() numericAnswers { return numericAnswers{true, false, false} }

// probeNumeric asks the linked cel-go three comparisons of 2^63-1 with the
// double 2^63 which upstream v0.33.1 answers wrongly: two order the numbers, and
// one looks the double up in the set that constant folding builds for `in`. It
// asks for behaviour and not for a module version, so it holds under vendoring
// and in a test binary.
func probeNumeric() (numericAnswers, error) {
	var answers numericAnswers
	env, err := cel.NewEnv(cel.CrossTypeNumericComparisons(true))
	if err != nil {
		return answers, err
	}
	for i, source := range [len(answers)]string{
		`dyn(9223372036854775807) < 9223372036854775808.0`,
		`dyn(9223372036854775808.0) <= 9223372036854775807`,
		`dyn(9223372036854775808.0) in [9223372036854775807]`,
	} {
		ast, issues := env.Compile(source)
		if err = issues.Err(); err != nil {
			return answers, err
		}
		program, programErr := env.Program(ast, ProgramOptions()...)
		if programErr != nil {
			return answers, programErr
		}
		out, _, evalErr := program.Eval(cel.NoVars())
		if evalErr != nil {
			return answers, evalErr
		}
		answers[i] = out == types.True
	}
	return answers, nil
}

// judgeNumeric refuses a cel-go which gives any answer but the exact ones.
func judgeNumeric(answers numericAnswers) error {
	if answers != exactAnswers() {
		return unsupported("the CEL profile needs the omniviewdev cel-go fork; add this line to go.mod: " + forkReplace)
	}
	return nil
}

// exactNumeric is the verdict on the linked cel-go. Every entry point of the
// package that returns an error asks it first. The probe runs once, at the first
// question, so that linking the package costs nothing.
//
//nolint:gochecknoglobals // The one probe of the linked cel-go.
var exactNumeric = sync.OnceValue(func() error {
	answers, err := probeNumeric()
	if err != nil {
		return resourcev2.NewError("INTERNAL", "predicate numeric probe failed")
	}
	return judgeNumeric(answers)
})
