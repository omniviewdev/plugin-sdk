package celprofile

import (
	"sync"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The limits of the profile.
const (
	// MaxSourceBytes is the size limit of a predicate's source text. A caller
	// counts bytes. The parser counts characters, which are never more.
	MaxSourceBytes = 16384
	// MaxDepth is the nesting limit of a predicate: the parser's recursion limit
	// and the depth limit of the AST after macro expansion.
	MaxDepth = 64
	// MaxNodes is the node limit of a predicate's AST after macro expansion.
	MaxNodes = 4096
	// MaxCost is the limit of one evaluation, in CEL cost units.
	MaxCost = 100000
	// MaxMemory is the limit of one evaluation, in the aggregate element counts
	// of the values it observes.
	MaxMemory = 65536
	// MaxMemoryDepth is how many levels of a value MaxMemory counts. A value that
	// is deeper counts as over MaxMemory, whatever its size.
	MaxMemoryDepth = 64
	// MaxRegexPatternBytes is the size limit of one literal regex pattern.
	MaxRegexPatternBytes = 256
	// MaxRegexPatternWork is the planning limit of one regex pattern, in RE2
	// program instructions and rune tables.
	MaxRegexPatternWork = 512
	// MaxRegexWork is the planning limit of all the regex patterns of one
	// predicate.
	MaxRegexWork = 4096
)

// sizes counts a value for the memory limit. The engine's own calculator counts five levels and calls a deeper value
// too large, which every object of a real API is. The count of one value stays bounded: it visits at most the
// calculator's 10,000 nodes, and past them the value counts as over the limit too.
//
//nolint:gochecknoglobals // Immutable and safe for concurrent use: one for every program of the profile.
var sizes = types.NewSizeCalculator(types.SizeCalculatorMaxDepth(MaxMemoryDepth))

//nolint:gochecknoglobals // The profile's one parse-only environment: immutable, built on first use and shared.
var parser = sync.OnceValues(func() (*cel.Env, error) {
	env, err := cel.NewEnv(
		cel.CrossTypeNumericComparisons(true),
		cel.ParserRecursionLimit(MaxDepth),
		cel.ParserExpressionSizeLimit(MaxSourceBytes),
	)
	if err != nil {
		return nil, resourcev2.NewError("INTERNAL", "predicate parser initialization failed")
	}
	return env, nil
})

// Parser returns the parse-only CEL environment of the profile, with its parser
// recursion and size limits. Authoring parses drafts with the same environment
// that admits saved queries and checks, so there is one parser configuration.
// The environment is immutable and shared: build a checking environment with
// Extend, and never change the one returned.
//
// Parser refuses a cel-go which is not the exact-comparison fork, as Admit,
// AdmitRegex, ProgramOptions and ToCEL do (see the package documentation).
func Parser() (*cel.Env, error) {
	if err := exactNumeric(); err != nil {
		return nil, err
	}
	return parser()
}

// ProgramOptions returns the options a profile passes to Env.Program: constant
// folding, cost tracking, the cost limit (MaxCost), the memory limit
// (MaxMemory), and an interrupt check at every step of a comprehension, so that
// a cancelled context stops a long evaluation. The cost an evaluation reports
// depends on these options, so a caller that counts it builds its program with
// them. The slice is the caller's, to append the options of its own.
//
// A program needs no environment of Parser, so ProgramOptions refuses a cel-go
// which is not the fork too.
func ProgramOptions() ([]cel.ProgramOption, error) {
	if err := exactNumeric(); err != nil {
		return nil, err
	}
	return programOptions(), nil
}

// programOptions are ProgramOptions without the question about the fork, for the
// probe which answers it.
func programOptions() []cel.ProgramOption {
	return []cel.ProgramOption{
		cel.EvalOptions(cel.OptOptimize, cel.OptTrackCost),
		cel.CostLimit(MaxCost),
		cel.MemoryLimit(MaxMemory),
		cel.MemoryTracking(types.MemoryTrackerSizeCalculator(sizes)),
		cel.InterruptCheckFrequency(1),
	}
}
