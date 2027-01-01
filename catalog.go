package mdsl

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

//go:embed catalog/*.mdsl
var embeddedCatalogFS embed.FS

// MDSLVersion is the IR / schema version produced by this package.
const MDSLVersion = "0.1"

// Canonical protocol identifiers.
const (
	ProtoOpenAIChat      = "OpenAIChatCompletions"
	ProtoOpenAIResponses = "OpenAIResponses"
	ProtoAnthropic       = "AnthropicMessages"
	ProtoGemini          = "GeminiGenerateContent"
)

// Warning is a protocol conversion or MDSL override diagnostic.
type Warning struct {
	Code     string `json:"code"`
	Severity string `json:"severity"` // info | warning | error
	Feature  string `json:"feature,omitempty"`
	Message  string `json:"message"`
}

// ConvertEntry describes one field rule inside a `convert from <Proto>` block.
type ConvertEntry struct {
	Kind  string           `json:"kind"`
	Src   string           `json:"src"`
	Dst   string           `json:"dst,omitempty"`
	Attrs map[string]*Node `json:"attrs,omitempty"`
}

// ConvertBlock describes how to map requests from From protocol into the enclosing protocol.
type ConvertBlock struct {
	From    string         `json:"from"`
	Note    string         `json:"note,omitempty"`
	Entries []ConvertEntry `json:"entries"`
}

// Protocol is a compiled wire protocol contract.
type Protocol struct {
	Name    string           `json:"name"`
	Doc     string           `json:"doc,omitempty"`
	Source  SourceLoc        `json:"source,omitempty"`
	Map     map[string]*Node `json:"map"`
	Convert []ConvertBlock   `json:"convert,omitempty"`
}

// BindsFeature reports whether the protocol defines a request_fields binding for feature.
func (p *Protocol) BindsFeature(feature string) bool {
	if p == nil || p.Map == nil {
		return false
	}
	rfNode := p.Map["request_fields"]
	if rfNode == nil {
		return false
	}
	for _, def := range rfNode.Map() {
		if def.Get("binds").AsString() == feature {
			return true
		}
	}
	return false
}

// FieldBinding returns the canonical feature name bound to a protocol request field, if any.
func (p *Protocol) FieldBinding(fieldName string) string {
	if p == nil || p.Map == nil {
		return ""
	}
	rfNode := p.Map["request_fields"]
	if rfNode == nil {
		return ""
	}
	if def := rfNode.Map()[fieldName]; def != nil {
		return def.Get("binds").AsString()
	}
	return ""
}

// BoundFeatures returns the set of canonical feature names bound by this protocol.
func (p *Protocol) BoundFeatures() map[string]bool {
	out := map[string]bool{}
	if p == nil || p.Map == nil {
		return out
	}
	rfNode := p.Map["request_fields"]
	if rfNode == nil {
		return out
	}
	for _, def := range rfNode.Map() {
		if bind := def.Get("binds").AsString(); bind != "" {
			out[bind] = true
		}
	}
	return out
}

// Model is a resolved model contract (after `base:` inheritance).
type Model struct {
	ID         string    `json:"id"`
	Base       string    `json:"base,omitempty"`
	Doc        string    `json:"doc,omitempty"`
	Source     SourceLoc `json:"source,omitempty"`
	Protocols  []string  `json:"protocols,omitempty"`
	Map        *Node     `json:"map"`
	Custom     bool      `json:"custom,omitempty"`
	ScopedOnly bool      `json:"scoped_only,omitempty"` // subscription-scoped (<subID>/<model>), does not claim bare global aliases
}

// IRDocument is the JSON-serializable snapshot of a Catalog.
type IRDocument struct {
	MDSLVersion string               `json:"mdsl_version"`
	Enums       map[string][]string  `json:"enums,omitempty"`
	Protocols   map[string]*Protocol `json:"protocols"`
	Models      map[string]*Model    `json:"models"`
}

// Catalog holds resolved protocols, enums, and models with fast lookup indexes.
type Catalog struct {
	Version   string
	Enums     map[string][]string
	Protocols map[string]*Protocol
	Models    map[string]*Model

	diagnostics []Diagnostic
	exact       map[string]string
	normalized  map[string]string
	aliases     map[string]string
	sortedIDs   []string
}

// LoadEmbedded compiles and returns the built-in MDSL catalog directly from
// the embedded `catalog/*.mdsl` files.
func LoadEmbedded() (*Catalog, error) {
	return LoadFS(embeddedCatalogFS, "catalog")
}

