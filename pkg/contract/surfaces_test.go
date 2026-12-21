package contract_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
)

const contractImport = "github.com/omniviewdev/plugin-sdk/pkg/contract"

// Every value the SDK put on a wire before the constants moved here, written out. The numbers are a promise to the
// peers in the field: a change to one is a change of a wire, and so a change to this test.
func TestEveryWireValueIsWhatItWasBeforeTheMove(t *testing.T) {
	require.Equal(t, 1, contract.HandshakeProtocol)
	require.Equal(t, "2", contract.RPCMetaProtocol)
	require.EqualValues(t, 5, contract.ResourceWire)
	require.EqualValues(t, 2, contract.HostConnectionsWire)
	require.EqualValues(t, 1, contract.HostGraphWire)
	require.EqualValues(t, 2, contract.ExecSessionWire)
	require.EqualValues(t, 2, contract.LogsSessionWire)
	require.EqualValues(t, 2, contract.MetricSessionWire)
	require.Equal(t, 2, contract.NetworkerSessionWire)
	require.Equal(t, 2, contract.MetricFiniteWire)
	require.EqualValues(t, 1, contract.CredentialWire)
	require.EqualValues(t, 1, contract.ActivityWire)
	require.Equal(t, 2, contract.DiagnosticsSchema)
	require.Equal(t, 1, contract.CatalogAdmissionFrame)
	require.Equal(t, 1, contract.SignalsFrameMajor)
	require.Equal(t, 0, contract.SignalsFrameMinor)

	// The types are what the peers' generated messages take.
	for _, wire := range []any{
		contract.ResourceWire, contract.HostConnectionsWire, contract.HostGraphWire,
		contract.ExecSessionWire, contract.LogsSessionWire, contract.MetricSessionWire, contract.CredentialWire,
		contract.ActivityWire,
	} {
		require.IsType(t, uint32(0), wire)
	}
}

func ids(surfaces []contract.Surface) []string {
	out := make([]string, 0, len(surfaces))
	for _, s := range surfaces {
		out = append(out, s.ID)
	}
	return out
}

// The ids of the table, in table order. A surface added, removed or moved to another major is an edit here.
func TestSurfaceIDs(t *testing.T) {
	require.Equal(t, []string{
		"sdk/handshake@1", "sdk/rpcmeta@2", "sdk/plugin-info@1", "sdk/resource@5",
		"sdk/hostconnections@2", "sdk/exec-session@2", "sdk/logs-session@2", "sdk/metric-session@2",
		"sdk/networker-session@2", "sdk/metric-finite@2", "sdk/credential@1", "sdk/activity@1",
		"sdk/diagnostics@2", "sdk/catalog-admission@1", "sdk/graph-queries@1", "sdk/signals@1", "sdk/link@2",
		"sdk/theme@3", "sdk/capabilities@1", "sdk/manifest@1", "sdk/logs@1", "sdk/logs@2", "sdk/settings@1",
	}, ids(contract.Surfaces()))
}

// The table is well formed: its ids follow the index schema's pattern and are unique, its kinds and directions are the
// schema's words, and a name has one major, except sdk/logs, which holds both logs services until the capability log
// is removed.
func TestSurfaceTableIsWellFormed(t *testing.T) {
	schema := indexSchema(t)
	pattern := regexp.MustCompile(schema.Defs.SurfaceID.Pattern)
	seen := map[string]bool{}
	majors := map[string][]string{}
	for _, s := range contract.Surfaces() {
		require.Regexp(t, pattern, s.ID)
		require.False(t, seen[s.ID], s.ID)
		seen[s.ID] = true
		name, major, _ := strings.Cut(s.ID, "@")
		majors[name] = append(majors[name], major)

		require.NotEmpty(t, s.Native, s.ID)
		require.NotEmpty(t, s.Kind, s.ID)
		require.Len(t, slices.Compact(slices.Sorted(slices.Values(s.Kind))), len(s.Kind), "a kind twice: "+s.ID)
		for _, kind := range s.Kind {
			require.Contains(t, schema.Defs.Surface.Properties.Kind.Items.Enum, kind, s.ID)
		}
		require.Contains(t, schema.Defs.Surface.Properties.Direction.Enum, s.Direction, s.ID)
	}
	for name, list := range majors {
		if name == "sdk/logs" {
			require.Equal(t, []string{"1", "2"}, list)
			continue
		}
		require.Len(t, list, 1, "one major per surface: "+name)
	}
}

// indexSchemaDocument is the part of schema/contract/index/v1.json that the table must agree with.
type indexSchemaDocument struct {
	Defs struct {
		SurfaceID struct {
			Pattern string `json:"pattern"`
		} `json:"surfaceId"`
		Surface struct {
			Properties struct {
				Kind struct {
					Items struct {
						Enum []string `json:"enum"`
					} `json:"items"`
				} `json:"kind"`
				Direction struct {
					Enum []string `json:"enum"`
				} `json:"direction"`
			} `json:"properties"`
		} `json:"surface"`
	} `json:"$defs"`
}

