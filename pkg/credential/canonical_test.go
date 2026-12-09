package credential //nolint:testpackage // Compares the exported table with the private schema it shares a source with.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

// constantStrings returns the string constants of a Go source file whose names start with prefix, by name. A
// constant added later is found here without anyone listing it.
func constantStrings(t *testing.T, path, prefix string) map[string]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	require.NoError(t, err)
	out := make(map[string]string)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value, isValue := spec.(*ast.ValueSpec)
			if !isValue {
				continue
			}
			for i, name := range value.Names {
				if !strings.HasPrefix(name.Name, prefix) || i >= len(value.Values) {
					continue
				}
				if lit, isLit := value.Values[i].(*ast.BasicLit); isLit && lit.Kind == token.STRING {
					unquoted, unquoteErr := strconv.Unquote(lit.Value)
					require.NoError(t, unquoteErr)
					out[name.Name] = unquoted
				}
			}
		}
	}
	return out
}

// registeredFormats is the format vocabulary, by the Format constants of presentation.go.
func registeredFormats(t *testing.T) []string {
	t.Helper()
	constants := constantStrings(t, "presentation.go", "Format")
	require.NotEmpty(t, constants)
	return slices.Sorted(maps.Values(constants))
}

// registeredCategories is the closed list of categories, by the constants the wire contract holds.
func registeredCategories(t *testing.T) []string {
	t.Helper()
	constants := constantStrings(t, "../../internal/credentialwire/contract.go", "Category")
	require.Len(t, constants, 9)
	return slices.Sorted(maps.Values(constants))
}

func TestCanonicalTypesAreTheCanonicalSchemas(t *testing.T) {
	got := CanonicalTypes()
	ids := make([]string, len(got))
	for i, d := range got {
		ids[i] = d.ID
	}
	require.Equal(t, []string{
		TypeBearer, TypeBasic, TypeX509, TypeSSHKey, TypeSSHCert, TypeOAuthTokenSet, TypeOpaque, TypeAWSCredentials,
	}, ids)
	for _, d := range got {
		require.True(t, cw.ValidTypeID(d.ID), "%s is a reference", d.ID)
		require.False(t, cw.ValidDeclaredTypeID(d.ID), "%s cannot be declared by a plugin", d.ID)
		require.Empty(t, d.Extends, d.ID)
		require.False(t, d.Imports || d.Describes, d.ID)

		// One source: the schema the SDK checks material against is the table a host is given.
		fields, ok := canonicalFields(d.ID)
		require.True(t, ok)
		require.Equal(t, fields, d.Fields, d.ID)
	}
}

// Every canonical type and field can be shown to a person without a host inventing a word: a title, a description,
// a category and an icon for the type and a label for each field, all of which pass the checks a plugin's own
// declarations pass, and a format of the registered vocabulary.
func TestCanonicalTypesAreComplete(t *testing.T) {
	formats := registeredFormats(t)
	owner := make(map[string]string)
	for _, d := range CanonicalTypes() {
		require.NotEmpty(t, d.Title, d.ID)
		require.NotEmpty(t, d.Description, d.ID)
		require.NotEmpty(t, d.Category, d.ID)
		require.NotEmpty(t, d.Icon, d.ID)
		require.NoError(t, checkHeading(d.Title, d.Description, d.Category, d.Icon), d.ID)
		require.NotContains(t, owner, d.Title, "%s and another type share a title", d.ID)
		owner[d.Title] = d.ID

		require.NotEmpty(t, d.Fields, d.ID)
		labels := make(map[string]bool)
		for _, f := range d.Fields {
			where := d.ID + " " + f.Name
			require.NotEmpty(t, f.Label, "%s has no label", where)
			require.NoError(t, checkFieldMembers(f, true), where)
			require.Contains(t, formats, f.Format, "%s names a format outside the vocabulary", where)
			require.False(t, labels[f.Label], "%s repeats a label of its type", where)
			labels[f.Label] = true
		}
	}
}

// The titles are what a person reads in a list of credentials, so they are the identity of the release.
func TestCanonicalTitles(t *testing.T) {
	want := map[string]string{
		TypeBearer: "Bearer token", TypeBasic: "Username and password", TypeX509: "X.509 certificate",
		TypeSSHKey: "SSH key", TypeSSHCert: "SSH certificate", TypeOAuthTokenSet: "OAuth tokens",
		TypeOpaque: "Opaque value", TypeAWSCredentials: "AWS credentials",
	}
	for _, d := range CanonicalTypes() {
		require.Equal(t, want[d.ID], d.Title, d.ID)
		if d.ID == TypeAWSCredentials {
			require.Equal(t, "Access key ID", d.Fields[0].Label)
			require.Equal(t, fieldAccessKeyID, d.Fields[0].Name)
		}
	}
}

// What a host holds of the canonical table is its own: changing the result changes nothing the SDK checks
// material against, nor what the next caller is given.
func TestCanonicalTypesReturnACopy(t *testing.T) {
	want := CanonicalTypes()
	got := CanonicalTypes()
	for i := range got {
		got[i].Title, got[i].Icon = "changed", "changed"
		got[i].Groups = append(got[i].Groups, FieldGroup{Name: "added", Title: "Added"})
		got[i].Fields[0].Label = "changed"
		got[i].Fields[0].Required = !got[i].Fields[0].Required
		got[i].Fields[0].Choices = append(got[i].Fields[0].Choices, Choice{Value: "added", Label: "Added"})
		got[i].Fields = append(got[i].Fields, Field{Name: "added"})
	}
	require.Equal(t, want, CanonicalTypes())
	fields, ok := canonicalFields(TypeBearer)
	require.True(t, ok)
	require.Equal(t, want[0].Fields, fields)
}

// The documentation is the vocabulary a plugin author reads: every format, every category and every canonical
// type of the code is in it.
func TestTheDocumentationListsTheVocabulary(t *testing.T) {
	raw, err := os.ReadFile("../../docs/credentials-proposal.md")
	require.NoError(t, err)
	doc := string(raw)
	for _, id := range registeredFormats(t) {
		require.Contains(t, doc, "| `"+id+"` |", "format %s is not documented", id)
	}
	for _, id := range registeredCategories(t) {
		require.Contains(t, doc, "| `"+id+"` |", "category %s is not documented", id)
	}
	for _, d := range CanonicalTypes() {
		row := "| `" + d.ID + "` | " + d.Title + " | `" + d.Category + "` | `" + d.Icon + "` |"
		require.Contains(t, doc, row, "canonical type %s is not documented as it is declared", d.ID)
	}
}
