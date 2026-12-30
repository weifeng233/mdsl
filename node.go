// Package mdsl implements the pure-Go parser, embedded model/protocol catalog,
// contract resolver, trace auditor, and capability explainer for MDSL
// (Model Service Description Language).
package mdsl

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

// RuleEntry represents one conditional rule branch inside a `t:"rules"` Node.
type RuleEntry struct {
	Match *Node `json:"match"`
	Body  *Node `json:"body"`
}

// Node is a typed scalar or composite value node in MDSL.
type Node struct {
	T    string `json:"t"`
	V    any    `json:"v"`
	Unit string `json:"unit,omitempty"`
	Cur  string `json:"cur,omitempty"`
}

// IsZero reports whether the node is nil or unset.
func (n *Node) IsZero() bool { return n == nil || n.T == "" }

// Map returns the child map when n is a map node.
func (n *Node) Map() map[string]*Node {
	if n == nil || n.T != "map" {
		return nil
	}
	if typed, ok := n.V.(map[string]*Node); ok {
		return typed
	}
	raw, ok := n.V.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]*Node, len(raw))
	for k, v := range raw {
		out[k] = coerceNode(v)
	}
	return out
}

// List returns the elements when n is a list node.
func (n *Node) List() []*Node {
	if n == nil || n.T != "list" {
		return nil
	}
	if typed, ok := n.V.([]*Node); ok {
		return typed
	}
	raw, ok := n.V.([]any)
	if !ok {
		return nil
	}
	out := make([]*Node, 0, len(raw))
	for _, item := range raw {
		out = append(out, coerceNode(item))
	}
	return out
}

// Rules decodes conditional rules from a `t:"rules"` node.
func (n *Node) Rules() []RuleEntry {
	if n == nil || n.T != "rules" {
		return nil
	}
	if typed, ok := n.V.([]RuleEntry); ok {
		return typed
	}
	raw, ok := n.V.([]any)
	if !ok {
		return nil
	}
	out := make([]RuleEntry, 0, len(raw))
	for _, it := range raw {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, RuleEntry{
			Match: coerceNode(m["match"]),
			Body:  coerceNode(m["body"]),
		})
	}
	return out
}

// Get navigates nested map nodes. A single key containing '.' is split on '.';
// passing multiple keys navigates each segment verbatim.
func (n *Node) Get(keys ...string) *Node {
	if n == nil || len(keys) == 0 {
		return nil
	}
	segs := keys
	if len(keys) == 1 && strings.Contains(keys[0], ".") {
		segs = strings.Split(keys[0], ".")
	}
	cur := n
	for _, seg := range segs {
		m := cur.Map()
		if m == nil {
			return nil
		}
		cur = m[seg]
		if cur == nil {
			return nil
		}
	}
	return cur
}