// LoadFS parses and compiles all `*.mdsl` files inside dir of fsys into a Catalog.
func LoadFS(fsys fs.FS, dir string) (*Catalog, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read mdsl fs %s: %w", dir, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".mdsl") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	var docs []*Document
	for _, name := range files {
		p := name
		if dir != "" && dir != "." {
			p = dir + "/" + name
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("read mdsl %s: %w", p, err)
		}
		doc, err := ParseSource(p, string(raw))
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return CompileDocuments(docs...)
}

type overlayModelEntry struct {
	id         string
	model      *Model
	custom     bool
	scopedOnly bool
}

// CompileDocuments merges parsed MDSL documents into a resolved Catalog.
func CompileDocuments(docs ...*Document) (*Catalog, error) {
	enums := map[string][]string{}
	protocols := map[string]*Protocol{}
	var entries []overlayModelEntry
	var skipped []SkippedConstraint
	for _, doc := range docs {
		if doc == nil {
			continue
		}
		for k, v := range doc.Enums {
			enums[k] = slices.Clone(v)
		}
		for _, pid := range doc.ProtocolOrder {
			protocols[pid] = doc.Protocols[pid]
		}
		for _, mid := range doc.ModelOrder {
			entries = append(entries, overlayModelEntry{
				id:     mid,
				model:  doc.Models[mid],
				custom: false,
			})
		}
		skipped = append(skipped, doc.SkippedConstraints...)
	}
	return resolveCatalogOverlay(nil, enums, protocols, entries, skipped, true)
}

func resolveCatalogOverlay(
	base *Catalog,
	enums map[string][]string,
	protocols map[string]*Protocol,
	entries []overlayModelEntry,
	skipped []SkippedConstraint,
	strict bool,
) (*Catalog, error) {
	out := &Catalog{
		Version:   MDSLVersion,
		Enums:     map[string][]string{},
		Protocols: map[string]*Protocol{},
		Models:    map[string]*Model{},
	}
	if base != nil {
		out.Version = base.Version
		out.diagnostics = slices.Clone(base.diagnostics)
		for k, v := range base.Enums {
			out.Enums[k] = slices.Clone(v)
		}
		for k, v := range base.Protocols {
			out.Protocols[k] = v
		}
		for k, v := range base.Models {
			cp := *v
			out.Models[k] = &cp
		}
	}
	for _, sc := range skipped {
		label := sc.Name
		if label == "" {
			label = "<anonymous>"
		}
		loc := sc.Source.File
		if sc.Source.Line > 0 {
			if loc != "" {
				loc = fmt.Sprintf("%s:%d", loc, sc.Source.Line)
			} else {
				loc = fmt.Sprintf("line %d", sc.Source.Line)
			}
		}
		msg := fmt.Sprintf("unsupported top-level constraint %q", label)
		if loc != "" {
			msg = fmt.Sprintf("%s: %s", loc, msg)
		}
		msg += " (constraint evaluation is not implemented)"
		if strict {
			return nil, fmt.Errorf("mdsl[E2004]: %s", msg)
		}
		out.diagnostics = append(out.diagnostics, Diagnostic{
			Code:     "W2004",
			Severity: "warning",
			Message:  msg,
		})
	}
	for k, v := range enums {
		out.Enums[k] = slices.Clone(v)
	}
	for k, v := range protocols {
		out.Protocols[k] = v
	}

	rawModels := map[string]*Model{}
	var order []string
	for _, ent := range entries {
		if ent.model == nil {
			continue
		}
		cp := *ent.model
		if cp.ID == "" {
			cp.ID = ent.id
		}
		cp.Custom = ent.custom
		cp.ScopedOnly = ent.scopedOnly
		if prev, exists := rawModels[ent.id]; exists {
			if strings.TrimSpace(cp.Base) == "" && prev.Base != "" {
				cp.Base = prev.Base
			}
			cp.Map = DeepMergeNode(prev.Map, cp.Map)
			if len(cp.Protocols) == 0 {
				cp.Protocols = slices.Clone(prev.Protocols)
			}
			if cp.Doc == "" {
				cp.Doc = prev.Doc
			}
			if cp.Source.File == "" {
				cp.Source = prev.Source
			}
			if prev.ScopedOnly {
				cp.ScopedOnly = true
			}
			rawModels[ent.id] = &cp
		} else {
			order = append(order, ent.id)
			rawModels[ent.id] = &cp
		}
	}

	resolved := map[string]*Model{}
	visiting := map[string]bool{}
	var resolve func(id string) (*Model, string, error)
	resolve = func(id string) (*Model, string, error) {
		if m, ok := resolved[id]; ok {
			return m, "", nil
		}
		raw, inOverlay := rawModels[id]
		if !inOverlay {
			if existing, ok := out.Models[id]; ok {
				return existing, "", nil
			}
			if base != nil {
				if exactHit := base.FindModelExact(id); exactHit != nil {
					return exactHit, "", nil
				}
				// Qualified "provider/model" base references require an exact match;
				// never silently fall back to an unrelated vendor via bare-name guessing.
				if !strings.Contains(id, "/") {
					if aliasHit := base.FindModel(id); aliasHit != nil {
						return aliasHit, "", nil
					}
				}
			}
			return nil, "E2001", fmt.Errorf("mdsl: unknown base model %q", id)
		}
		if visiting[id] {
			return nil, "E2003", fmt.Errorf("mdsl: inheritance cycle involving %q", id)
		}
		visiting[id] = true
		defer delete(visiting, id)

		mOut := *raw
		baseID := strings.TrimSpace(raw.Base)
		if baseID == "" && raw.Map != nil {
			baseID = strings.TrimSpace(raw.Map.Get("base").AsString())
		}
		if baseID != "" {
			parent, diagCode, err := resolve(baseID)
			if err != nil {
				locPrefix := ""
				if raw.Source.File != "" {
					locPrefix = raw.Source.File + ": "
				}
				wrapped := fmt.Errorf("%smodel %q: %w", locPrefix, id, err)
				if strict {
					return nil, diagCode, wrapped
				}
				if diagCode == "" {
					diagCode = "E2001"
				}
				out.diagnostics = append(out.diagnostics, Diagnostic{
					Code:     diagCode,
					Severity: "error",
					Message:  wrapped.Error(),
				})
				resolved[id] = &mOut
				return &mOut, "", nil
			}
			parentMap := stripMapKey(parent.Map, "aliases")
			mOut.Base = baseID
			mOut.Map = DeepMergeNode(parentMap, raw.Map)
			if mOut.Doc == "" {
				mOut.Doc = parent.Doc
			}
			if len(mOut.Protocols) == 0 {
				mOut.Protocols = slices.Clone(parent.Protocols)
			}
		} else if existing, ok := out.Models[id]; ok {
			mOut.Map = DeepMergeNode(existing.Map, raw.Map)
			if mOut.Doc == "" {
				mOut.Doc = existing.Doc
			}
			if len(mOut.Protocols) == 0 {
				mOut.Protocols = slices.Clone(existing.Protocols)
			}
		}
		resolved[id] = &mOut
		return &mOut, "", nil
	}

	for _, id := range order {
		m, _, err := resolve(id)
		if err != nil {
			return nil, err
		}
		out.Models[id] = m
	}
	out.rebuildIndexes()
	return out, nil
}

// LoadWithOverrides loads the embedded catalog and overlays `.ir.json`/`.mdsl` files from modelsDir.
func LoadWithOverrides(modelsDir string) (*Catalog, error) {
	return LoadWithDirs(modelsDir, "")
}

// LoadWithDirs loads the embedded catalog and overlays modelsDir (global) then subsDir (scoped).
func LoadWithDirs(modelsDir, subsDir string) (*Catalog, error) {
	base, err := LoadEmbedded()
	if err != nil {
		return nil, err
	}
	enums := map[string][]string{}
	protocols := map[string]*Protocol{}
	var entries []overlayModelEntry
	var skipped []SkippedConstraint
	if strings.TrimSpace(modelsDir) != "" {
		if err := collectOverridesDir(modelsDir, false, enums, protocols, &entries, &skipped); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(subsDir) != "" {
		if err := collectOverridesDir(subsDir, true, enums, protocols, &entries, &skipped); err != nil {
			return nil, err
		}
	}
	if len(enums) == 0 && len(protocols) == 0 && len(entries) == 0 && len(skipped) == 0 {
		return base, nil
	}
	return resolveCatalogOverlay(base, enums, protocols, entries, skipped, true)
}

// LoadIRJSON decodes an MDSL IR JSON document into a Catalog.
func LoadIRJSON(data []byte) (*Catalog, error) {
	var doc IRDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("mdsl: decode ir: %w", err)
	}
	if doc.MDSLVersion == "" {
		return nil, fmt.Errorf("mdsl: missing mdsl_version")
	}
	cat := &Catalog{
		Version:   doc.MDSLVersion,
		Enums:     doc.Enums,
		Protocols: doc.Protocols,
		Models:    doc.Models,
	}
	if cat.Enums == nil {
		cat.Enums = map[string][]string{}
	}
	if cat.Protocols == nil {
		cat.Protocols = map[string]*Protocol{}
	}
	if cat.Models == nil {
		cat.Models = map[string]*Model{}
	}
	for id, m := range cat.Models {
		if m.ID == "" {
			m.ID = id
		}
	}
	for name, p := range cat.Protocols {
		if p.Name == "" {
			p.Name = name
		}
	}
	cat.rebuildIndexes()
	return cat, nil
}

// ToIRDocument exports the catalog into a JSON-serializable IRDocument.
func (c *Catalog) ToIRDocument() IRDocument {
	if c == nil {
		return IRDocument{MDSLVersion: MDSLVersion}
	}
	return IRDocument{
		MDSLVersion: c.Version,
		Enums:       c.Enums,
		Protocols:   c.Protocols,
		Models:      c.Models,
	}
}

// CloneWithOverlay returns a cloned Catalog with additional parsed Documents overlaid,
// resolving `base:` inheritance in dependency order without mutating c.
// Inheritance errors (missing base or cycle) are recorded as Validate() diagnostics.
func (c *Catalog) CloneWithOverlay(docs ...*Document) *Catalog {
	if c == nil && len(docs) == 0 {
		return nil
	}
	enums, protocols, entries, skipped := collectDocsOverlay(docs...)
	out, _ := resolveCatalogOverlay(c, enums, protocols, entries, skipped, false)
	return out
}

// CloneWithOverlayStrict returns a cloned Catalog with additional parsed Documents overlaid,
// failing immediately on missing `base:` references, inheritance cycles, or unsupported top-level constraints.
func (c *Catalog) CloneWithOverlayStrict(docs ...*Document) (*Catalog, error) {
	if c == nil && len(docs) == 0 {
		return nil, nil
	}
	enums, protocols, entries, skipped := collectDocsOverlay(docs...)
	return resolveCatalogOverlay(c, enums, protocols, entries, skipped, true)
}

func collectDocsOverlay(docs ...*Document) (map[string][]string, map[string]*Protocol, []overlayModelEntry, []SkippedConstraint) {
	enums := map[string][]string{}
	protocols := map[string]*Protocol{}
	var entries []overlayModelEntry
	var skipped []SkippedConstraint
	for _, doc := range docs {
		if doc == nil {
			continue
		}
		for k, v := range doc.Enums {
			enums[k] = slices.Clone(v)
		}
		for _, pid := range doc.ProtocolOrder {
			protocols[pid] = doc.Protocols[pid]
		}
		for _, id := range doc.ModelOrder {
			entries = append(entries, overlayModelEntry{
				id:     id,
				model:  doc.Models[id],
				custom: true,
			})
		}
		skipped = append(skipped, doc.SkippedConstraints...)
	}
	return enums, protocols, entries, skipped
}

func collectOverridesDir(
	dir string,
	scopedModels bool,
	enums map[string][]string,
	protocols map[string]*Protocol,
	entries *[]overlayModelEntry,
	skipped *[]SkippedConstraint,
) error {
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read mdsl dir %s: %w", dir, err)
	}
	var irFiles, mdslFiles []string
	for _, e := range dirEntries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".ir.json") {
			irFiles = append(irFiles, filepath.Join(dir, e.Name()))
		} else if strings.HasSuffix(e.Name(), ".mdsl") {
			mdslFiles = append(mdslFiles, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(irFiles)
	sort.Strings(mdslFiles)

	for _, f := range irFiles {
		raw, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read override %s: %w", f, err)
		}
		var doc IRDocument
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse override %s: %w", f, err)
		}
		for k, v := range doc.Enums {
			enums[k] = slices.Clone(v)
		}
		for name, p := range doc.Protocols {
			if p.Name == "" {
				p.Name = name
			}
			protocols[name] = p
		}
		ids := make([]string, 0, len(doc.Models))
		for id := range doc.Models {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			*entries = append(*entries, overlayModelEntry{
				id:         id,
				model:      doc.Models[id],
				custom:     true,
				scopedOnly: scopedModels,
			})
		}
	}
	for _, f := range mdslFiles {
		raw, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read mdsl %s: %w", f, err)
		}
		doc, err := ParseSource(f, string(raw))
		if err != nil {
			return fmt.Errorf("parse mdsl %s: %w", f, err)
		}
		for k, v := range doc.Enums {
			enums[k] = slices.Clone(v)
		}
		for _, pid := range doc.ProtocolOrder {
			protocols[pid] = doc.Protocols[pid]
		}
		for _, id := range doc.ModelOrder {
			*entries = append(*entries, overlayModelEntry{
				id:         id,
				model:      doc.Models[id],
				custom:     true,
				scopedOnly: scopedModels,
			})
		}
		*skipped = append(*skipped, doc.SkippedConstraints...)
	}
	return nil
}

