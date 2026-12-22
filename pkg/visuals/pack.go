package visuals

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// PackSchema is the schema a pack file declares.
const PackSchema = "omniview.visuals/v1"

// MaxPluginPacks bounds the packs one plugin declares.
const MaxPluginPacks = 32

// Pack bounds.
const (
	maxPackBytes         = 4 * mib
	maxPackRules         = 8192
	maxPackTypes         = 4096
	maxPackConnections   = 256
	maxPackAssets        = 1024
	maxPackAssetBytes    = 256 * kib
	maxPackAssetTotal    = 16 * mib
	maxPackAssetIDBytes  = 64
	maxPackFilePathBytes = 256
)

// PackAsset is an image a pack declares, read from the bundle.
type PackAsset struct {
	ID   string
	File string
	Mode Mode
	Data []byte
}

// TypeStyle is a pack's default style for the resource types its target matches.
type TypeStyle struct {
	Target Target
	Style  Style
}

// Pack is a parsed, validated visual pack. Rule ids are full ("<packId>/<id>");
// style assets name the pack's own assets.
type Pack struct {
	ID            string
	Plugin        string
	Assets        []PackAsset
	Types         []TypeStyle
	Connections   []Rule
	Rules         []Rule
	Graph         *GraphHints
	GraphWarnings []string
}

// AssetIDs lists the pack's asset ids in declaration order.
func (p *Pack) AssetIDs() []string {
	ids := make([]string, 0, len(p.Assets))
	for _, asset := range p.Assets {
		ids = append(ids, asset.ID)
	}
	return ids
}

// Document is the shape of a pack file. It is exported so that the pack format
// can be described from it; [ParsePack] is what reads one. Decoding into a
// Document with encoding/json bounds nothing but the graph section.
type Document struct {
	Schema      string            `json:"schema"`
	ID          string            `json:"id"`
	Assets      []packAssetJSON   `json:"assets"`
	Types       []packTypeJSON    `json:"types"`
	Connections []packConnJSON    `json:"connections"`
	Rules       []json.RawMessage `json:"rules"`
	Graph       GraphSection      `json:"graph"`
	// Provenance is the author's record (sources, digests, licenses); the host ignores it.
	Provenance json.RawMessage `json:"provenance"`
}

type packAssetJSON struct {
	ID   string `json:"id"`
	File string `json:"file"`
	Mode Mode   `json:"mode"`
}

type packTypeJSON struct {
	Target struct {
		Provider string `json:"provider"`
		Type     string `json:"type"`
	} `json:"target"`
	Style Style `json:"style"`
}

type packConnJSON struct {
	ID     string `json:"id"`
	Target struct {
		Plugin string `json:"plugin"`
	} `json:"target"`
	When  []Selector `json:"when"`
	Style Style      `json:"style"`
	Order int64      `json:"order"`
}

// packLists are the lists of a pack. One entry more is kept than a pack may
// declare, so the counts still refuse a list beyond its bound.
func packLists() []listShape {
	return []listShape{
		{name: "assets", keep: maxPackAssets + 1},
		{name: "types", keep: maxPackTypes + 1},
		{name: "connections", keep: maxPackConnections + 1, entries: ruleLists()},
		{name: "rules", keep: maxPackRules + 1},
	}
}

// boundPack returns the text of the pack file data as it is safe to decode,
// and the first fault of what it leaves out, which decode finds.
func boundPack(data []byte, decode func([]byte) error) ([]byte, error) {
	value, end := firstValue(data)
	if value == nil {
		return data, nil // not JSON: the decoder builds nothing from it
	}
	bounded, fault := boundLists(shortenPack(value), packLists(), decode)
	switch {
	case end < len(data):
		// Something follows the value. Any one token says so as well as the whole of it does.
		return append(slices.Clip(bounded), " x"...), fault
	case len(bounded) == len(value):
		return data, fault
	}
	return bounded, fault
}

