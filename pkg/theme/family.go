// Package theme validates declarative Omniview theme packs and plugin role declarations.
package theme

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	_ "embed"
)

const (
	// MaxFileSize is the maximum size in bytes of one complete family file.
	MaxFileSize          = 256 << 10
	maxVariants          = 8
	maxIDSize            = 256 // Appearance's persisted theme ID limit.
	maxNameLength        = 80
	maxDescriptionLength = 500
	maxAuthorNameLength  = 120
	maxPaletteEntries    = 256
	maxFamilyEntries     = 2048
	maxInheritanceDepth  = 3

	darkScheme  = "dark"
	lightScheme = "light"
)

var (
	slug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	hex  = regexp.MustCompile(`^#[0-9a-fA-F]{6}([0-9a-fA-F]{2})?$`)
)

// CurrentFormat returns the schema and color contract for a new family file.
func CurrentFormat() (string, int) {
	return vocabulary.schema, vocabulary.current
}

// ValidID reports whether id can identify a family or variant.
func ValidID(id string) bool { return slug.MatchString(id) }

// Family is a validated family. Variants are in the file's declaration order.
type Family struct {
	ID       string
	Variants []Variant
}

// DecodeFamily reads one family file for owner, enforcing the byte limit even
// for unbounded readers. The SDK does not compute built-in palettes or contrast.
func DecodeFamily(owner string, reader io.Reader) (Family, error) {
	data, err := io.ReadAll(io.LimitReader(reader, MaxFileSize+1))
	if err != nil {
		return Family{}, err
	}
	return ParseFamily(owner, data)
}

// ParseFamily validates one already buffered family file for a nonempty UTF-8 plugin ID.
// It leaves data unchanged; callers may retain the author document for compilation.
func ParseFamily(owner string, data []byte) (Family, error) {
	return parseFamily(owner, false, data)
}

// ParseUserFamily admits the file format for user-owned families, with an
// optional installed plugin variant as an external base.
func ParseUserFamily(data []byte) (Family, error) {
	return parseFamily("", true, data)
}

// ValidUserFamilyID guarantees that a slug also works as a filename on Windows.
func ValidUserFamilyID(id string) bool {
	if !slug.MatchString(id) {
		return false
	}
	switch id {
	case "con", "prn", "aux", "nul":
		return false
	}
	if len(id) != 4 || id[3] < '0' || id[3] > '9' {
		return true
	}
	return !strings.HasPrefix(id, "com") && !strings.HasPrefix(id, "lpt")
}

func parseFamily(owner string, user bool, data []byte) (Family, error) {
	if !user && (owner == "" || !utf8.ValidString(owner)) {
		return Family{}, errors.New("theme owner must be a nonempty, valid UTF-8 plugin ID")
	}
	if len(data) > MaxFileSize {
		return Family{}, fmt.Errorf("theme family exceeds %d bytes", MaxFileSize)
	}
	// The schema URL is optional but must be exact when supplied.
	var family familyDocument
	family.SchemaURL = vocabulary.schemaURL
	if err := json.Unmarshal(data, &family, json.RejectUnknownMembers(true)); err != nil {
		return Family{}, err
	}
	variants, err := family.resolve(owner, user)
	if err != nil {
		return Family{}, err
	}
	return Family{ID: family.ID, Variants: variants}, nil
}

// Variant contains only data the host can hand to a window. Colors are role
// overrides on Base, not CSS. Plugin color keys use owner.role.
type Variant struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Scheme        string            `json:"scheme"`
	Base          string            `json:"base"`
	Colors        map[string]string `json:"colors"`
	SyntaxStyle   map[string]string `json:"syntaxStyle,omitempty"`
	Shape         string            `json:"shape,omitempty"`
	Material      string            `json:"material,omitempty"`
	Contrast      string            `json:"contrast,omitempty"`
	NoBuiltinBase bool              `json:"-"`
	ThemeParent   string            `json:"-"`
}

// optional distinguishes omitted members from explicit nulls and zero values.
type optional[T any] struct {
	value   T
	present bool
}

