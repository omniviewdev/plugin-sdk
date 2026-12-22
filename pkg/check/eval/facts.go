package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strconv"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/types"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The facts that a host derives for every object, beside one for each dimension of its type.
const (
	factName   = "name"
	factType   = "type"
	factLabels = "labels"
)

// Why NewFacts gives no Facts.
var (
	// ErrNoDescriptor is for a descriptor that names no type: there is nothing to hold a check against.
	ErrNoDescriptor = errors.New("there is no descriptor of the type")
	// ErrUnsupportedDescriptor is for a descriptor past the bounds of the protocol, which this code does not read.
	ErrUnsupportedDescriptor = errors.New("the declarations of the type are past the bounds of the protocol")
)

// Facts is what a resource type declares of its facts. It does not change once built, so a host builds it once for
// a type and any number of checks share it.
type Facts struct {
	fields map[string]*types.Type
	key    string
}

// NewFacts returns the facts of a resource type: name, type and labels, one string for each identity or query
// dimension, and the facts that the type declares. It returns ErrNoDescriptor or ErrUnsupportedDescriptor and a
// nil Facts otherwise, which leaves the facts dynamic.
func NewFacts(typ resourcev2.ResourceType) (*Facts, error) {
	if typ.Type == "" {
		return nil, ErrNoDescriptor
	}
	dimensions := [...][]resourcev2.Dimension{typ.IdentityDimensions, typ.QueryDimensions}
	// Every count is held before the map is made. A descriptor that a host admitted is within them.
	if len(typ.Facts) > resourcev2.MaxFactFields ||
		len(dimensions[0]) > resourcev2.MaxValueNodes || len(dimensions[1]) > resourcev2.MaxValueNodes {
		return nil, ErrUnsupportedDescriptor
	}
	left := resourcev2.MaxMessageBytes
	for _, list := range dimensions {
		for _, dimension := range list {
			if left -= len(dimension.Name); left < 0 {
				return nil, ErrUnsupportedDescriptor
			}
		}
	}
	fields := make(map[string]*types.Type, len(typ.Facts)+len(dimensions[0])+len(dimensions[1]))
	for i := range typ.Facts {
		if len(typ.Facts[i].Name) > resourcev2.MaxFactNameBytes {
			return nil, ErrUnsupportedDescriptor
		}
		fields[typ.Facts[i].Name] = factCELType(typ.Facts[i].Kind)
	}
	// The host's own facts come before a declared fact of the same name, as they do when one is read.
	for _, list := range dimensions {
		for _, dimension := range list {
			fields[dimension.Name] = types.StringType
		}
	}
	fields[factName], fields[factType] = types.StringType, types.StringType
	fields[factLabels] = types.NewMapType(types.StringType, types.StringType)

	digest := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		// Each part says its length, so that no name can pass for a name and what follows it.
		for _, part := range [...]string{name, fields[name].String()} {
			digest.Write([]byte(strconv.Itoa(len(part)) + ":" + part))
		}
	}
	return &Facts{fields: fields, key: "facts:" + hex.EncodeToString(digest.Sum(nil))}, nil
}

// ContentKey names the declarations by their content, and is empty for a nil Facts. Two types that declare the
// same facts have the same key.
func (f *Facts) ContentKey() string {
	if f == nil {
		return ""
	}
	return f.key
}

func factCELType(kind resourcev2.FactKind) *types.Type {
	switch kind {
	case resourcev2.FactKindString:
		return types.StringType
	case resourcev2.FactKindStrings:
		return types.NewListType(types.StringType)
	case resourcev2.FactKindStringMap:
		return types.NewMapType(types.StringType, types.StringType)
	case resourcev2.FactKindBool:
		return types.BoolType
	case resourcev2.FactKindNumber:
		return types.DoubleType
	}
	return types.DynType
}

// The classes of a value, by which a use of a fact is judged. All numbers are one class. The empty class is a
// value whose kind is not known before it is read.
const (
	classNumber = "number"
	classString = "string"
	classBool   = "bool"
	classList   = "list"
	classMap    = "map"
	classNull   = "null"
)

func classOf(t *types.Type) string {
	if t == nil {
		return ""
	}
	switch t.Kind() { //nolint:exhaustive // Every other kind says nothing certain of a value.
	case types.IntKind, types.UintKind, types.DoubleKind:
		return classNumber
	case types.StringKind:
		return classString
	case types.BoolKind:
		return classBool
	case types.ListKind:
		return classList
	case types.MapKind:
		return classMap
	case types.NullTypeKind:
		return classNull
	case types.BytesKind:
		return "bytes"
	case types.TimestampKind:
		return "timestamp"
	case types.DurationKind:
		return "duration"
	default:
		return ""
	}
}

