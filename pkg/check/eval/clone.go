package eval

import (
	"reflect"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// clone copies what a check holds by reference, at every depth, so that a pack that the caller changes or
// reuses does not change a compiled check. It walks the type rather than naming its members, so a member that
// the format gains is copied too. It runs once for each check, when it compiles.
func clone(data check.Check) check.Check {
	detach(reflect.ValueOf(&data).Elem())
	return data
}

// detach replaces every slice, map and pointer that v reaches through exported members with a copy of its own. v is
// settable and holds a shallow copy. A check is a tree: no value of the format can hold itself.
func detach(v reflect.Value) {
	switch v.Kind() { //nolint:exhaustive // The other kinds hold nothing by reference that a check can have.
	case reflect.Pointer:
		if !v.IsNil() {
			own := reflect.New(v.Type().Elem())
			own.Elem().Set(v.Elem())
			detach(own.Elem())
			v.Set(own)
		}
	case reflect.Slice:
		if !v.IsNil() {
			own := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			reflect.Copy(own, v)
			for i := range own.Len() {
				detach(own.Index(i))
			}
			v.Set(own)
		}
	case reflect.Map:
		if !v.IsNil() {
			own := reflect.MakeMapWithSize(v.Type(), v.Len())
			for entry := v.MapRange(); entry.Next(); {
				value := reflect.New(v.Type().Elem()).Elem()
				value.Set(entry.Value())
				detach(value)
				own.SetMapIndex(entry.Key(), value)
			}
			v.Set(own)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if field := v.Field(i); field.CanSet() {
				detach(field)
			}
		}
	default:
	}
}