func (v *optional[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() == 'n' {
		return errors.New("must not be null")
	}
	v.present = true
	return json.UnmarshalDecode(dec, &v.value, json.RejectUnknownMembers(true))
}

type familyDocument struct {
	SchemaURL   string                   `json:"$schema"`
	Schema      string                   `json:"schema"`
	Contract    int                      `json:"contract"`
	ID          string                   `json:"id"`
	Name        string                   `json:"name"`
	Description optional[string]         `json:"description"`
	Author      optional[authorDocument] `json:"author"`
	Palette     paletteDocument          `json:"palette"`
	Variants    []variantDocument        `json:"variants"`
}

type authorDocument struct {
	Name string           `json:"name"`
	URL  optional[string] `json:"url"`
}

type paletteDocument map[string]string

func (p *paletteDocument) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() != '{' {
		return errors.New("palette must be an object")
	}
	return json.UnmarshalDecode(dec, (*map[string]string)(p))
}

type variantDocument struct {
	ID           string                      `json:"id"`
	Name         string                      `json:"name"`
	Scheme       string                      `json:"scheme"`
	Extends      optional[string]            `json:"extends"`
	Colors       optional[map[string]string] `json:"colors"`
	PluginColors pluginColorsDocument        `json:"pluginColors"`
	SyntaxStyle  optional[map[string]string] `json:"syntaxStyle"`
	Presets      optional[presetsDocument]   `json:"presets"`
	Material     optional[string]            `json:"material"`
	Contrast     optional[string]            `json:"contrast"`
}

type presetsDocument struct {
	Shape optional[string] `json:"shape"`
}

type pluginColorsDocument map[string]map[string]string

func (p *pluginColorsDocument) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() != '{' {
		return errors.New("pluginColors must be an object")
	}
	return json.UnmarshalDecode(dec, (*map[string]map[string]string)(p))
}

func validName(name string) bool {
	return strings.TrimSpace(name) != "" && utf8.RuneCountInString(name) <= maxNameLength
}

func (family *familyDocument) resolve(owner string, user bool) ([]Variant, error) {
	if err := family.validate(user); err != nil {
		return nil, err
	}
	index := make(map[string]int, len(family.Variants))
	if err := family.indexVariants(index); err != nil {
		return nil, err
	}

	prefix := "user:" + family.ID + "/"
	if !user {
		prefix = "plugin:" + encodeThemeOwner(owner) + "/" + family.ID + "/"
	}
	// Fill slots in declaration order, even if a later variant is needed first.
	resolver := familyResolver{
		family: family, prefix: prefix, user: user, index: index,
		resolved: make([]Variant, len(family.Variants)), depths: [maxVariants]int{},
	}
	for i := range family.Variants {
		if err := resolver.resolve(i); err != nil {
			return nil, err
		}
	}
	return resolver.resolved, nil
}

func (family *familyDocument) validate(user bool) error {
	if family.Schema == vocabulary.schema && family.Contract > vocabulary.current {
		return fmt.Errorf("contract_unsupported: theme contract %d needs a newer Omniview", family.Contract)
	}
	if family.Schema != vocabulary.schema || family.Contract != vocabulary.current {
		return fmt.Errorf("theme family must use schema %s and contract %d", vocabulary.schema, vocabulary.current)
	}
	if family.SchemaURL != vocabulary.schemaURL {
		return fmt.Errorf("$schema must be %q", vocabulary.schemaURL)
	}
	if !slug.MatchString(family.ID) || (user && !ValidUserFamilyID(family.ID)) || !validName(family.Name) {
		return errors.New("invalid theme family ID or name")
	}
	if utf8.RuneCountInString(family.Description.value) > maxDescriptionLength {
		return fmt.Errorf("description must be no longer than %d characters", maxDescriptionLength)
	}
	if family.Author.present {
		if err := family.Author.value.validate(); err != nil {
			return err
		}
	}
	if len(family.Variants) == 0 || len(family.Variants) > maxVariants {
		return fmt.Errorf("theme family must contain 1 to %d variants", maxVariants)
	}
	return family.Palette.validate()
}

func (author authorDocument) validate() error {
	if strings.TrimSpace(author.Name) == "" || utf8.RuneCountInString(author.Name) > maxAuthorNameLength {
		return fmt.Errorf("author.name must be nonblank and no longer than %d characters", maxAuthorNameLength)
	}
	if author.URL.present {
		target, err := url.Parse(author.URL.value)
		if err != nil || target.Hostname() == "" || !vocabulary.authorURL.MatchString(author.URL.value) {
			return errors.New("author.url must be an absolute HTTPS URL")
		}
	}
	return nil
}

