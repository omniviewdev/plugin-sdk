package credentialgen_test

import (
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
)

var publicPackages = []string{ //nolint:gochecknoglobals // Immutable list shared by the surface tests.
	"github.com/omniviewdev/plugin-sdk/pkg/resource/v2",
	"github.com/omniviewdev/plugin-sdk/pkg/credential",
}

// exportLookup finds compiler export data for the packages and their imports
// through the go command, so that type-checking needs no source importer.
func exportLookup(t *testing.T, paths ...string) func(string) (io.ReadCloser, error) {
	t.Helper()
	args := append([]string{"list", "-export", "-deps", "-f", "{{.ImportPath}} {{.Export}}"}, paths...)
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		t.Fatalf("go list -export: %v", err)
	}
	files := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if path, file, ok := strings.Cut(line, " "); ok && file != "" {
			files[path] = file
		}
	}
	return func(path string) (io.ReadCloser, error) {
		file, ok := files[path]
		if !ok {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(file)
	}
}

// TestEveryExportedTypeExposesNoCredentialHook checks the type-checked method set
// and field set of every exported type in the public packages, promoted members
// included: an embedded slot, marker or unexported helper type must not add an
// exported hook to any of them.
func TestEveryExportedTypeExposesNoCredentialHook(t *testing.T) {
	imp := importer.ForCompiler(token.NewFileSet(), "gc", exportLookup(t, publicPackages...))
	for _, path := range publicPackages {
		pkg, err := imp.Import(path)
		if err != nil {
			t.Fatalf("import %s: %v", path, err)
		}
		checked := 0
		for _, name := range pkg.Scope().Names() {
			tn, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || !tn.Exported() {
				continue
			}
			checked++
			typ := instantiate(tn.Type())
			for _, member := range exportedMembers(typ) {
				if hookName.MatchString(member) {
					t.Errorf("%s.%s exposes %s", path, name, member)
				}
			}
		}
		if checked == 0 {
			t.Fatalf("no exported types found in %s", path)
		}
	}
}

// instantiate gives a generic type the arguments it needs to have a method set.
func instantiate(typ types.Type) types.Type {
	named, ok := typ.(*types.Named)
	if !ok || named.TypeParams().Len() == 0 || named.TypeArgs().Len() != 0 {
		return typ
	}
	args := make([]types.Type, named.TypeParams().Len())
	for i := range args {
		args[i] = types.Universe.Lookup("any").Type()
	}
	inst, err := types.Instantiate(nil, named, args, false)
	if err != nil {
		return typ
	}
	return inst
}

// exportedMembers lists the exported methods of typ and *typ and every exported
// field reachable through embedding.
func exportedMembers(typ types.Type) []string {
	var members []string
	for _, t := range []types.Type{typ, types.NewPointer(typ)} {
		set := types.NewMethodSet(t)
		for sel := range set.Methods() {
			if sel.Obj().Exported() {
				members = append(members, sel.Obj().Name())
			}
		}
	}
	return append(members, exportedFields(typ, map[types.Type]bool{})...)
}

func exportedFields(typ types.Type, seen map[types.Type]bool) []string {
	if ptr, ok := typ.Underlying().(*types.Pointer); ok {
		typ = ptr.Elem()
	}
	if seen[typ] {
		return nil
	}
	seen[typ] = true
	st, ok := typ.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	var fields []string
	for field := range st.Fields() {
		if field.Exported() {
			fields = append(fields, field.Name())
		}
		if field.Embedded() {
			fields = append(fields, exportedFields(field.Type(), seen)...)
		}
	}
	return fields
}
