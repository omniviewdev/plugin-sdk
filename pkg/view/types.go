// Package view reads and checks view files: the Overview of one type of object, written as data.
//
// A view file is YAML, or JSON, which is a form of YAML:
//
//	format: omniview.view/v1
//	kind: detail
//	type: example:apps.example.com/pools
//	sections:
//	  - id: limits
//	    kind: meters
//	    title: Limits
//	    meters:
//	      - {id: cpu, label: CPU, value: /status/resources/cpu, of: /spec/limits/cpu, unit: cores}
//
// The file is not trusted. It holds pictures, names and values: no member holds a sentence, a function, an expression,
// a URL or HTML. Paths are RFC 6901 pointers of plain keys into the body of the object, and the paths of a table's
// columns are pointers from each of its items.
//
// [Decode] reads one file and [Check] the files of one plugin. [Resolve] asks a catalog whether the type of a view is
// there, and [Object] says what a sample object has at the paths of a view. An [Issue] names the line and the place in
// the file and holds nothing that the file chose but, for a wrong role, a bare word of at most 16 letters, so it may be
// written to a log.
package view

import (
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

const (
	// Format is the one format of a view file that this package reads.
	Format = "omniview.view/v1"
	// KindDetail is the Overview of one object, the one kind of view of this format.
	KindDetail = "detail"
)

// The limits of the view files of a plugin.
const (
	// MaxFileBytes is the most bytes of one view file.
	MaxFileBytes = 64 << 10
	// MaxSetBytes is the most bytes of all the view files of a plugin.
	MaxSetBytes = 256 << 10
	// MaxViews is the most view files of a plugin.
	MaxViews = config.MaxViewFiles
	// MaxSections is the most sections of a view.
	MaxSections = 16
	// MaxRows is the most rows of a facts section and the most items of a meters section.
	MaxRows = 32
	// MaxColumns is the most columns of a table.
	MaxColumns = 8
	// MaxRepresentations is the most representations that a view names.
	MaxRepresentations = 16
	// MaxTitleUnits is the most UTF-16 code units of a title or a label.
	MaxTitleUnits = 24
	// MaxTitleWords is the most words of a title or a label.
	MaxTitleWords = 3
	// MaxIDBytes is the most bytes of the id of a section, a row, an item or a column.
	MaxIDBytes = resourcev2.MaxColumnIDBytes
	// MaxTypeBytes is the most bytes of a type and of a representation.
	MaxTypeBytes = 256
	// MaxIssues is the most issues that one check returns besides the last one, which counts the rest.
	MaxIssues = 64
)

// SectionKind is what a section of a view draws.
type SectionKind string

// The kinds of sections. Identity, conditions and fields are the host's own: a view only places them. A view cannot
// leave out the conditions: a host adds them where a file does not place them.
const (
	SectionFacts      SectionKind = "facts"
	SectionMeters     SectionKind = "meters"
	SectionTable      SectionKind = "table"
	SectionTags       SectionKind = "tags"
	SectionIdentity   SectionKind = "identity"
	SectionConditions SectionKind = "conditions"
	SectionFields     SectionKind = "fields"
)

// CellKind is how a value is drawn: the cell kinds of a type's presentation, and two of a view.
type CellKind string

// The cells of a view. A row or a column with no cell has none: any plain value there, a text, a number or a boolean,
// is drawn as it stands. A cell that is stated draws its own form only.
const (
	CellText     = CellKind(resourcev2.CellKindText)
	CellNumber   = CellKind(resourcev2.CellKindNumber)
	CellBool     = CellKind(resourcev2.CellKindBool)
	CellAge      = CellKind(resourcev2.CellKindAge)
	CellTime     = CellKind(resourcev2.CellKindTime)
	CellDuration = CellKind("duration")
	CellStatus   = CellKind(resourcev2.CellKindStatus)
	CellQuantity = CellKind("quantity")
	CellTags     = CellKind("tags")
)

// sectionKinds, cellKinds and statusRoles are the closed lists of the format, in the order that messages and the schema
// give them.
func sectionKinds() []SectionKind {
	return []SectionKind{
		SectionFacts, SectionMeters, SectionTable, SectionTags, SectionIdentity, SectionConditions, SectionFields,
	}
}

func cellKinds() []CellKind {
	return []CellKind{
		CellText, CellNumber, CellBool, CellAge, CellTime, CellDuration, CellStatus, CellQuantity, CellTags,
	}
}

func statusRoles() []string {
	return []string{
		resourcev2.StatusRoleHealthy, resourcev2.StatusRoleRunning, resourcev2.StatusRoleProgress,
		resourcev2.StatusRoleAttention, resourcev2.StatusRoleError, resourcev2.StatusRoleStopped,
		resourcev2.StatusRoleInfo,
	}
}

// The names of the members of a view file.
const (
	memberFormat          = "format"
	memberKind            = "kind"
	memberProvider        = "provider"
	memberType            = "type"
	memberRepresentations = "representations"
	memberSections        = "sections"
	memberID              = "id"
	memberTitle           = "title"
	memberRows            = "rows"
	memberMeters          = "meters"
	memberItems           = "items"
	memberColumns         = "columns"
	memberLabel           = "label"
	memberValue           = "value"
	memberCell            = "cell"
	memberUnit            = "unit"
	memberRoles           = "roles"
	memberOf              = "of"
	// memberName and memberKey are what a pair of a sample object names itself by.
	memberName = "name"
	memberKey  = "key"
)

// The members of each object of a view file. The reader and the schema take them from here.
func viewMembers() []string {
	return []string{memberFormat, memberKind, memberProvider, memberType, memberRepresentations, memberSections}
}

func sectionMembers(kind SectionKind) []string {
	switch kind {
	case SectionFacts:
		return []string{memberID, memberKind, memberTitle, memberRows}
	case SectionMeters:
		return []string{memberID, memberKind, memberTitle, memberMeters}
	case SectionTags:
		return []string{memberID, memberKind, memberTitle, memberItems}
	case SectionTable:
		return []string{memberID, memberKind, memberTitle, memberItems, memberColumns}
	case SectionIdentity, SectionConditions, SectionFields:
		return []string{memberID, memberKind}
	}
	// A section whose kind is not known may have any member of any section.
	return []string{memberID, memberKind, memberTitle, memberRows, memberMeters, memberItems, memberColumns}
}

func rowMembers() []string {
	return []string{memberID, memberLabel, memberValue, memberCell, memberUnit, memberRoles}
}

func columnMembers() []string {
	return []string{memberID, memberTitle, memberValue, memberCell, memberUnit, memberRoles}
}

func meterMembers() []string {
	return []string{memberID, memberLabel, memberValue, memberOf, memberUnit}
}

// Path is an RFC 6901 pointer of plain keys, such as /spec/limits/cpu: it names one member of a body, through objects
// only. It has no "-" and no wildcard, and no name of a member that every object inherits. A key may be made of digits,
// as in /status/ports/8080: it is a key of an object, and a reader that finds a list there refuses it as an index.
type Path string

// Keys returns the keys of the path, from the root. It is nil for the empty path.
func (p Path) Keys() resourcev2.FieldPath {
	rest, ok := strings.CutPrefix(string(p), "/")
	if !ok {
		return nil
	}
	keys := resourcev2.FieldPath(strings.Split(rest, "/"))
	for i, key := range keys {
		if strings.IndexByte(key, '~') >= 0 {
			keys[i] = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
		}
	}
	return keys
}

// View is the content of one view file.
type View struct {
	Format string `json:"format"`
	Kind   string `json:"kind"`
	// Provider is the plugin that owns the type. It is empty for the plugin's own types.
	Provider string `json:"provider,omitempty"`
	// Type is one exact resource type.
	Type string `json:"type"`
	// Representations are the ids of the representations that the view fits. None means any.
	Representations []string  `json:"representations,omitempty"`
	Sections        []Section `json:"sections"`
}

// Section is one section of a view. Which members it has follows from its kind.
type Section struct {
	ID    string      `json:"id"`
	Kind  SectionKind `json:"kind"`
	Title string      `json:"title,omitempty"`
	// Rows are the rows of a facts section.
	Rows []Row `json:"rows,omitempty"`
	// Meters are the amounts of a meters section.
	Meters []Meter `json:"meters,omitempty"`
	// Items is the path of the list of a table section, and of the list or the object of a tags section.
	Items Path `json:"items,omitempty"`
	// Columns are the columns of a table section.
	Columns []Column `json:"columns,omitempty"`
	// skipped is the number of sections of the file before this one that were left out, so that a place in the file is
	// still said right.
	skipped int
}

// Row is a label over one value.
type Row struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value Path   `json:"value"`
	// Cell is empty where the file states none.
	Cell CellKind `json:"cell,omitempty"`
	// Unit is the unit of a number, a quantity or a duration cell, and empty for any other.
	Unit unit.ID `json:"unit,omitempty"`
	// Roles maps a status word to a role, for a status cell.
	Roles map[string]string `json:"roles,omitempty"`
}

// Column is one column of a table. Its value is a path from each item of the table.
type Column struct {
	ID    string            `json:"id"`
	Title string            `json:"title"`
	Value Path              `json:"value"`
	Cell  CellKind          `json:"cell,omitempty"`
	Unit  unit.ID           `json:"unit,omitempty"`
	Roles map[string]string `json:"roles,omitempty"`
}

// Meter is an amount, and what it is an amount of.
type Meter struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value Path   `json:"value"`
	// Of is the path of the bound of the amount. Without it the amount is drawn alone, never as a bar.
	Of   Path    `json:"of,omitempty"`
	Unit unit.ID `json:"unit,omitempty"`
}