func (p paletteDocument) validate() error {
	if len(p) > maxPaletteEntries {
		return fmt.Errorf("palette must contain no more than %d entries", maxPaletteEntries)
	}
	return firstEntryError(p, func(key, value string) error {
		if !slug.MatchString(key) {
			return fmt.Errorf("invalid palette key %q", key)
		}
		if !hex.MatchString(value) {
			return fmt.Errorf("palette key %q requires a 6- or 8-digit hex literal", key)
		}
		return nil
	})
}

func (family *familyDocument) indexVariants(index map[string]int) error {
	entries := len(family.Palette)
	for i := range family.Variants {
		raw := &family.Variants[i]
		if _, exists := index[raw.ID]; exists {
			return fmt.Errorf("duplicate theme variant ID %q", raw.ID)
		}
		index[raw.ID] = i
		entries += len(raw.Colors.value)
		for _, roles := range raw.PluginColors {
			entries += len(roles)
		}
	}
	if entries > maxFamilyEntries {
		return fmt.Errorf("theme family must declare no more than %d palette and color entries", maxFamilyEntries)
	}
	return nil
}

type familyResolver struct {
	family   *familyDocument
	prefix   string
	user     bool
	index    map[string]int
	resolved []Variant
	depths   [maxVariants]int // Completed values are 1 + edge count, including any external base edge.
}

func (r *familyResolver) resolve(i int) error {
	raw := &r.family.Variants[i]
	const resolving = -1
	switch r.depths[i] {
	case resolving:
		return fmt.Errorf("variant %q: inheritance cycle", raw.ID)
	case 0:
		r.depths[i] = resolving
	default:
		return nil
	}

	depth := 0
	if raw.Extends.present {
		depth = 1
	}
	var parent *Variant
	if parentID, sibling := strings.CutPrefix(raw.Extends.value, "variant:"); sibling {
		j, err := r.resolveSibling(raw, parentID)
		if err != nil {
			return err
		}
		depth = r.depths[j] // Parent's encoded depth already adds this sibling edge.
		parent = &r.resolved[j]
	}
	variant, err := raw.resolve(r.prefix, r.family.Palette, parent, r.user)
	if err != nil {
		return fmt.Errorf("variant %q: %w", raw.ID, err)
	}
	r.resolved[i] = variant
	r.depths[i] = depth + 1
	return nil
}

func (r *familyResolver) resolveSibling(raw *variantDocument, parentID string) (int, error) {
	if !slug.MatchString(parentID) {
		return 0, fmt.Errorf("variant %q: invalid base; extends must name a built-in theme or sibling variant", raw.ID)
	}
	j, exists := r.index[parentID]
	if !exists {
		return 0, fmt.Errorf("variant %q: parent variant %q does not exist in this family", raw.ID, parentID)
	}
	if raw.Scheme != r.family.Variants[j].Scheme {
		return 0, fmt.Errorf("variant %q: parent variant %q must have the same scheme", raw.ID, parentID)
	}
	if err := r.resolve(j); err != nil {
		return 0, err
	}
	if r.depths[j] > maxInheritanceDepth {
		return 0, fmt.Errorf("variant %q: inheritance exceeds %d edges", raw.ID, maxInheritanceDepth)
	}
	return j, nil
}

func encodeThemeOwner(owner string) string {
	// QueryEscape encodes reserved owner bytes, unlike PathEscape. Use percent
	// encoding for spaces too so the result fits the Appearance ID grammar.
	return strings.ReplaceAll(url.QueryEscape(owner), "+", "%20")
}

func validPluginThemeID(id string) bool {
	path, ok := strings.CutPrefix(id, "plugin:")
	if !ok || len(id) > maxIDSize {
		return false
	}
	encodedOwner, rest, _ := strings.Cut(path, "/")
	family, variant, _ := strings.Cut(rest, "/")
	owner, err := url.PathUnescape(encodedOwner)
	return err == nil && owner != "" && utf8.ValidString(owner) && encodeThemeOwner(owner) == encodedOwner &&
		slug.MatchString(family) && slug.MatchString(variant)
}

