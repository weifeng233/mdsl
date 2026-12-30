package mdsl

import (
	"fmt"
	"slices"
	"strings"
)

// ModelMeta supplies minimal caller-side model identity and fallback limits
// when resolving a runtime Contract from a Catalog.
type ModelMeta struct {
	Provider      string
	ID            string
	API           string // openai-completions | openai-responses | anthropic-messages | google-generative-ai
	ContextWindow int
	MaxOutput     int
}

// ReasoningSpec describes how a model accepts reasoning / thinking controls.
type ReasoningSpec struct {
	Supported      bool              // whether model supports reasoning
	Control        string            // effort | budget | level | toggle | adaptive | none
	Controls       []string          // all declared MDSL reasoning controls (e.g. [toggle, effort])
	Levels         []string          // supported effort/level names
	LevelMapping   map[string]string // MDSL reasoning.level_mapping (e.g. medium -> high)
	DefaultLevel   string
	DisableAllowed bool // false when disable: forbidden
	HasBudget      bool // true when model supports token budget control
	BudgetMin      int
	BudgetMax      int
	Adaptive       bool
	ThinkingFormat string
}

// HasControl reports whether the model declares the given reasoning control paradigm.
func (r ReasoningSpec) HasControl(ctrl string) bool {
	return r.Control == ctrl || slices.Contains(r.Controls, ctrl)
}

// CachingSpec describes a model's prompt caching contract.
type CachingSpec struct {
	Mode           string // implicit | explicit | both | auto | none
	MinPrefix      int
	ExplicitKind   string // breakpoint | resource | ""
	Marker         string // e.g. "cache_control" or "prompt_cache_breakpoint"
	MaxBreakpoints int
	TTLs           []string
	CacheKeyField  string // e.g. "prompt_cache_key"
}

// EchoRuleBranch represents one conditional reasoning echo rule.
type EchoRuleBranch struct {
	When  string // any_turn | tool_use_turn | last_user_message_had_function_call | function_calling | no_tools | ...
	Rule  string // mandatory | recommended | optional | ignored | forbidden | none
	Scope string // since_last_user_message | last_assistant_turn | all_history | current_turn_only | none
}

// EchoSpec describes reasoning round-trip (echo) obligations.
type EchoSpec struct {
	Unit          string // reasoning_item | thinking_block | reasoning_content | thought_part | ""
	Rule          string // default rule
	When          string // default when
	Scope         string // default scope
	Signature     string // encrypted_content | signature | thought_signature | none
	PrefixBinding string // enforced | optional | none
	Verbatim      bool
	State         string // stateless | server_state | hybrid
	Branches      []EchoRuleBranch
}

// Contract is the resolved runtime protocol contract for one model.
type Contract struct {
	ModelRef            string // provider/id
	MDSLID              string // matched MDSL contract ID, empty if fallback-only
	MDSLVersion         string
	Vendor              string
	Family              string
	Doc                 string
	Protocols           []string
	ContextWindow       int
	MaxInput            int
	MaxOutput           int
	Reasoning           ReasoningSpec
	Caching             CachingSpec
	Echo                EchoSpec
	UnsupportedFeatures map[string]bool
	BoundFeatures       map[string]bool
}

// EchoDecision is the concrete echo obligation for a specific request turn.
type EchoDecision struct {
	Unit          string
	Rule          string // mandatory | recommended | optional | ignored | forbidden | none
	Scope         string // since_last_user_message | last_assistant_turn | all_history | current_turn_only | none
	Signature     string
	PrefixBinding string
	Verbatim      bool
}

// ShouldEcho reports whether reasoning blocks should be included in outgoing requests.
func (d EchoDecision) ShouldEcho() bool {
	return d.Rule == "mandatory" || d.Rule == "recommended" || d.Rule == "optional"
}

// ResolveContract builds a runtime Contract by combining Catalog facts with ModelMeta defaults.
func ResolveContract(cat *Catalog, meta ModelMeta) Contract {
	ref := meta.ID
	if meta.Provider != "" && !strings.HasPrefix(meta.ID, meta.Provider+"/") {
		ref = meta.Provider + "/" + meta.ID
	}
	c := Contract{
		ModelRef:            ref,
		Vendor:              meta.Provider,
		ContextWindow:       meta.ContextWindow,
		MaxOutput:           meta.MaxOutput,
		UnsupportedFeatures: map[string]bool{},
		BoundFeatures:       map[string]bool{},
	}
	c.Reasoning.DisableAllowed = true
	if cat != nil {
		c.MDSLVersion = cat.Version
	}

	seedAPIDefaults(&c, meta.API)

	if cat != nil {
		if entry, ok := cat.Lookup(meta.Provider, meta.ID); ok {
			applyModelEntry(&c, cat, entry, meta.API)
		} else if protoName := apiToProtocol(meta.API); protoName != "" {
			c.Protocols = []string{protoName}
			c.BoundFeatures = cat.ProtocolBindings(protoName)
		}
	}

	if c.MaxOutput <= 0 {
		c.MaxOutput = 4096
	}
	return c
}

