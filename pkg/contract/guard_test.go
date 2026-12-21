package contract_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// moduleRoot is the directory of go.mod, found from the test's directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err = os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "no go.mod above the test directory")
		dir = parent
	}
}

// sourceFile is one parsed non-test, non-generated Go file of the module.
type sourceFile struct {
	// path is slash-separated, from the module root.
	path string
	file *ast.File
}

// sourceFiles parses every Go file of the module that ships in a build: not a test, not generated, and not in a
// testdata, vendor or hidden folder. The files of pkg/contract are skipped when skipContract is set.
func sourceFiles(t *testing.T, skipContract bool) []sourceFile {
	t.Helper()
	root := moduleRoot(t)
	var files []sourceFile
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != root && (name == "testdata" || name == "vendor" || name == "node_modules" ||
				strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		require.NoError(t, relErr)
		rel = filepath.ToSlash(rel)
		if skipContract && strings.HasPrefix(rel, "pkg/contract/") {
			return nil
		}
		parsed, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		require.NoError(t, parseErr, rel)
		if !ast.IsGenerated(parsed) {
			files = append(files, sourceFile{path: rel, file: parsed})
		}
		return nil
	}))
	require.NotEmpty(t, files)
	return files
}

// versionConstants returns every constant of the files whose name says it is a version and whose value is written
// as a number, a string or the name of another constant in a selector, as "<file>: <name>".
func versionConstants(files []sourceFile) []string {
	var found []string
	for _, source := range files {
		for _, decl := range source.file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if ok && gen.Tok == token.CONST {
				found = append(found, versionSpecs(source.path, gen)...)
			}
		}
	}
	slices.Sort(found)
	return found
}

// versionSpecs is the constants of one const declaration that versionConstants reports.
func versionSpecs(path string, gen *ast.GenDecl) []string {
	var found []string
	for _, spec := range gen.Specs {
		value, isValue := spec.(*ast.ValueSpec)
		if !isValue {
			continue
		}
		for i, name := range value.Names {
			if i < len(value.Values) && versionName(name.Name) && versionValue(value.Values[i]) {
				found = append(found, path+": "+name.Name)
			}
		}
	}
	return found
}

// versionName reports whether a constant name ends in "version" (any case), or starts with it, as VersionMajor does.
func versionName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, "version") || strings.HasPrefix(lower, "version")
}

// versionValue reports whether a constant is given by a literal number or string, or by a selector of another
// package's constant (an alias of a version that moved).
func versionValue(expr ast.Expr) bool {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		return expr.Kind == token.INT || expr.Kind == token.STRING
	case *ast.SelectorExpr:
		return versionName(expr.Sel.Name)
	case *ast.ParenExpr:
		return versionValue(expr.X)
	}
	return false
}

// notWire is every constant that is named like a version and is not the version of a wire surface, with the reason.
// An entry is a reviewed fact; a constant that is not here and not in the table fails the guard.
//
//nolint:gochecknoglobals,lll // One table, one row per constant.
var notWire = map[string]string{
	"pkg/check/fingerprint.go: FingerprintVersion":                  "the domain tag that starts the preimage of a finding fingerprint",
	"pkg/check/fingerprint.go: DurableSubjectKeyVersion":            "the domain tag that starts a durable subject key",
	"pkg/check/types.go: versionNumbers":                            "the count of numbers in a semantic version of a check",
	"pkg/check/types.go: versionRule":                               "a sentence about the version of a check",
	"pkg/resource/v2/address_key.go: AddressKeyVersion":             "the tag that starts an address key; a key encoding, not a wire",
	"pkg/resource/v2/durable_identity.go: durableAddressKeyVersion": "the tag that starts a durable address key",
	"pkg/signals/errors.go: RuleVersion":                            "the name of a refusal rule",
	"pkg/signals/json.go: jsonVersion":                              "a JSON object key of a signals frame",
	"pkg/telemetry/crash/report.go: ReportSchemaVersion":            "the schema of a crash report file the SDK writes; not a host and plugin wire",
	"pkg/telemetry/machineclass/machineclass.go: KeyOSVersion":      "the name of a telemetry attribute",
	"pkg/diagnostics/diagnostics.go: LegacySchemaVersion":           "behaviour of schema 1, which PR 15 deletes with the schema; not a surface major",
}

// mirrored is the version constants that the table also holds, because the file that declares them is not this
// change's to edit. TestMirroredConstantsAgree reads each against its table row.
//
//nolint:gochecknoglobals // One table, one row per constant.
var mirrored = map[string]string{
	"pkg/diagnostics/diagnostics.go: SchemaVersion": "contract.DiagnosticsSchema; pkg/diagnostics is not edited " +
		"by this change",
	"pkg/sdk/plugin.go: CurrentProtocolVersion": "contract.HandshakeProtocol; pkg/sdk/plugin.go is not edited " +
		"by this change",
}

// TestNoWireVersionOutsideTheTable is the guard: a version constant of the SDK is a row of pkg/contract, never a
// declaration beside the package that puts it on a wire. A constant that is named like a version and holds a number
// or a string must be in pkg/contract, or in notWire with the reason that it is not a wire's.
func TestNoWireVersionOutsideTheTable(t *testing.T) {
	var unexpected []string
	for _, hit := range versionConstants(sourceFiles(t, true)) {
		if _, ok := notWire[hit]; ok {
			continue
		}
		if _, ok := mirrored[hit]; ok {
			continue
		}
		unexpected = append(unexpected, hit)
	}
	require.Empty(t, unexpected, "move each into pkg/contract/surfaces.go, or name it in notWire with the reason")
}

// A row of notWire or mirrored that names a constant that is gone is a stale row, and it would hide a new constant
// of the same name.
func TestGuardListsNameLiveConstants(t *testing.T) {
	live := versionConstants(sourceFiles(t, true))
	for _, list := range []map[string]string{notWire, mirrored} {
		for name, reason := range list {
			require.Contains(t, live, name)
			require.NotEmpty(t, reason, name)
		}
	}
}
