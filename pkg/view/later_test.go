package view_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/view"
)

const later = "format: omniview.view/v1\nkind: detail\ntype: example:apps.example.com/pools\n"

const known = "  - {id: kept, kind: tags, title: Labels, items: /metadata/labels}\n"

// A file of a later version costs the sections that this one cannot read, and no more.
func TestAWordOfALaterVersionCostsItsSectionAlone(t *testing.T) {
	for name, section := range map[string]string{
		"a kind":              "  - {id: a, kind: sparkline, title: Load, series: /status/load}\n",
		"a member":            "  - {id: a, kind: tags, title: Zones, items: /spec/zones, sort: up}\n",
		"a member of a row":   "  - {id: a, kind: facts, title: Spec, rows: [{id: r, label: A, value: /a, when: x}]}\n",
		"a cell, and no unit": "  - {id: a, kind: facts, title: Spec, rows: [{id: r, label: A, value: /a, cell: graph}]}\n",
		"a unit":              "  - {id: a, kind: meters, title: Use, meters: [{id: m, label: A, value: /a, unit: watts}]}\n",
		"fields":              "  - {id: a, kind: fields, show: all}\n",
	} {
		t.Run(name, func(t *testing.T) {
			read, issues := view.Decode([]byte(later + "sections:\n" + section + known))
			require.NotEmpty(t, issues)
			for _, issue := range issues {
				assert.True(t, issue.LeftOut, issue.String())
			}
			require.Len(t, read.Sections, 1)
			assert.Equal(t, "kept", read.Sections[0].ID)

			// A place in the file is said by the position in the file, not among what is drawn.
			object, err := view.ParseObject([]byte("metadata: {labels: {a: b}}"))
			require.NoError(t, err)
			readings := object.Read(read)
			require.Len(t, readings, 1)
			assert.Equal(t, "/sections/1/items", readings[0].Path)

			file := view.File{Name: "a.yaml", Data: []byte(later + "sections:\n" + section + known)}
			results, _ := view.Check("", []view.File{file})
			assert.False(t, results[0].OK)
			assert.True(t, results[0].Drawn)
		})
	}
}

// What could change what is shown of the whole object is not left out: the file is not drawn.
func TestWhatMayMeanMoreThanOneSectionRefusesTheFile(t *testing.T) {
	for name, file := range map[string]string{
		"a member of the view": later + "when: x\nsections:\n" + known,
		"the conditions":       later + "sections:\n  - {id: c, kind: conditions, only: [Ready]}\n" + known,
		"the identity":         later + "sections:\n  - {id: i, kind: identity, hide: true}\n" + known,
		"no section left":      later + "sections:\n  - {id: a, kind: sparkline}\n",
		"a fault beside a word": later + "sections:\n  - {id: a, kind: sparkline}\n" +
			"  - {id: b, kind: tags, title: B}\n" + known,
	} {
		t.Run(name, func(t *testing.T) {
			results, issues := view.Check("", []view.File{{Name: "a.yaml", Data: []byte(file)}})
			require.NotEmpty(t, issues)
			assert.False(t, results[0].Drawn)
		})
	}
}

// More unknown words than the list of issues holds cost their section as few do, and the line that counts them too.
func TestMoreUnknownWordsThanAreListedCostTheirSection(t *testing.T) {
	var many strings.Builder
	for i := range view.MaxIssues + 1 {
		fmt.Fprintf(&many, ", later%d: x", i)
	}
	file := later + "sections:\n  - {id: a, kind: tags, title: A, items: /a" + many.String() + "}\n" + known

	read, issues := view.Decode([]byte(file))
	require.Len(t, issues, view.MaxIssues+1)
	assert.True(t, issues[view.MaxIssues].LeftOut)
	require.Len(t, read.Sections, 1)

	results, issues := view.Check("", []view.File{{Name: "a.yaml", Data: []byte(file + "  - {id: b, kind: tags}\n")}})
	assert.False(t, results[0].Drawn)
	assert.False(t, issues[len(issues)-1].LeftOut)
}