// misused returns the name of a fact that a checked expression compares, or works on, as something its kind is
// not. It reads only what the type of each operand says for certain, so that it refuses nothing that the values
// of the declared kinds could satisfy: a mistake that it cannot be sure of goes unreported.
func (f *Facts) misused(checked *cel.Ast) (string, bool) {
	native := checked.NativeRep()
	use := factUse{facts: f, ast: native, name: "", found: false}
	celast.PostOrderVisit(native.Expr(), celast.NewExprVisitor(use.visit))
	return use.name, use.found
}

// factUse looks for the first misuse of a fact in one expression.
type factUse struct {
	facts *Facts
	ast   *celast.AST
	name  string
	found bool
}

// operand is an argument of a call: its class, and the fact that it reads, if it reads one.
type operand struct {
	of    *types.Type
	class string
	fact  string
	reads bool
}

func (u *factUse) visit(expr celast.Expr) {
	if u.found || expr.Kind() != celast.CallKind {
		return
	}
	call := expr.AsCall()
	exprs := call.Args()
	if call.IsMemberFunction() {
		exprs = append([]celast.Expr{call.Target()}, exprs...)
	}
	args := make([]operand, len(exprs))
	for i, arg := range exprs {
		name, declared, reads := u.read(arg)
		if !reads {
			declared = u.ast.GetType(arg.ID())
		}
		args[i] = operand{of: declared, class: classOf(declared), fact: name, reads: reads}
	}
	for i := range args {
		if args[i].reads && args[i].class != "" && wrong(call.FunctionName(), args, i) {
			u.name, u.found = args[i].fact, true
			return
		}
	}
}

// wrong reports whether the call of a function cannot be meant with the fact that its argument at reads, whose
// class is known.
func wrong(function string, args []operand, at int) bool {
	class := args[at].class
	switch function {
	case operators.Equals, operators.NotEquals:
		return differ(class, args[len(args)-1-at].class)
	case operators.Less, operators.LessEquals, operators.Greater, operators.GreaterEquals:
		return class == classList || class == classMap || differ(class, args[len(args)-1-at].class)
	case operators.Add:
		return class == classBool || class == classMap || differ(class, args[len(args)-1-at].class)
	case operators.Subtract, operators.Multiply, operators.Divide, operators.Modulo, operators.Negate:
		return class != classNumber || (len(args) > 1 && differ(class, args[len(args)-1-at].class))
	case operators.In:
		if at == 0 {
			return differ(class, elementClass(args[1].of))
		}
		return (class != classList && class != classMap) || differ(args[0].class, elementClass(args[1].of))
	case overloads.StartsWith, overloads.EndsWith, overloads.Contains, overloads.Matches:
		return class != classString
	case overloads.Size:
		return class == classNumber || class == classBool
	}
	return false
}

// differ reports whether two classes are both known, neither of them null, and are not one.
func differ(a, b string) bool {
	return a != "" && b != "" && a != classNull && b != classNull && a != b
}

// elementClass is the class of what in looks for in a list or a map.
func elementClass(t *types.Type) string {
	if (classOf(t) != classList && classOf(t) != classMap) || len(t.Parameters()) == 0 {
		return ""
	}
	return classOf(t.Parameters()[0])
}

// read returns the declared type of what an expression reads of a fact, a fact or an element of one, and the name
// of the fact.
func (u *factUse) read(expr celast.Expr) (string, *types.Type, bool) {
	if name, ok := factOf(expr); ok {
		declared, known := u.facts.fields[name]
		return name, declared, known
	}
	var of celast.Expr
	indexed := false
	switch {
	case expr.Kind() == celast.SelectKind && !expr.AsSelect().IsTestOnly():
		of = expr.AsSelect().Operand()
	case expr.Kind() == celast.CallKind && expr.AsCall().FunctionName() == operators.Index:
		of, indexed = expr.AsCall().Args()[0], true
	default:
		return "", nil, false
	}
	name, declared, ok := u.read(of)
	switch {
	case ok && classOf(declared) == classList && indexed:
		return name, declared.Parameters()[0], true
	case ok && classOf(declared) == classMap:
		return name, declared.Parameters()[1], true
	}
	return "", nil, false
}

// undeclared is the problem of a read of a fact that a type does not declare. The name is written only when it
// has the grammar of the name of a fact, so that the message holds no other text of the pack.
func undeclared(name string) string {
	if !isFactName(name) {
		return "the check reads a fact that the type does not declare"
	}
	return "the check reads the fact " + name + ", which the type does not declare"
}

// misuse is the problem of a fact that is used as something its kind is not, with its name written as undeclared
// writes it.
func misuse(name string) string {
	if !isFactName(name) {
		return "the check uses a fact as a value of another kind"
	}
	return "the check uses the fact " + name + " as a value of another kind"
}

// isFactName reports whether name matches [a-z][a-zA-Z0-9.]{0,63}.
func isFactName(name string) bool {
	if name == "" || len(name) > resourcev2.MaxFactNameBytes || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, c := range []byte(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.':
		default:
			return false
		}
	}
	return true
}