// ResolveEcho evaluates the contract's echo rules for the current turn.
func (c Contract) ResolveEcho(hasTools, prevHadToolCall, hasToolMessages bool) EchoDecision {
	d := EchoDecision{
		Unit:          c.Echo.Unit,
		Rule:          c.Echo.Rule,
		Scope:         c.Echo.Scope,
		Signature:     c.Echo.Signature,
		PrefixBinding: c.Echo.PrefixBinding,
		Verbatim:      c.Echo.Verbatim,
	}
	if d.Rule == "" {
		d.Rule = "none"
	}
	if d.Scope == "" {
		d.Scope = "none"
	}

	if len(c.Echo.Branches) > 0 {
		matchedSpecific := false
		for _, b := range c.Echo.Branches {
			if matchEchoCondition(b.When, hasTools, prevHadToolCall, hasToolMessages) {
				isGeneric := b.When == "" || b.When == "any_turn"
				if !matchedSpecific || !isGeneric {
					if b.Rule != "" {
						d.Rule = b.Rule
					}
					if b.Scope != "" {
						d.Scope = b.Scope
					}
					if !isGeneric {
						matchedSpecific = true
					}
				}
			}
		}
	} else if c.Echo.When != "" && !matchEchoCondition(c.Echo.When, hasTools, prevHadToolCall, hasToolMessages) {
		if c.Echo.Rule == "mandatory" && (c.Echo.When == "tool_use_turn" || c.Echo.When == "last_user_message_had_function_call" || c.Echo.When == "function_calling") {
			if !hasTools && !prevHadToolCall && !hasToolMessages {
				d.Rule = "recommended"
			}
		}
	}
	return d
}

// ValidateThinking checks whether a requested thinking level and max output
// token budget are valid under this contract, returning normalized parameters.
func (c Contract) ValidateThinking(level string, maxTokens int) (normalizedLevel string, budget int, err error) {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		return "", 0, nil
	}
	if level == "off" || level == "none" {
		if c.Reasoning.Supported && !c.Reasoning.DisableAllowed {
			return "", 0, fmt.Errorf("mdsl[P305]: model %s forbids disabling reasoning", c.ModelRef)
		}
		return "none", 0, nil
	}
	if !c.Reasoning.Supported {
		return "", 0, fmt.Errorf("mdsl[P401]: model %s does not support reasoning", c.ModelRef)
	}
	if mapped, ok := c.Reasoning.LevelMapping[level]; ok && mapped != "" && mapped != "none" {
		normalizedLevel = mapped
	} else if len(c.Reasoning.Levels) > 0 && !slices.Contains(c.Reasoning.Levels, level) {
		normalizedLevel = clampLevel(level, c.Reasoning.Levels)
	} else {
		normalizedLevel = level
	}
	if c.Reasoning.HasBudget || c.Reasoning.Control == "budget" {
		budget = levelToBudget(normalizedLevel, maxTokens, c.Reasoning.BudgetMin, c.Reasoning.BudgetMax)
		if c.Reasoning.Control == "budget" && maxTokens > 0 && budget >= maxTokens {
			budget = maxTokens - 1
			if budget < 1 {
				return "", 0, fmt.Errorf("mdsl[P306]: max_tokens (%d) too small for reasoning budget", maxTokens)
			}
		}
	}
	return normalizedLevel, budget, nil
}

func clampLevel(want string, allowed []string) string {
	order := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	wantIdx := slices.Index(order, want)
	if wantIdx < 0 {
		if len(allowed) > 0 {
			return allowed[len(allowed)-1]
		}
		return want
	}
	best := allowed[0]
	bestDist := 999
	for _, a := range allowed {
		idx := slices.Index(order, strings.ToLower(a))
		if idx < 0 {
			continue
		}
		dist := idx - wantIdx
		if dist < 0 {
			dist = -dist
		}
		if dist < bestDist || (dist == bestDist && idx > slices.Index(order, strings.ToLower(best))) {
			bestDist = dist
			best = a
		}
	}
	return best
}

func levelToBudget(level string, maxTokens, minB, maxB int) int {
	var b int
	switch level {
	case "minimal":
		b = 1024
	case "low":
		b = 2048
	case "medium":
		b = 8192
	case "high":
		b = 16384
	case "xhigh", "max":
		b = 32768
	default:
		b = 4096
	}
	if minB > 0 && b < minB {
		b = minB
	}
	if maxB > 0 && b > maxB {
		b = maxB
	}
	if maxTokens > 1024 && b >= maxTokens {
		b = maxTokens * 3 / 4
		if minB > 0 && b < minB && minB < maxTokens {
			b = minB
		}
	}
	return b
}

