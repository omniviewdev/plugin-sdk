package resourcev2_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Every exported Feature constant of features.go is in the one list of known traits, and every trait of the list is
// accepted by ValidateFeatures. A trait declared and left out of the list would be refused as unknown on the wire and
// would be missing from the contract index.
func TestKnownFeaturesAreTheDeclaredFeatures(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "features.go", nil, parser.SkipObjectResolution)
	require.NoError(t, err)
	var declared []resourcev2.Feature
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value, isValue := spec.(*ast.ValueSpec)
			if !isValue || len(value.Names) != 1 || !value.Names[0].IsExported() || len(value.Values) != 1 {
				continue
			}
			if kind, isIdent := value.Type.(*ast.Ident); !isIdent || kind.Name != "Feature" {
				continue
			}
			literal, isLiteral := value.Values[0].(*ast.BasicLit)
			require.True(t, isLiteral, value.Names[0].Name)
			name, unquoteErr := strconv.Unquote(literal.Value)
			require.NoError(t, unquoteErr)
			declared = append(declared, resourcev2.Feature(name))
		}
	}
	known := resourcev2.KnownFeatures()
	require.NotEmpty(t, declared)
	require.ElementsMatch(t, declared, known)
	require.Len(t, slices.Compact(slices.Sorted(slices.Values(known))), len(known), "a trait is listed twice")
	for _, trait := range known {
		require.NoError(t, resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: []resourcev2.Feature{trait}}), trait)
	}
	require.Error(t, resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: []resourcev2.Feature{"notATrait"}}))
}

// A caller that edits the list it got does not edit the SDK's.
func TestKnownFeaturesReturnsACopy(t *testing.T) {
	first := resourcev2.KnownFeatures()
	first[0] = "changed"
	require.NotEqual(t, resourcev2.Feature("changed"), resourcev2.KnownFeatures()[0])
}