// shortenPack cuts, after what a refusal needs of them, the strings of the
// well-formed pack. Those of the graph section it leaves whole: the section
// measures them against the style budget and names them.
func shortenPack(pack []byte) []byte {
	if pack[0] != '{' {
		return shortenStrings(pack)
	}
	var out []byte
	from, copied := 0, 0 // where the text not yet shortened, and not yet in out, starts
	shorten := func(end int) {
		if short := shortenStrings(pack[from:end]); len(short) < end-from {
			out = append(append(out, pack[copied:from]...), short...)
			copied = end
		}
	}
	eachMember(pack, func(key []byte, start, end int) {
		if strings.EqualFold(memberName(key), "graph") {
			shorten(start)
			from = end
		}
	})
	shorten(len(pack))
	if out == nil {
		return pack
	}
	return append(out, pack[copied:]...)
}

// decodeDocument decodes a pack file. A list longer than a pack may declare is
// decoded one entry past its bound, and the rest of it a few entries at a time.
// Outside the graph section, a string longer than any a pack may hold is
// decoded only past what refuses it.
func decodeDocument(data []byte) (Document, error) {
	text, leftOut := boundPack(data, decodesAs[Document])
	var doc Document
	err := strictDecode(text, &doc)
	if err == nil {
		err = leftOut
	}
	return doc, err
}

// ParsePack reads and validates the pack at file (a path in fsys, the plugin
// bundle root) for pluginID. Asset files are relative to the pack file's
// directory and must be inside fsys. Any invalid member fails the pack.
//
// It reads nothing but the pack file and the assets it declares, each up to its
// bound: 4 MiB for the pack, 256 KiB for an asset and 16 MiB for them all. It
// reads them through fsys, so fsys decides what is inside the bundle: an
// [os.Root]'s FS keeps links inside it, [os.DirFS] follows them out.
func ParsePack(pluginID string, fsys fs.FS, file string) (Pack, error) {
	if !fs.ValidPath(file) || path.Ext(file) != ".json" {
		return Pack{}, fmt.Errorf("pack path %q is not a .json file inside the bundle", echo(file))
	}
	return parsePack(pluginID, file, func(name string, limit int) ([]byte, error) {
		return readBounded(fsys, name, limit)
	}, false)
}

func parsePack(pluginID, file string, read ReadFunc, strictPaths bool) (Pack, error) {
	data, err := read.within(file, maxPackBytes)
	if err != nil {
		return Pack{}, fmt.Errorf("pack %s: %w", echo(file), err)
	}
	doc, err := decodeDocument(data)
	if err != nil {
		var problem *GraphHintError
		if errors.As(err, &problem) {
			return Pack{}, fmt.Errorf("pack %s: %w", echo(file), problem)
		}
		return Pack{}, fmt.Errorf("pack %s is not well formed: %s", echo(file), jsonProblem(err))
	}
	pack, err := doc.parse(pluginID, path.Dir(file), read, strictPaths)
	if err != nil {
		return Pack{}, fmt.Errorf("pack %s: %w", echo(file), err)
	}
	return pack, nil
}

// parse validates a pack document of pluginID and reads its assets, which are
// relative to dir.
func (doc *Document) parse(pluginID, dir string, read ReadFunc, strictPaths bool) (Pack, error) {
	if doc.Schema != PackSchema {
		return Pack{}, fmt.Errorf("schema is not %q", PackSchema)
	}
	if !ValidPackID(doc.ID) || !strings.HasPrefix(doc.ID, pluginID+"/") {
		return Pack{}, fmt.Errorf("id %q is not %q followed by a name", echo(doc.ID), echo(pluginID+"/"))
	}
	if err := doc.checkCounts(); err != nil {
		return Pack{}, err
	}
	warnings, err := doc.Graph.hints.validate(pluginID)
	if err != nil {
		return Pack{}, err
	}
	assets, modes, err := doc.readAssets(dir, read, strictPaths)
	if err != nil {
		return Pack{}, err
	}
	context := RuleContext{User: false, Assets: modes}
	types, err := doc.typeStyles(context)
	if err != nil {
		return Pack{}, err
	}
	seen := make(map[string]bool, len(doc.Connections)+len(doc.Rules))
	connections, err := doc.connectionRules(context, seen)
	if err != nil {
		return Pack{}, err
	}
	rules, err := doc.resourceRules(context, seen)
	if err != nil {
		return Pack{}, err
	}
	return Pack{
		ID: doc.ID, Plugin: pluginID, Assets: assets, Types: types, Connections: connections, Rules: rules,
		Graph: doc.Graph.hints, GraphWarnings: warnings,
	}, nil
}