func (raw *variantDocument) resolve(prefix string, palette paletteDocument, parent *Variant, user bool) (Variant, error) {
	id := prefix + raw.ID
	if !slug.MatchString(raw.ID) || len(id) > maxIDSize || !validName(raw.Name) {
		return Variant{}, errors.New("invalid theme variant ID or name")
	}
	base, themeParent, err := raw.resolveBase(parent, user)
	if err != nil {
		return Variant{}, err
	}
	colors, err := raw.resolveColors(palette)
	if err != nil {
		return Variant{}, err
	}
	if err = raw.validatePresentation(); err != nil {
		return Variant{}, err
	}

	// Local keys win. A child can reset an inherited style, shape or material
	// explicitly. Contrast describes this variant alone and does not inherit.
	style := raw.SyntaxStyle.value
	shape, material := raw.Presets.value.Shape, raw.Material
	if parent != nil {
		colors = inheritMissing(colors, parent.Colors)
		style = inheritMissing(style, parent.SyntaxStyle)
		if !shape.present {
			shape.value = parent.Shape
		}
		if !material.present {
			material.value = parent.Material
		}
	}
	if colors == nil {
		colors = make(map[string]string)
	}
	return Variant{
		ID: id, NoBuiltinBase: !raw.Extends.present || parent != nil && parent.NoBuiltinBase, ThemeParent: themeParent,
		Name: raw.Name, Scheme: raw.Scheme, Base: base, Colors: colors,
		SyntaxStyle: style, Shape: shape.value, Material: material.value, Contrast: raw.Contrast.value,
	}, nil
}

func (raw *variantDocument) resolveBase(parent *Variant, user bool) (string, string, error) {
	if parent != nil {
		return parent.Base, parent.ThemeParent, nil
	}
	if user {
		if themeParent, external := strings.CutPrefix(raw.Extends.value, "theme:"); external {
			if !validPluginThemeID(themeParent) {
				return "", "", errors.New("theme parent must be an exact installed plugin variant ID")
			}
			base, err := defaultThemeBase(raw.Scheme)
			return base, themeParent, err
		}
	}
	if raw.Extends.present {
		base, ok := strings.CutPrefix(raw.Extends.value, "builtin:")
		scheme := vocabulary.bases[base]
		if !ok || scheme == "" || raw.Scheme != scheme {
			return "", "", errors.New("extends must name a built-in theme with the same scheme")
		}
		return base, "", nil
	}
	base, err := defaultThemeBase(raw.Scheme)
	return base, "", err
}

func defaultThemeBase(scheme string) (string, error) {
	switch scheme {
	case darkScheme:
		return "void", nil
	case lightScheme:
		return "light", nil
	default:
		return "", errors.New("scheme must be dark or light")
	}
}

func (raw *variantDocument) resolveColors(palette paletteDocument) (map[string]string, error) {
	colors := raw.Colors.value
	if err := firstEntryError(colors, func(role, value string) error {
		if !IsColorRole(role) {
			return fmt.Errorf("unknown color role %q", role)
		}
		color, err := resolveColor(role, value, palette)
		if err == nil && color != value {
			colors[role] = color
		}
		return err
	}); err != nil {
		return nil, err
	}
	if !raw.Extends.present {
		for _, role := range vocabulary.requiredRoles {
			if _, present := colors[role]; !present {
				return nil, fmt.Errorf("extends is required unless colors specifies every source-contract role; missing %q", role)
			}
		}
	}
	return raw.PluginColors.merge(colors, palette)
}

func (p pluginColorsDocument) merge(colors map[string]string, palette paletteDocument) (map[string]string, error) {
	err := firstEntryError(p, func(owner string, roles map[string]string) error {
		if !slug.MatchString(owner) {
			return fmt.Errorf("invalid plugin color owner %q", owner)
		}
		if roles == nil {
			return fmt.Errorf("pluginColors owner %q must be an object", owner)
		}
		return firstEntryError(roles, func(role, value string) error {
			if !slug.MatchString(role) {
				return fmt.Errorf("invalid plugin color role %q for owner %q", role, owner)
			}
			key := owner + "." + role
			color, err := resolveColor(key, value, palette)
			if err != nil {
				return err
			}
			if colors == nil {
				colors = make(map[string]string, len(roles))
			}
			colors[key] = color
			return nil
		})
	})
	return colors, err
}