func matchEchoCondition(cond string, hasTools, prevHadToolCall, hasToolMessages bool) bool {
	cond = strings.TrimSpace(cond)
	if cond == "" || cond == "any_turn" {
		return true
	}
	if strings.Contains(cond, "&&") {
		for _, part := range strings.Split(cond, "&&") {
			if !matchEchoCondition(part, hasTools, prevHadToolCall, hasToolMessages) {
				return false
			}
		}
		return true
	}
	if strings.Contains(cond, "||") {
		for _, part := range strings.Split(cond, "||") {
			if matchEchoCondition(part, hasTools, prevHadToolCall, hasToolMessages) {
				return true
			}
		}
		return false
	}
	switch cond {
	case "tool_use_turn", "last_user_message_had_function_call":
		return prevHadToolCall || hasToolMessages
	case "function_calling", "tools_present", "any_tools":
		return hasTools || prevHadToolCall || hasToolMessages
	case "no_tools", "plain_chat":
		return !hasTools && !prevHadToolCall && !hasToolMessages
	case "stateless":
		return true
	case "stateful":
		return false
	default:
		return false
	}
}

func seedAPIDefaults(c *Contract, api string) {
	switch api {
	case "anthropic-messages":
		c.Caching = CachingSpec{
			Mode:           "explicit",
			MinPrefix:      1024,
			ExplicitKind:   "breakpoint",
			Marker:         "cache_control",
			MaxBreakpoints: 4,
			TTLs:           []string{"5m", "1h"},
		}
	case "openai-responses":
		c.Caching = CachingSpec{
			Mode:          "implicit",
			MinPrefix:     1024,
			CacheKeyField: "prompt_cache_key",
		}
	case "openai-completions":
		c.Caching = CachingSpec{
			Mode:      "implicit",
			MinPrefix: 64,
		}
	case "google-generative-ai":
		c.Caching = CachingSpec{
			Mode:      "implicit",
			MinPrefix: 1024,
		}
	}
}