func (doc *Document) checkCounts() error {
	switch {
	case len(doc.Assets) > maxPackAssets:
		return fmt.Errorf("declares more than %d assets", maxPackAssets)
	case len(doc.Types) > maxPackTypes:
		return fmt.Errorf("declares more than %d type styles", maxPackTypes)
	case len(doc.Connections) > maxPackConnections:
		return fmt.Errorf("declares more than %d connection rules", maxPackConnections)
	case len(doc.Rules) > maxPackRules:
		return fmt.Errorf("declares more than %d rules", maxPackRules)
	}
	return nil
}

// readAssets reads the declared assets from dir, with their modes by id.
func (doc *Document) readAssets(dir string, read ReadFunc, strictPaths bool) ([]PackAsset, map[string]Mode, error) {
	var assets []PackAsset
	modes := make(map[string]Mode, len(doc.Assets))
	total := 0
	for i, asset := range doc.Assets {
		name, err := assetFile(i, asset, modes, dir)
		if err != nil {
			return nil, nil, err
		}
		if strictPaths && (!validDataPath(asset.File) || MemberLimit(name) != maxPackAssetBytes) {
			return nil, nil, fmt.Errorf("asset %q has a noncanonical path %q", asset.ID, asset.File)
		}
		data, err := read.within(name, maxPackAssetBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("asset %q: %w", asset.ID, err)
		}
		if total += len(data); total > maxPackAssetTotal {
			return nil, nil, fmt.Errorf("assets exceed %d MiB", maxPackAssetTotal/mib)
		}
		modes[asset.ID] = asset.Mode
		assets = append(assets, PackAsset{ID: asset.ID, File: name, Mode: asset.Mode, Data: data})
	}
	return assets, modes, nil
}

// assetFile checks the declaration of asset i, whose id must not be in modes
// yet, and names its file in the bundle.
func assetFile(i int, asset packAssetJSON, modes map[string]Mode, dir string) (string, error) {
	if asset.ID == "" || len(asset.ID) > maxPackAssetIDBytes || !idText(asset.ID) {
		return "", fmt.Errorf("asset %d has an invalid id", i+1)
	}
	if _, dup := modes[asset.ID]; dup {
		return "", fmt.Errorf("asset id %q is declared twice", asset.ID)
	}
	if asset.Mode != ModeMask && asset.Mode != ModeImage {
		return "", fmt.Errorf("asset %q mode is not mask or image", asset.ID)
	}
	name := path.Join(dir, asset.File)
	ext := path.Ext(name)
	if asset.File == "" || len(asset.File) > maxPackFilePathBytes || !fs.ValidPath(name) ||
		(ext != ".svg" && ext != ".png") {
		return "", fmt.Errorf("asset %q file is not a .svg or .png inside the bundle", asset.ID)
	}
	return name, nil
}

func (doc *Document) typeStyles(context RuleContext) ([]TypeStyle, error) {
	var types []TypeStyle
	for i, entry := range doc.Types {
		target := Target{Provider: entry.Target.Provider, Type: entry.Target.Type, Connection: nil, Folder: nil}
		if kind, err := validateTarget(target); err != nil || kind != TargetResource {
			return nil, fmt.Errorf("type style %d: the target is {provider, type}", i+1)
		}
		if err := validateStyle(entry.Style, context); err != nil {
			return nil, fmt.Errorf("type style %d: %w", i+1, err)
		}
		types = append(types, TypeStyle{Target: target, Style: entry.Style})
	}
	return types, nil
}