func (raw *variantDocument) validatePresentation() error {
	if err := firstEntryError(raw.SyntaxStyle.value, func(role, value string) error {
		if !slices.Contains(vocabulary.syntaxRoles, role) {
			return fmt.Errorf("syntaxStyle: unknown syntax role %q", role)
		}
		if !slices.Contains(vocabulary.syntaxStyles, value) {
			return fmt.Errorf("syntaxStyle: invalid style %q for %q", value, role)
		}
		return nil
	}); err != nil {
		return err
	}
	shape, material, contrast := raw.Presets.value.Shape, raw.Material, raw.Contrast
	if shape.present && !slices.Contains(vocabulary.shapes, shape.value) {
		return errors.New("presets.shape must be default, sharp or round")
	}
	if material.present && !slices.Contains(vocabulary.materials, material.value) {
		return errors.New("material must be any or opaque-only")
	}
	if contrast.present && !slices.Contains(vocabulary.contrasts, contrast.value) {
		return errors.New("contrast must be normal or high")
	}
	return nil
}

// Report the first bad member in key order without sorting or copying valid maps.
func firstEntryError[V any](entries map[string]V, check func(string, V) error) error {
	var first string
	var issue error
	for key, value := range entries {
		if issue == nil || key < first {
			if err := check(key, value); err != nil {
				first, issue = key, err
			}
		}
	}
	return issue
}

func inheritMissing(local, parent map[string]string) map[string]string {
	if local == nil {
		return maps.Clone(parent)
	}
	for key, value := range parent {
		if _, overridden := local[key]; !overridden {
			local[key] = value
		}
	}
	return local
}

func resolveColor(role, value string, palette paletteDocument) (string, error) {
	if hex.MatchString(value) {
		return value, nil
	}
	key, hasPrefix := strings.CutPrefix(value, "{palette.")
	key, hasSuffix := strings.CutSuffix(key, "}")
	if !hasPrefix || !hasSuffix || !slug.MatchString(key) {
		return "", fmt.Errorf("color role %q requires a 6- or 8-digit hex literal", role)
	}
	color, exists := palette[key]
	if !exists {
		return "", fmt.Errorf("color role %q references unknown palette key %q", role, key)
	}
	return color, nil
}

//go:embed vocabulary.json
var vocabularyJSON []byte

//nolint:gochecknoglobals // Share one immutable vocabulary across all family and manifest validations.
var vocabulary = loadVocabulary()

type themeVocabulary struct {
	schema, schemaURL            string
	current                      int
	bases                        map[string]string
	roles                        map[string]struct{}
	requiredRoles                []string
	authorURL                    *regexp.Regexp
	syntaxRoles, syntaxStyles    []string
	shapes, materials, contrasts []string
}

func loadVocabulary() themeVocabulary {
	var source struct {
		Schema           string            `json:"schema"`
		SchemaURL        string            `json:"schemaURL"`
		CurrentContract  int               `json:"currentContract"`
		Bases            map[string]string `json:"bases"`
		CurrentRoles     []string          `json:"currentRoles"`
		AdditiveRoles    []string          `json:"additiveRoles"`
		AuthorURLPattern string            `json:"authorURLPattern"`
		SyntaxRoles      []string          `json:"syntaxRoles"`
		SyntaxStyles     []string          `json:"syntaxStyles"`
		Shapes           []string          `json:"shapes"`
		Materials        []string          `json:"materials"`
		Contrasts        []string          `json:"contrasts"`
	}
	if err := json.Unmarshal(vocabularyJSON, &source); err != nil {
		panic(fmt.Errorf("invalid generated theme vocabulary: %w", err))
	}
	current := make(map[string]struct{}, len(source.CurrentRoles))
	required := source.CurrentRoles[:0]
	for _, role := range source.CurrentRoles {
		current[role] = struct{}{}
		if !slices.Contains(source.AdditiveRoles, role) {
			required = append(required, role)
		}
	}
	return themeVocabulary{
		schema: source.Schema, schemaURL: source.SchemaURL,
		current: source.CurrentContract, bases: source.Bases,
		roles: current, requiredRoles: required,
		authorURL:   regexp.MustCompile(source.AuthorURLPattern),
		syntaxRoles: source.SyntaxRoles, syntaxStyles: source.SyntaxStyles,
		shapes: source.Shapes, materials: source.Materials, contrasts: source.Contrasts,
	}
}
