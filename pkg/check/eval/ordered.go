package eval

import (
	"cmp"
	"slices"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/interpreter"
)

// A map is walked in the order of its keys. CEL walks a map in the order that Go gives it, which differs from run to
// run, so an expression such as labels.map(k, k)[0] would give another verdict, text or param for the same subject. A
// person approves the params of a fix by their values, so they must be the same each time. A map reaches an expression
// in two ways, and both are ordered here: a value of the subject through the adapter of the environment, and a map
// that the expression itself writes through the decorator of its program.

// ordered is a map whose iterator gives its keys in order. It holds no other way to walk the map, so comprehensions
// use the iterator.
type ordered struct{ traits.Mapper }

// Iterator implements traits.Iterable.
func (o ordered) Iterator() traits.Iterator {
	var keys []ref.Val
	for it := o.Mapper.Iterator(); it.HasNext() == types.True; {
		keys = append(keys, it.Next())
	}
	slices.SortFunc(keys, compareKeys)
	return types.NewRefValList(orderedAdapter{}, keys).Iterator()
}

// compareKeys orders keys by their type and then by their value.
func compareKeys(a, b ref.Val) int {
	if order := cmp.Compare(a.Type().TypeName(), b.Type().TypeName()); order != 0 {
		return order
	}
	if comparer, ok := a.(traits.Comparer); ok {
		if compared, known := comparer.Compare(b).(types.Int); known {
			return int(compared)
		}
	}
	return 0
}

// orderedAdapter is the default adapter with ordered maps, at every depth: a map and a list adapt what they hold with
// the adapter that made them.
type orderedAdapter struct{}

// NativeToValue implements types.Adapter.
func (a orderedAdapter) NativeToValue(value any) ref.Val {
	switch v := value.(type) {
	case map[string]any:
		return orderedOf(types.NewStringInterfaceMap(a, v), len(v))
	case map[string]string:
		return orderedOf(types.NewStringStringMap(a, v), len(v))
	case []any:
		return types.NewDynamicList(a, v)
	}
	return types.DefaultTypeAdapter.NativeToValue(value)
}

// orderedOf is m in order. A map of fewer than two keys has one order as it is, and is not wrapped.
func orderedOf(m traits.Mapper, keys int) ref.Val {
	const unordered = 2
	if keys < unordered {
		return m
	}
	return ordered{m}
}

// orderLiterals orders the maps that an expression writes.
func orderLiterals() cel.ProgramOption {
	return cel.CustomDecorator(func(i interpreter.Interpretable) (interpreter.Interpretable, error) {
		if made, ok := i.(interpreter.InterpretableConstructor); ok && made.Type() == types.MapType {
			return orderedLiteral{made}, nil
		}
		return i, nil
	})
}

type orderedLiteral struct {
	interpreter.InterpretableConstructor
}

// Eval implements interpreter.Interpretable.
func (o orderedLiteral) Eval(act interpreter.Activation) ref.Val {
	return order(o.InterpretableConstructor.Eval(act))
}

// Exec implements interpreter.InterpretableV2.
func (o orderedLiteral) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	if made, ok := o.InterpretableConstructor.(interpreter.InterpretableV2); ok {
		return order(made.Exec(frame))
	}
	return order(o.InterpretableConstructor.Eval(frame))
}

func order(value ref.Val) ref.Val {
	if m, ok := value.(traits.Mapper); ok {
		if size, known := m.Size().(types.Int); known {
			return orderedOf(m, int(size))
		}
	}
	return value
}