func (c *Catalog) rebuildIndexes() {
	c.exact = make(map[string]string, len(c.Models))
	c.normalized = make(map[string]string, len(c.Models))
	c.aliases = make(map[string]string, len(c.Models)*4)
	c.sortedIDs = make([]string, 0, len(c.Models))
	for id := range c.Models {
		c.sortedIDs = append(c.sortedIDs, id)
	}
	sort.Strings(c.sortedIDs)

	addAlias := func(alias, id string) {
		low := strings.ToLower(strings.TrimSpace(alias))
		if low != "" {
			if _, exists := c.aliases[low]; !exists {
				c.aliases[low] = id
			}
		}
		norm := normalizeModelKey(alias)
		if norm != "" {
			if _, exists := c.aliases[norm]; !exists {
				c.aliases[norm] = id
			}
		}
	}

	for _, id := range c.sortedIDs {
		m := c.Models[id]
		if m.ID == "" {
			m.ID = id
		}
		low := strings.ToLower(id)
		norm := normalizeModelKey(id)
		c.exact[low] = id
		c.normalized[norm] = id
		c.aliases[low] = id
		c.aliases[norm] = id
		if m.ScopedOnly {
			continue
		}
		vendor, bare, hasSlash := strings.Cut(id, "/")
		if hasSlash && bare != "" {
			addAlias(bare, id)
		}
		if m.Map != nil {
			for _, a := range m.Map.Get("aliases").AsStringList() {
				if a == "" {
					continue
				}
				if hasSlash && !strings.Contains(a, "/") {
					addAlias(vendor+"/"+a, id)
				}
				addAlias(a, id)
			}
		}
	}
}