func applyModelEntry(c *Contract, cat *Catalog, entry *Model, api string) {
	if entry == nil {
		return
	}
	c.MDSLID = entry.ID
	if d := entry.Map.Get("doc").AsString(); d != "" {
		c.Doc = d
	} else {
		c.Doc = entry.Doc
	}
	c.Protocols = slices.Clone(entry.Protocols)
	if v := entry.Map.Get("vendor").AsString(); v != "" {
		c.Vendor = v
	}
	if f := entry.Map.Get("family").AsString(); f != "" {
		c.Family = f
	}

	if ctxWin, ok := entry.Map.Get("limits", "context").AsInt(); ok && c.ContextWindow <= 0 {
		c.ContextWindow = ctxWin
	}
	if maxIn, ok := entry.Map.Get("limits", "max_input").AsInt(); ok && maxIn > 0 {
		c.MaxInput = maxIn
	}
	if maxOut, ok := entry.Map.Get("limits", "max_output").AsInt(); ok && c.MaxOutput <= 0 {
		c.MaxOutput = maxOut
	}

	if r := entry.Map.Get("reasoning"); !r.IsZero() {
		ctrls := r.Get("control").AsStringList()
		ctrl := ""
		if len(ctrls) == 1 {
			ctrl = ctrls[0]
		} else if len(ctrls) > 1 {
			ctrl = ctrls[0]
			for _, cand := range []string{"adaptive", "effort", "budget", "level", "toggle"} {
				if slices.Contains(ctrls, cand) {
					ctrl = cand
					break
				}
			}
		}
		if ctrl == "none" {
			c.Reasoning.Supported = false
			c.Reasoning.Control = "none"
			c.Reasoning.Controls = ctrls
			c.Reasoning.HasBudget = false
		} else if ctrl != "" {
			c.Reasoning.Supported = true
			c.Reasoning.Control = ctrl
			c.Reasoning.Controls = ctrls
			if ctrl == "adaptive" {
				c.Reasoning.Adaptive = true
			}
			c.Reasoning.HasBudget = slices.Contains(ctrls, "budget")
		}
		if bNode := r.Get("budget"); !bNode.IsZero() {
			if bNode.T == "null" || bNode.AsString() == "null" {
				c.Reasoning.HasBudget = false
			} else {
				c.Reasoning.HasBudget = true
			}
		}
		if levels := r.Get("levels").AsStringList(); len(levels) > 0 {
			c.Reasoning.Levels = levels
		}
		if lm := r.Get("level_mapping").Map(); len(lm) > 0 {
			mapping := make(map[string]string, len(lm))
			for k, v := range lm {
				if sv := strings.ToLower(strings.TrimSpace(v.AsString())); sv != "" && sv != "null" {
					mapping[strings.ToLower(strings.TrimSpace(k))] = sv
				}
			}
			if len(mapping) > 0 {
				c.Reasoning.LevelMapping = mapping
			}
		}
		if def := r.Get("default_level").AsString(); def != "" {
			c.Reasoning.DefaultLevel = def
		}
		if dis := r.Get("disable").AsString(); dis == "forbidden" {
			c.Reasoning.DisableAllowed = false
		} else if dis != "" {
			c.Reasoning.DisableAllowed = true
		}
		if bmin, ok := r.Get("budget", "min").AsInt(); ok {
			c.Reasoning.BudgetMin = bmin
		}
		if bmax, ok := r.Get("budget", "max").AsInt(); ok {
			c.Reasoning.BudgetMax = bmax
		}
		if bmin, ok := r.Get("budget_min").AsInt(); ok {
			c.Reasoning.BudgetMin = bmin
		}
		if bmax, ok := r.Get("budget_max").AsInt(); ok {
			c.Reasoning.BudgetMax = bmax
		}
	}

	if cache := entry.Map.Get("caching"); !cache.IsZero() {
		if mode := cache.Get("mode").AsString(); mode != "" {
			c.Caching.Mode = mode
		}
		if minP, ok := cache.Get("implicit", "min_prefix").AsInt(); ok {
			c.Caching.MinPrefix = minP
		} else if minP, ok := cache.Get("min_cacheable").AsInt(); ok {
			c.Caching.MinPrefix = minP
		}
		if exp := cache.Get("explicit"); !exp.IsZero() {
			if k := exp.Get("kind").AsString(); k != "" {
				c.Caching.ExplicitKind = k
			}
			if marker := exp.Get("marker").AsString(); marker != "" {
				c.Caching.Marker = marker
			}
			if maxBP, ok := exp.Get("max_breakpoints").AsInt(); ok {
				c.Caching.MaxBreakpoints = maxBP
			}
			if ttls := exp.Get("ttl").AsStringList(); len(ttls) > 0 {
				c.Caching.TTLs = ttls
			}
		}
	}

	if echo := entry.Map.Get("echo"); !echo.IsZero() {
		if u := echo.Get("unit").AsString(); u != "" {
			c.Echo.Unit = u
		}
		if rule := echo.Get("rule").AsString(); rule != "" {
			c.Echo.Rule = rule
		}
		if when := echo.Get("when").AsString(); when != "" {
			c.Echo.When = when
		}
		if scope := echo.Get("scope").AsString(); scope != "" {
			c.Echo.Scope = scope
		}
		if sig := echo.Get("signature").AsString(); sig != "" {
			c.Echo.Signature = sig
		}
		if pb := echo.Get("prefix_binding").AsString(); pb != "" {
			c.Echo.PrefixBinding = pb
		}
		if vb, ok := echo.Get("echo_must_be_verbatim").AsBool(); ok {
			c.Echo.Verbatim = vb
		}
		if st := echo.Get("state").AsString(); st != "" {
			c.Echo.State = st
		}
		if rules := echo.Get("rules").Rules(); len(rules) > 0 {
			branches := make([]EchoRuleBranch, 0, len(rules))
			for _, re := range rules {
				var br EchoRuleBranch
				if re.Match != nil {
					br.When = re.Match.Format()
				}
				if re.Body != nil {
					br.Rule = re.Body.Get("rule").AsString()
					br.Scope = re.Body.Get("scope").AsString()
					if br.When == "" {
						br.When = re.Body.Get("when").AsString()
					}
				}
				branches = append(branches, br)
			}
			c.Echo.Branches = branches
		}
	}

	targetProto := apiToProtocol(api)
	for _, p := range entry.Protocols {
		if targetProto != "" && p != targetProto {
			continue
		}
		for feat := range cat.ProtocolBindings(p) {
			c.BoundFeatures[feat] = true
		}
	}
	if len(c.BoundFeatures) == 0 {
		for _, p := range entry.Protocols {
			for feat := range cat.ProtocolBindings(p) {
				c.BoundFeatures[feat] = true
			}
		}
	}
	if overrides := entry.Map.Get("protocol_overrides").Map(); overrides != nil {
		for p, ov := range overrides {
			if targetProto != "" && p != targetProto {
				continue
			}
			for _, feat := range ov.Get("unsupported").AsStringList() {
				c.UnsupportedFeatures[feat] = true
			}
		}
	}
}

func apiToProtocol(api string) string {
	switch api {
	case "openai-completions":
		return ProtoOpenAIChat
	case "openai-responses":
		return ProtoOpenAIResponses
	case "anthropic-messages":
		return ProtoAnthropic
	case "google-generative-ai":
		return ProtoGemini
	default:
		return ""
	}
}
