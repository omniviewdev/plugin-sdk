package eval

import (
	"cmp"
	"reflect"
	"slices"
	"sync/atomic"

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
// use the iterator. The keys are sorted when the map is first walked and are kept: the map does not change while an
// ordered map of it is held, and a map that the program folded to a constant is read by every evaluation of it.
//
// This is here and not in the CEL fork: there the walk is that of four map implementations, their iterators and their
// folds, and every other user of the engine would pay for the order.
type ordered struct {
	traits.Mapper

	keys atomic.Pointer[[]ref.Val]
}

// Iterator implements traits.Iterable.
func (o *ordered) Iterator() traits.Iterator {
	keys := o.keys.Load()
	if keys == nil {
		var sorted []ref.Val
		for it := o.Mapper.Iterator(); it.HasNext() == types.True; {
			sorted = append(sorted, it.Next())
		}
		slices.SortFunc(sorted, compareKeys)
		keys = &sorted
		o.keys.Store(keys)
	}
	return types.NewRefValList(orderedAdapter{memo: nil}, *keys).Iterator()
}

// AggregateSize implements types.AggregateSizeVisitor: memory tracking reads the size that the map holds, and a size
// does not depend on an order.
func (o *ordered) AggregateSize(sizer types.AggregateSizer) uint32 {
	if held, ok := o.Mapper.(types.AggregateSizeVisitor); ok {
		return held.AggregateSize(sizer)
	}
	return sizer.AggregateSize(o.Mapper)
}

// IsZeroValue implements traits.Zeroer.
func (o *ordered) IsZeroValue() bool { return o.Size() == types.IntZero }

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

// mapMemo holds the ordered map of each map of a subject that has been read, by the identity of the map. A value
// holds its map, so no other map takes its place while it is here.
type mapMemo map[uintptr]ref.Val

// orderedAdapter is the default adapter with ordered maps, at every depth: a map and a list adapt what they hold with
// the adapter that made them. With a memo, a map is wrapped once however often it is read.
//
// A wrapped map lives as long as the value it wraps. The memo of the body of a subject is cleared with the subject,
// that of the bindings of an evaluation with the evaluation, and the maps of a param are wrapped as it is bound, with
// no memo, and live with the values that were bound. Nothing else holds a wrapped map.
type orderedAdapter struct{ memo mapMemo }

// NativeToValue implements types.Adapter.
func (a orderedAdapter) NativeToValue(value any) ref.Val {
	switch v := value.(type) {
	case map[string]any:
		if a.memo == nil {
			return orderedOf(types.NewStringInterfaceMap(a, v), len(v))
		}
		key := reflect.ValueOf(v).Pointer()
		held, ok := a.memo[key]
		if !ok {
			held = orderedOf(types.NewStringInterfaceMap(a, v), len(v))
			a.memo[key] = held
		}
		return held
	case map[string]string:
		return orderedOf(types.NewStringStringMap(a, v), len(v))
	case []any:
		return types.NewDynamicList(a, v)
	}
	return types.DefaultTypeAdapter.NativeToValue(value)
}

// frozen is a bound value with every map in it wrapped, once: a program reads it in every evaluation. A value that
// holds no map is returned as it is.
func frozen(value any) any {
	adapter := orderedAdapter{memo: nil}
	switch v := value.(type) {
	case map[string]any:
		members := make(map[string]any, len(v))
		for name, member := range v {
			members[name] = frozen(member)
		}
		return adapter.NativeToValue(members)
	case []any:
		if !holdsMap(v) {
			return v
		}
		items := make([]any, len(v))
		for i, item := range v {
			items[i] = frozen(item)
		}
		return adapter.NativeToValue(items)
	}
	return value
}

// holdsMap reports whether a map is in the list, at any depth.
func holdsMap(list []any) bool {
	return slices.ContainsFunc(list, func(item any) bool {
		if _, ok := item.(map[string]any); ok {
			return true
		}
		inner, ok := item.([]any)
		return ok && holdsMap(inner)
	})
}

// orderedOf is m in order. A map of fewer than two keys has one order as it is, and is not wrapped.
func orderedOf(m traits.Mapper, keys int) ref.Val {
	const unordered = 2
	if keys < unordered {
		return m
	}
	return &ordered{Mapper: m, keys: atomic.Pointer[[]ref.Val]{}}
}

// orderLiterals orders the maps that an expression writes. A map of constants is folded here, as the engine would
// fold it: the engine folds the maps it knows as its own, and it would not know a wrapped one.
func orderLiterals() cel.ProgramOption {
	return cel.CustomDecorator(func(i interpreter.Interpretable) (interpreter.Interpretable, error) {
		made, ok := i.(interpreter.InterpretableConstructor)
		if !ok || made.Type() != types.MapType {
			return i, nil
		}
		for _, part := range made.InitVals() {
			if _, constant := part.(interpreter.InterpretableConst); !constant {
				return orderedLiteral{made}, nil
			}
		}
		value := order(made.Eval(interpreter.EmptyActivation()))
		if types.IsError(value) {
			return orderedLiteral{made}, nil
		}
		return interpreter.NewConstValue(made.ID(), value), nil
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