// ModelIDs returns all model IDs in sorted order.
func (c *Catalog) ModelIDs() []string {
	if c == nil {
		return nil
	}
	return slices.Clone(c.sortedIDs)
}

// ListModelIDs is an alias of ModelIDs for compatibility.
func (c *Catalog) ListModelIDs() []string { return c.ModelIDs() }

// ProtocolIDs returns all protocol names in sorted order.
func (c *Catalog) ProtocolIDs() []string {
	if c == nil {
		return nil
	}
	out := make([]string, 0, len(c.Protocols))
	for k := range c.Protocols {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ProtocolBindings returns the set of canonical features bound by protocolName.
func (c *Catalog) ProtocolBindings(protocolName string) map[string]bool {
	if c == nil {
		return map[string]bool{}
	}
	return c.Protocols[protocolName].BoundFeatures()
}

// FindModelExact resolves a model strictly by its exact canonical ID (case-insensitive)
// without falling back to bare names, aliases, or prefix heuristics.
func (c *Catalog) FindModelExact(id string) *Model {
	if c == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	if m, ok := c.Models[id]; ok {
		return m
	}
	low := strings.ToLower(strings.TrimSpace(id))
	if cid, ok := c.exact[low]; ok {
		return c.Models[cid]
	}
	return nil
}

// FindModel resolves a single model identifier (full ID, short name, alias,
// dot/hyphen variant, dated snapshot, or multi-segment path like Fireworks
// `accounts/fireworks/models/kimi-k3p2-flash`).
func (c *Catalog) FindModel(id string) *Model {
	if c == nil || strings.TrimSpace(id) == "" {
		return nil
	}
	if m := c.lookupKey(id); m != nil {
		return m
	}
	if prov, rest, ok := strings.Cut(id, "/"); ok && prov != "" && rest != "" {
		if m, found := c.Lookup(prov, rest); found {
			return m
		}
	}
	if idx := strings.LastIndex(id, "/"); idx >= 0 && idx+1 < len(id) {
		if m := c.lookupKey(id[idx+1:]); m != nil {
			return m
		}
	}
	return nil
}

// Lookup resolves a (provider, modelID) pair against the catalog using exact,
// alias, vendor mapping, punctuation normalization, snapshot suffix stripping,
// longest same-vendor prefix, and multi-segment path fallback.
func (c *Catalog) Lookup(provider, modelID string) (*Model, bool) {
	if c == nil || strings.TrimSpace(modelID) == "" {
		return nil, false
	}
	vendor := mapProviderToVendor(provider)
	candidates := make([]string, 0, 3)
	if provider != "" {
		candidates = append(candidates, provider+"/"+modelID)
	}
	if vendor != "" && vendor != provider {
		candidates = append(candidates, vendor+"/"+modelID)
	}
	candidates = append(candidates, modelID)

	for _, cand := range candidates {
		if m := c.lookupKey(cand); m != nil {
			return m, true
		}
	}

	stripped := stripModelSuffix(modelID)
	if stripped != modelID && stripped != "" {
		for _, v := range []string{provider, vendor} {
			if v == "" {
				continue
			}
			if m := c.lookupKey(v + "/" + stripped); m != nil {
				return m, true
			}
		}
	}

	// Longest prefix match within the same vendor (e.g. dated snapshots).
	if vendor != "" {
		target := normalizeModelKey(vendor + "/" + modelID)
		bestID := ""
		bestLen := 0
		for _, id := range c.sortedIDs {
			nk := normalizeModelKey(id)
			if !strings.HasPrefix(nk, vendor+"/") {
				continue
			}
			if strings.HasPrefix(target, nk+"-") && len(nk) > bestLen {
				bestID = id
				bestLen = len(nk)
			}
		}
		if bestID != "" {
			return c.Models[bestID], true
		}
	}

	// Nested upstream path (e.g. accounts/fireworks/models/minimax-m4 or openrouter/anthropic/claude-opus-5-6).
	if upProv, upID, hasSlash := strings.Cut(modelID, "/"); hasSlash && upProv != "" && upID != "" {
		if m, ok := c.Lookup(upProv, upID); ok {
			return m, true
		}
	}
	if idx := strings.LastIndex(modelID, "/"); idx >= 0 && idx+1 < len(modelID) {
		if m := c.lookupKey(modelID[idx+1:]); m != nil {
			return m, true
		}
	}

	wantSuffix := "/" + normalizeModelKey(modelID)
	wantStrippedSuffix := "/" + normalizeModelKey(stripped)
	for _, id := range c.sortedIDs {
		if c.Models[id].ScopedOnly {
			continue
		}
		nk := normalizeModelKey(id)
		if strings.HasSuffix(nk, wantSuffix) || (stripped != modelID && strings.HasSuffix(nk, wantStrippedSuffix)) {
			return c.Models[id], true
		}
	}
	return nil, false
}

func (c *Catalog) lookupKey(id string) *Model {
	if m, ok := c.Models[id]; ok {
		return m
	}
	low := strings.ToLower(strings.TrimSpace(id))
	if cid, ok := c.exact[low]; ok {
		return c.Models[cid]
	}
	if cid, ok := c.aliases[low]; ok {
		return c.Models[cid]
	}
	nk := normalizeModelKey(id)
	if cid, ok := c.normalized[nk]; ok {
		return c.Models[cid]
	}
	if cid, ok := c.aliases[nk]; ok {
		return c.Models[cid]
	}
	if stripped := stripModelSuffix(id); stripped != id && stripped != "" {
		sl := strings.ToLower(stripped)
		if cid, ok := c.aliases[sl]; ok {
			return c.Models[cid]
		}
		snk := normalizeModelKey(stripped)
		if cid, ok := c.aliases[snk]; ok {
			return c.Models[cid]
		}
	}
	return nil
}

func mapProviderToVendor(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "moonshotai", "moonshotai-cn", "kimi-coding":
		return "moonshot"
	case "zai", "zai-coding-cn":
		return "zhipu"
	case "qwen-token-plan", "qwen-token-plan-cn", "qwen-token-plan-individual", "qwen-token-plan-individual-cn":
		return "alibaba"
	case "minimax-cn":
		return "minimax"
	case "google-vertex", "google-ai-ultra":
		return "google"
	case "openai-codex":
		return "openai"
	default:
		return strings.ToLower(strings.TrimSpace(provider))
	}
}

func normalizeModelKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, ".", "-")
	s = strings.ReplaceAll(s, "_", "-")
	return s
}