// connectionRules are the pack's connection rules; seen collects rule ids.
func (doc *Document) connectionRules(context RuleContext, seen map[string]bool) ([]Rule, error) {
	var rules []Rule
	for i, entry := range doc.Connections {
		id := entry.ID
		if id == "" {
			id = fmt.Sprintf("connections.%d", i+1)
		}
		rule := Rule{ID: fullRuleID(doc.ID, id), Label: "", Enabled: nil,
			Target: Target{Provider: "", Type: "", Connection: &PluginTarget{Plugin: entry.Target.Plugin}, Folder: nil},
			When:   entry.When, Part: "", Style: entry.Style, Propagate: nil, Order: entry.Order}
		if err := validateRule(&rule, context); err != nil {
			return nil, fmt.Errorf("connection rule %d: %w", i+1, err)
		}
		if seen[rule.ID] {
			return nil, fmt.Errorf("rule id %q is declared twice", rule.ID)
		}
		seen[rule.ID] = true
		rules = append(rules, rule)
	}
	return rules, nil
}

// resourceRules are the pack's resource rules; seen collects rule ids.
func (doc *Document) resourceRules(context RuleContext, seen map[string]bool) ([]Rule, error) {
	var rules []Rule
	for i, raw := range doc.Rules {
		rule, err := DecodeRule(raw)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if rule.Target.Connection != nil || rule.Target.Folder != nil {
			return nil, fmt.Errorf("rule %d: pack rules target {provider, type}; connections have their own section", i+1)
		}
		local := rule.ID
		rule.ID = fullRuleID(doc.ID, local)
		if local == "" || len(local) > MaxRuleIDBytes {
			return nil, fmt.Errorf("rule %d: the id is not 1 to 128 characters", i+1)
		}
		if err = validateRule(&rule, context); err != nil {
			return nil, fmt.Errorf("rule %d (%s): %w", i+1, local, err)
		}
		if seen[rule.ID] {
			return nil, fmt.Errorf("rule id %q is declared twice", rule.ID)
		}
		seen[rule.ID] = true
		rules = append(rules, rule)
	}
	return rules, nil
}

// fullRuleID prefixes a pack-local id with the pack id unless it already is.
func fullRuleID(packID, id string) string {
	if strings.HasPrefix(id, packID+"/") {
		return id
	}
	return packID + "/" + id
}

// readBounded reads a regular file of at most limit bytes.
func readBounded(fsys fs.FS, name string, limit int) ([]byte, error) {
	// A first look, so that a pipe is not opened: that would wait for a writer.
	info, err := fs.Stat(fsys, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s does not exist", echo(name))
		}
		return nil, unreadable(name)
	}
	if !info.Mode().IsRegular() {
		return nil, notRegular(name)
	}
	file, err := fsys.Open(name)
	if err != nil {
		return nil, unreadable(name)
	}
	defer file.Close()
	// The name may hold another file by now: what counts is the one opened.
	if info, err = file.Stat(); err != nil {
		return nil, unreadable(name)
	}
	if !info.Mode().IsRegular() {
		return nil, notRegular(name)
	}
	if info.Size() > int64(limit) {
		return nil, tooLarge(name, limit)
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, unreadable(name)
	}
	if len(data) > limit {
		return nil, tooLarge(name, limit)
	}
	return data, nil
}

func unreadable(name string) error { return fmt.Errorf("%s cannot be read", echo(name)) }

func notRegular(name string) error { return fmt.Errorf("%s is not a regular file", echo(name)) }

func tooLarge(name string, limit int) error {
	return fmt.Errorf("%s is larger than %d KiB", echo(name), limit/kib)
}
