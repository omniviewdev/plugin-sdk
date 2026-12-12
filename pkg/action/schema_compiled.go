package action

import (
	"errors"
	"math/big"
)

// Validator holds an admitted schema's immutable assertions. A Validator can
// validate concurrent calls and does not reference mutable input declarations.
type Validator struct {
	root     compiledNode
	wireWork int
}

// CompileSchema admits a declaration and prepares it for repeated validation.
func CompileSchema(schema Schema) (*Validator, error) {
	var validator Validator
	var budget schemaBudget
	if err := budget.property(schema.root(), 1, &validator.root); err != nil {
		return nil, err
	}
	validator.wireWork = budget.work()
	return &validator, nil
}

// ValidateJSON validates one strict tools JSON value under the tools budgets.
// Numeric lexemes remain exact even outside the tagged ranges.
func (v *Validator) ValidateJSON(data []byte) error {
	if err := v.checkCompiled(); err != nil {
		return err
	}
	value, nodes, err := readJSON(data, toolJSONLimits, true)
	if err != nil {
		return err
	}
	if err := checkJSONInstanceWork(v.wireWork, nodes); err != nil {
		return err
	}
	instance := instanceAssertions[any]{accessor: rawAccessor}
	return instance.check(&v.root, value)
}

func (v *Validator) checkCompiled() error {
	if v == nil || v.wireWork == 0 {
		return errors.New("schema validator has not been compiled")
	}
	return nil
}

type compiledNode struct {
	typ        SchemaType
	properties map[string]*compiledNode
	required   []string
	items      *compiledNode
	enum       map[string]struct{}
	minLength  uint64
	minimum    *compiledBound
	maximum    *compiledBound
	closed     bool
}

type compiledBound struct {
	value big.Rat
	words rationalWords
}

type rationalWords struct{ numerator, denominator int }

func countRationalWords(value *big.Rat) rationalWords {
	words := rationalWords{numerator: len(value.Num().Bits()), denominator: 1}
	if !value.IsInt() {
		words.denominator = len(value.Denom().Bits())
	}
	return words
}

func (w rationalWords) compareWork(other rationalWords) int {
	return w.numerator*other.denominator + w.denominator*other.numerator
}