// AsString returns the string representation of scalar nodes (or empty string).
func (n *Node) AsString() string {
	if n == nil {
		return ""
	}
	switch v := n.V.(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%g", v)
	case int:
		return fmt.Sprintf("%d", v)
	case int64:
		return fmt.Sprintf("%d", v)
	case bool:
		if v {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

// AsInt returns the integer value for int/qty/float nodes.
func (n *Node) AsInt() (int, bool) {
	if n == nil {
		return 0, false
	}
	switch v := n.V.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	case int64:
		return int(v), true
	default:
		return 0, false
	}
}

// AsFloat returns the float64 value for numeric/money nodes.
func (n *Node) AsFloat() (float64, bool) {
	if n == nil {
		return 0, false
	}
	switch v := n.V.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}

// AsBool returns the boolean value for bool nodes.
func (n *Node) AsBool() (bool, bool) {
	if n == nil {
		return false, false
	}
	b, ok := n.V.(bool)
	return b, ok
}

// AsStringList returns all string/id elements from a list node, or a 1-element
// slice when the node itself is a non-empty string/id scalar.
func (n *Node) AsStringList() []string {
	if n == nil {
		return nil
	}
	if n.T == "list" {
		items := n.List()
		out := make([]string, 0, len(items))
		for _, it := range items {
			if s := it.AsString(); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if s := n.AsString(); s != "" {
		return []string{s}
	}
	return nil
}

// PlainValue recursively converts a typed Node into plain Go values (for JSON patching).
func (n *Node) PlainValue() any {
	if n == nil {
		return nil
	}
	switch n.T {
	case "map":
		m := n.Map()
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v.PlainValue()
		}
		return out
	case "list":
		l := n.List()
		out := make([]any, 0, len(l))
		for _, v := range l {
			out = append(out, v.PlainValue())
		}
		return out
	default:
		return n.V
	}
}

// Format renders a Node into concise human-readable text.
func (n *Node) Format() string {
	if n == nil || n.T == "" {
		return ""
	}
	switch n.T {
	case "str", "id":
		return n.AsString()
	case "bool":
		if b, ok := n.AsBool(); ok {
			if b {
				return "true"
			}
			return "false"
		}
	case "int":
		if v, ok := n.AsInt(); ok {
			return fmt.Sprintf("%d", v)
		}
	case "float":
		if v, ok := n.AsFloat(); ok {
			return fmt.Sprintf("%g", v)
		}
	case "qty":
		if v, ok := n.AsFloat(); ok {
			return fmt.Sprintf("%g%s", v, n.Unit)
		}
	case "money":
		if v, ok := n.AsFloat(); ok {
			if n.Cur != "" {
				return fmt.Sprintf("%g %s", v, n.Cur)
			}
			return fmt.Sprintf("$%g", v)
		}
	case "null":
		return "null"
	case "list":
		items := n.List()
		parts := make([]string, 0, len(items))
		for _, it := range items {
			parts = append(parts, it.Format())
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case "map":
		m := n.Map()
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+": "+m[k].Format())
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	b, _ := json.Marshal(n.V)
	return string(b)
}

func coerceNode(v any) *Node {
	if v == nil {
		return nil
	}
	if n, ok := v.(*Node); ok {
		return n
	}
	m, ok := v.(map[string]any)
	if !ok {
		return &Node{T: inferType(v), V: v}
	}
	if t, hasT := m["t"].(string); hasT {
		n := &Node{T: t, V: m["v"]}
		if u, ok := m["unit"].(string); ok {
			n.Unit = u
		}
		if c, ok := m["cur"].(string); ok {
			n.Cur = c
		}
		return n
	}
	nested := make(map[string]*Node, len(m))
	for k, val := range m {
		nested[k] = coerceNode(val)
	}
	return &Node{T: "map", V: nested}
}

func inferType(v any) string {
	switch v.(type) {
	case bool:
		return "bool"
	case float64, int, int64:
		return "float"
	case []any:
		return "list"
	default:
		return "str"
	}
}

// DeepMergeNode merges overlay onto base recursively for map nodes; lists and scalars replace.
func DeepMergeNode(base, over *Node) *Node {
	if base == nil {
		return over
	}
	if over == nil {
		return base
	}
	if base.T == "map" && over.T == "map" {
		bm := base.Map()
		om := over.Map()
		merged := make(map[string]*Node, len(bm)+len(om))
		for k, v := range bm {
			merged[k] = v
		}
		for k, v := range om {
			merged[k] = DeepMergeNode(merged[k], v)
		}
		return &Node{T: "map", V: merged}
	}
	return over
}

// stripMapKey returns a shallow copy of a map node excluding the named top-level key.
func stripMapKey(n *Node, dropKey string) *Node {
	if n == nil || n.T != "map" {
		return n
	}
	bm := n.Map()
	if _, exists := bm[dropKey]; !exists {
		return n
	}
	out := make(map[string]*Node, len(bm))
	for k, v := range bm {
		if k == dropKey {
			continue
		}
		out[k] = v
	}
	return &Node{T: "map", V: out}
}

// MergePlainMap recursively merges patch into dst without mutating patch.
func MergePlainMap(dst, patch map[string]any) {
	for k, v := range patch {
		if pm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				MergePlainMap(dm, pm)
				continue
			}
			cloned := make(map[string]any, len(pm))
			MergePlainMap(cloned, pm)
			dst[k] = cloned
			continue
		}
		dst[k] = v
	}
}

// SetDotPath writes val into dst along a dot-separated path (e.g. "output_config.effort").
func SetDotPath(dst map[string]any, path string, val any) {
	parts := strings.Split(strings.TrimSpace(path), ".")
	if len(parts) == 0 || parts[0] == "" {
		return
	}
	cur := dst
	for i := 0; i < len(parts)-1; i++ {
		seg := parts[i]
		next, ok := cur[seg].(map[string]any)
		if !ok || next == nil {
			next = map[string]any{}
			cur[seg] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = val
}