func indexSchema(t *testing.T) indexSchemaDocument {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(moduleRoot(t), "schema", "contract", "index", "v1.json"))
	require.NoError(t, err)
	var document indexSchemaDocument
	require.NoError(t, json.Unmarshal(data, &document))
	return document
}

// The table is held by the code that carries a number, in both directions. A constant of surfaces.go that no package
// reads is a number nothing puts on a wire: either its package is gone, and the row goes with it, or it is a surface
// the code states otherwise and is named below.
//
//nolint:gochecknoglobals // One table, one row per constant.
var (
	// held is a constant that its code mirrors, because the file that declares it is not edited with the table.
	held = map[string]string{
		"HandshakeProtocol": "sdk.CurrentProtocolVersion, in pkg/sdk/plugin.go",
		"DiagnosticsSchema": "diagnostics.SchemaVersion, in pkg/diagnostics",
	}
	// stated is a surface whose major the table writes first: no package declares or reads a number for it.
	stated = map[string]string{
		"PluginInfoMajor":   "the GetInfo answer has no version field of its own",
		"LinkMajor":         "pkg/link states its surface in its package comment",
		"ThemeMajor":        "pkg/theme reads its contract from vocabulary.json",
		"CapabilitiesMajor": "pkg/types/capability is a list of names",
		"ManifestMajor":     "schema/plugin/v1.json is a file name",
		"LogsV1Major":       "the first log service has no version constant",
		"LogsV2Major":       "the second log service has no version constant",
		"SettingsMajor":     "the settings service has no version constant",
	}
)

func TestEveryConstantOfTheTableHasAReader(t *testing.T) {
	declared := tableConstants(t)
	require.NotEmpty(t, declared)
	read := readConstants(t)
	for _, name := range declared {
		_, isHeld := held[name]
		_, isStated := stated[name]
		if isHeld || isStated {
			require.NotContains(t, read, name, "%s is read; remove it from the held or stated list", name)
			continue
		}
		require.Contains(t, read, name, "no package reads contract.%s: delete its row with the code that went", name)
	}
	for name := range held {
		require.Contains(t, declared, name)
	}
	for name := range stated {
		require.Contains(t, declared, name)
	}
}

// tableConstants is the constants of surfaces.go that are versions: every one of its first two const blocks.
func tableConstants(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "surfaces.go", nil, parser.SkipObjectResolution)
	require.NoError(t, err)
	var names []string
	blocks := 0
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST || blocks >= 2 {
			continue
		}
		blocks++
		for _, spec := range gen.Specs {
			if value, isValue := spec.(*ast.ValueSpec); isValue {
				for _, name := range value.Names {
					names = append(names, name.Name)
				}
			}
		}
	}
	return names
}

// readConstants is the set of names X where a non-test file outside pkg/contract reads contract.X. The guide's
// generator, internal/docsgen, reads every row to print it and is not a reader of a wire.
func readConstants(t *testing.T) map[string]bool {
	t.Helper()
	read := map[string]bool{}
	for _, source := range sourceFiles(t, true) {
		if strings.HasPrefix(source.path, "internal/docsgen/") {
			continue
		}
		local := contractName(source.file)
		if local == "" {
			continue
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok {
				if pkg, isIdent := selector.X.(*ast.Ident); isIdent && pkg.Name == local {
					read[selector.Sel.Name] = true
				}
			}
			return true
		})
	}
	return read
}

// contractName is the name that a file gives the contract package, or empty when it does not import it.
func contractName(file *ast.File) string {
	for _, spec := range file.Imports {
		if path, _ := strconv.Unquote(spec.Path.Value); path == contractImport {
			if spec.Name != nil {
				return spec.Name.Name
			}
			return "contract"
		}
	}
	return ""
}

// What the code says and the table says is one number. A mirrored constant, and a surface that the code states in its
// own way, are read against their row.
func TestMirroredConstantsAgree(t *testing.T) {
	require.Equal(t, contract.HandshakeProtocol, sdk.CurrentProtocolVersion)
	require.Equal(t, contract.DiagnosticsSchema, diagnostics.SchemaVersion)

	_, themeContract := theme.CurrentFormat()
	require.Equal(t, contract.ThemeMajor, themeContract)

	linkDoc, err := os.ReadFile(filepath.Join(moduleRoot(t), "pkg", "link", "doc.go"))
	require.NoError(t, err)
	require.Contains(t, string(linkDoc), "// # Surface sdk/link@"+strconv.Itoa(contract.LinkMajor)+"\n")

	var manifestSchema struct {
		ID string `json:"$id"`
	}
	data, err := os.ReadFile(filepath.Join(moduleRoot(t), "schema", "plugin", "v1.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &manifestSchema))
	manifestFile := "/v" + strconv.Itoa(contract.ManifestMajor) + ".json"
	require.True(t, strings.HasSuffix(manifestSchema.ID, manifestFile), manifestSchema.ID)
}

// The package is a leaf: it imports the standard library and nothing else, so every package can read the table.
func TestContractImportsOnlyTheStandardLibrary(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	cmd.Env = append(cmd.Environ(), "GOWORK=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, stderr.String())
	require.Equal(t, []string{contractImport}, strings.Fields(string(out)))
}