func stripModelSuffix(id string) string {
	parts := strings.Split(strings.TrimSpace(id), "-")
	for len(parts) > 1 {
		last := strings.ToLower(parts[len(parts)-1])
		if last == "latest" || last == "preview" || isDigits(last, 4) || isDigits(last, 8) {
			parts = parts[:len(parts)-1]
			continue
		}
		break
	}
	return strings.Join(parts, "-")
}

func isDigits(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// --- Model policy queries ---

func (m *Model) ReasoningControls() []string {
	if m == nil || m.Map == nil {
		return nil
	}
	return m.Map.Get("reasoning.control").AsStringList()
}

func (m *Model) HasReasoningControl(ctrl string) bool {
	return slices.Contains(m.ReasoningControls(), ctrl)
}

func (m *Model) HasReasoningBudget() bool {
	if m == nil || m.Map == nil {
		return false
	}
	if !m.HasReasoningControl("budget") {
		return false
	}
	b := m.Map.Get("reasoning.budget")
	return b != nil && b.AsString() != "null"
}

func (m *Model) ReasoningLevels() []string {
	if m == nil || m.Map == nil {
		return nil
	}
	return m.Map.Get("reasoning.levels").AsStringList()
}

// NormalizeEffort normalizes a requested effort level according to reasoning.level_mapping and reasoning.levels.
func (m *Model) NormalizeEffort(effort string) string {
	e := strings.ToLower(strings.TrimSpace(effort))
	if e == "" {
		return ""
	}
	if e == "off" || e == "none" {
		return "none"
	}
	if m == nil || m.Map == nil {
		return e
	}
	if mapped := strings.ToLower(strings.TrimSpace(m.Map.Get("reasoning.level_mapping." + e).AsString())); mapped != "" && mapped != "null" {
		return mapped
	}
	levels := m.ReasoningLevels()
	if len(levels) == 0 || slices.Contains(levels, e) {
		return e
	}
	return clampLevel(e, levels)
}

func (m *Model) ReasoningDisableForbidden() bool {
	if m == nil || m.Map == nil {
		return false
	}
	return m.Map.Get("reasoning.disable").AsString() == "forbidden"
}

func (m *Model) SupportsExplicitCache() bool {
	if m == nil || m.Map == nil {
		return false
	}
	mode := m.Map.Get("caching.mode").AsString()
	return mode == "explicit" || mode == "both" || mode == "auto"
}

func (m *Model) MaxCacheBreakpoints() int {
	if m == nil || m.Map == nil {
		return 4
	}
	if v, ok := m.Map.Get("caching.explicit.max_breakpoints").AsInt(); ok && v > 0 {
		return v
	}
	return 4
}

func (m *Model) UnsupportedFeatures(proto string) []string {
	if m == nil || m.Map == nil {
		return nil
	}
	return m.Map.Get("protocol_overrides", proto, "unsupported").AsStringList()
}

func (m *Model) ProtocolFieldRenames(proto string) map[string]string {
	if m == nil || m.Map == nil {
		return nil
	}
	node := m.Map.Get("protocol_overrides", proto, "field_renames")
	if node == nil {
		return nil
	}
	mm := node.Map()
	if len(mm) == 0 {
		return nil
	}
	out := make(map[string]string, len(mm))
	for k, v := range mm {
		if s := v.AsString(); s != "" {
			out[k] = s
		}
	}
	return out
}

func (m *Model) ProtocolDefaults(proto string) map[string]any {
	if m == nil || m.Map == nil {
		return nil
	}
	node := m.Map.Get("protocol_overrides", proto, "defaults")
	if node == nil {
		return nil
	}
	v, _ := node.PlainValue().(map[string]any)
	return v
}

func (m *Model) ReasoningDisablePatch(proto string) map[string]any {
	if m == nil || m.Map == nil {
		return nil
	}
	node := m.Map.Get("protocol_overrides", proto, "reasoning_disable")
	if node == nil {
		return nil
	}
	v, _ := node.PlainValue().(map[string]any)
	return v
}

func (m *Model) ReasoningEffortOverride(proto string) (map[string]any, string) {
	if m == nil || m.Map == nil {
		return nil, ""
	}
	node := m.Map.Get("protocol_overrides", proto, "reasoning_effort")
	if node == nil {
		return nil, ""
	}
	raw, ok := node.PlainValue().(map[string]any)
	if !ok || len(raw) == 0 {
		return nil, ""
	}
	var effortPath string
	patch := make(map[string]any, len(raw))
	for k, v := range raw {
		if k == "effort_path" {
			if s, ok := v.(string); ok {
				effortPath = strings.TrimSpace(s)
			}
			continue
		}
		patch[k] = v
	}
	return patch, effortPath
}

var effortBudgetDefault = map[string]int{
	"none":    0,
	"minimal": 1024,
	"low":     2048,
	"medium":  5120,
	"high":    10240,
	"xhigh":   20480,
	"max":     32768,
}

var effortBudgetShare = map[string]float64{
	"none":    0,
	"minimal": 0.1,
	"low":     0.2,
	"medium":  0.5,
	"high":    0.8,
	"xhigh":   0.8,
	"max":     0.95,
}

// EffortToBudget converts an effort tier into a thinking token budget.
func (m *Model) EffortToBudget(effort string, maxOutput int) (int, string) {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if m != nil && m.HasReasoningControl("budget") && m.Map.Get("reasoning.budget") != nil {
		if maxOutput <= 0 {
			maxOutput = 8192
		}
		share, ok := effortBudgetShare[effort]
		if !ok {
			share = 0.5
		}
		budget := int(math.Round(float64(maxOutput) * share))
		minB, okMin := m.Map.Get("reasoning.budget.min").AsInt()
		if !okMin || minB <= 0 {
			minB = 1024
		}
		maxB, okMax := m.Map.Get("reasoning.budget.max").AsInt()
		if !okMax || maxB <= 0 {
			maxB = 64000
		}
		if budget < minB {
			budget = minB
		}
		if budget > maxB {
			budget = maxB
		}
		return budget, fmt.Sprintf("effort %s → budget %d (%d%% of max_output %d, clamped %d–%d)",
			effort, budget, int(share*100), maxOutput, minB, maxB)
	}
	if b, ok := effortBudgetDefault[effort]; ok {
		return b, fmt.Sprintf("effort %s → budget %d (approximate)", effort, b)
	}
	return 5120, fmt.Sprintf("effort %q unknown → fallback budget 5120", effort)
}

// BudgetToEffort approximates a thinking token budget as an effort tier.
func BudgetToEffort(budget int) string {
	switch {
	case budget <= 0:
		return "none"
	case budget <= 2048:
		return "low"
	case budget <= 8192:
		return "medium"
	case budget <= 16384:
		return "high"
	case budget <= 24576:
		return "xhigh"
	default:
		return "max"
	}
}

// ConversionWarnings emits C101/C102/C103/C104/C201 diagnostics for a protocol conversion.
func (c *Catalog) ConversionWarnings(fromProto, toProto string, model *Model, presentFeatures []string) []Warning {
	if c == nil {
		return nil
	}
	var out []Warning
	target := c.Protocols[toProto]
	if target != nil {
		for _, f := range presentFeatures {
			if !target.BindsFeature(f) {
				out = append(out, Warning{
					Code:     "C101",
					Severity: "info",
					Feature:  f,
					Message:  fmt.Sprintf("feature %q has no binding in %s and is not emitted", f, toProto),
				})
			}
		}
	}

	if model != nil {
		unsupported := model.UnsupportedFeatures(toProto)
		for _, f := range unsupported {
			if slices.Contains(presentFeatures, f) {
				out = append(out, Warning{
					Code:     "C201",
					Severity: "warning",
					Feature:  f,
					Message:  fmt.Sprintf("model %s does not support %q on %s; request may fail", model.ID, f, toProto),
				})
			}
		}
	}

	if fromProto != "" && fromProto != toProto && target != nil {
		source := c.Protocols[fromProto]
		filterByPresent := presentFeatures != nil
		for _, blk := range target.Convert {
			if blk.From != fromProto {
				continue
			}
			for _, e := range blk.Entries {
				if filterByPresent {
					bound := source.FieldBinding(e.Src)
					present := slices.Contains(presentFeatures, e.Src) || (bound != "" && slices.Contains(presentFeatures, bound))
					if !present {
						continue
					}
				}
				switch e.Kind {
				case "drop":
					reason := e.Attrs["reason"].AsString()
					if reason == "" {
						reason = "no equivalent"
					}
					out = append(out, Warning{
						Code:     "C102",
						Severity: "warning",
						Feature:  e.Src,
						Message:  fmt.Sprintf("dropped in %s → %s: %s", fromProto, toProto, reason),
					})
				case "lossy":
					out = append(out, Warning{
						Code:     "C103",
						Severity: "warning",
						Feature:  e.Src,
						Message:  fmt.Sprintf("lossy conversion: %s", e.Attrs["reason"].AsString()),
					})
				case "map":
					fid := e.Attrs["fidelity"].AsString()
					if fid != "" && fid != "exact" {
						out = append(out, Warning{
							Code:     "C104",
							Severity: "info",
							Feature:  e.Src,
							Message:  fmt.Sprintf("approximate mapping (%s) via %s: %s", fid, e.Attrs["strategy"].AsString(), e.Attrs["note"].AsString()),
						})
					}
				}
			}
		}
	}
	return out
}

// Validate runs structural and semantic checks across all protocols and models in the catalog.
func (c *Catalog) Validate() []Diagnostic {
	var diags []Diagnostic
	if c == nil {
		return diags
	}
	diags = append(diags, c.diagnostics...)
	add := func(code, sev, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: sev, Message: msg})
	}
	for _, id := range c.sortedIDs {
		m := c.Models[id]
		for _, p := range m.Protocols {
			if _, ok := c.Protocols[p]; !ok {
				add("E2002", "error", fmt.Sprintf("%s: undeclared protocol %q", id, p))
			}
		}
		if ctx, okC := m.Map.Get("limits.context").AsInt(); okC {
			if maxIn, okI := m.Map.Get("limits.max_input").AsInt(); okI && maxIn > ctx {
				add("E3006", "error", fmt.Sprintf("%s: max_input (%d) exceeds context (%d)", id, maxIn, ctx))
			}
		}
		if m.ReasoningDisableForbidden() && slices.Contains(m.ReasoningLevels(), "none") {
			add("E3007", "error", fmt.Sprintf("%s: reasoning.levels contains 'none' while disable is forbidden", id))
		}
		if m.SupportsExplicitCache() {
			if m.Map.Get("caching.explicit.kind").AsString() == "breakpoint" && m.Map.Get("caching.explicit.marker").AsString() == "" {
				add("E3005", "error", fmt.Sprintf("%s: explicit breakpoint caching requires a marker", id))
			}
		}
	}
	return diags
}
