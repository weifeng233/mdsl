package mdsl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// Diagnostic is a single MDSL validation or trace audit finding (E/W/P1xx-P4xx).
type Diagnostic struct {
	Code     string `json:"code"`
	Severity string `json:"severity"` // error | warning | info
	Turn     int    `json:"turn,omitempty"`
	Message  string `json:"message"`
}

// AuditReport summarizes an MDSL trace audit.
type AuditReport struct {
	Model       string       `json:"model"`
	MDSLID      string       `json:"mdsl_id,omitempty"`
	OK          bool         `json:"ok"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// TraceMessage represents a normalized message in an audited turn.
type TraceMessage struct {
	Role   string       `json:"role"`
	Blocks []TraceBlock `json:"blocks"`
}

// TraceBlock represents one content unit in a trace message.
type TraceBlock struct {
	Type      string `json:"type"` // text | thinking | tool_call | tool_result
	Text      string `json:"text,omitempty"`
	Signature string `json:"signature,omitempty"`
	Hash      string `json:"hash,omitempty"`
	Name      string `json:"name,omitempty"`
}

// TraceRequest is the normalized request view for MDSL plan auditing.
type TraceRequest struct {
	System           string         `json:"system,omitempty"`
	Messages         []TraceMessage `json:"messages"`
	ToolNames        []string       `json:"tool_names,omitempty"`
	MaxOutput        int            `json:"max_output,omitempty"`
	ReasoningEffort  string         `json:"reasoning_effort,omitempty"`
	ReasoningBudget  int            `json:"reasoning_budget,omitempty"`
	CacheBreakpoints int            `json:"cache_breakpoints,omitempty"`
	CacheKey         string         `json:"cache_key,omitempty"`
	Stream           bool           `json:"stream,omitempty"`
	TokensEst        int            `json:"tokens_est,omitempty"`
	EchoObserved     bool           `json:"echo_observed,omitempty"`
	EchoedUnits      int            `json:"echoed_units,omitempty"`
	EchoedHashes     []string       `json:"echoed_hashes,omitempty"`
}

// TraceResponse is the observed model response for one turn.
type TraceResponse struct {
	StopReason       string   `json:"stop_reason,omitempty"`
	HadToolCall      bool     `json:"had_tool_call,omitempty"`
	ReasoningUnits   int      `json:"reasoning_units,omitempty"`
	ReasoningHashes  []string `json:"reasoning_hashes,omitempty"`
	InputTokens      int      `json:"input_tokens,omitempty"`
	OutputTokens     int      `json:"output_tokens,omitempty"`
	CacheReadTokens  int      `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int      `json:"cache_write_tokens,omitempty"`
}

// TraceTurn pairs one outgoing request with its observed response.
type TraceTurn struct {
	TimeMS   int64         `json:"time_ms,omitempty"`
	Provider string        `json:"provider,omitempty"`
	Model    string        `json:"model,omitempty"`
	API      string        `json:"api,omitempty"`
	MDSLID   string        `json:"mdsl_id,omitempty"`
	Request  TraceRequest  `json:"request"`
	Response TraceResponse `json:"response"`
}

// HashReasoning produces a deterministic SHA-256 hash of a reasoning block's
// verbatim payload so round-trip fidelity (P303) can be audited offline.
func HashReasoning(text, signature, opaque string) string {
	h := sha256.New()
	h.Write([]byte(text))
	h.Write([]byte{0})
	h.Write([]byte(signature))
	h.Write([]byte{0})
	h.Write([]byte(opaque))
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Audit runs the pure-Go MDSL plan checker (P1xx budget, P2xx caching,
// P3xx reasoning echo, P4xx feature support) across a sequence of turns.
func Audit(c Contract, turns []TraceTurn) AuditReport {
	var diags []Diagnostic
	add := func(code, sev string, turn int, msg string) {
		diags = append(diags, Diagnostic{Code: code, Severity: sev, Turn: turn, Message: msg})
	}

	var prev *TraceTurn
	var prevSettingsFP, prevToolsFP, prevFullFP string

	for i := range turns {
		t := &turns[i]
		req := t.Request
		res := t.Response

		est := req.TokensEst
		if est <= 0 {
			est = estimateTraceTokens(req)
		}
		if c.ContextWindow > 0 && est+req.MaxOutput > c.ContextWindow {
			add("P101", "error", i, fmt.Sprintf("context budget exceeded: est %d + max_output %d > context %d", est, req.MaxOutput, c.ContextWindow))
		} else if c.MaxInput > 0 && est > c.MaxInput {
			add("P102", "warning", i, fmt.Sprintf("estimated input %d exceeds max_input %d", est, c.MaxInput))
		}
		if isTruncatedStop(res.StopReason) {
			add("P103", "warning", i, fmt.Sprintf("response truncated at output limit (%s)", res.StopReason))
		}

		settingsFP := hashJSON(struct {
			Effort string
			Budget int
		}{req.ReasoningEffort, req.ReasoningBudget})
		toolsFP := hashJSON(struct {
			System string
			Tools  []string
		}{req.System, req.ToolNames})
		fullFP := hashJSON(struct {
			Settings string
			Tools    string
			Msgs     []TraceMessage
		}{settingsFP, toolsFP, req.Messages})

		if prev != nil {
			if fullFP == prevFullFP {
				add("P200", "info", i, "identical request: full prefix cache hit expected")
			} else if settingsFP != prevSettingsFP {
				add("P201", "warning", i, "cache miss predicted: settings_changed (reasoning effort/budget participates in prefix)")
			} else if toolsFP != prevToolsFP {
				add("P201", "warning", i, "cache miss predicted: tools_changed or system_changed")
			} else if isMessagePrefix(prev.Request.Messages, req.Messages) {
				add("P200", "info", i, "append-only growth: prefix cache hit expected")
			} else {
				add("P201", "warning", i, "cache miss predicted: input_changed (history prefix mutated)")
			}
		}

		if c.Caching.Mode == "explicit" && req.CacheBreakpoints < 1 {
			add("P202", "warning", i, "model requires explicit cache markers but request has no breakpoints")
		}
		if c.Caching.MaxBreakpoints > 0 && req.CacheBreakpoints > c.Caching.MaxBreakpoints {
			add("P203", "error", i, fmt.Sprintf("breakpoints %d exceed model max %d", req.CacheBreakpoints, c.Caching.MaxBreakpoints))
		}
		if c.Caching.MinPrefix > 0 && est < c.Caching.MinPrefix {
			add("P204", "info", i, fmt.Sprintf("prefix %d below minimum cacheable %d", est, c.Caching.MinPrefix))
		}
		if prev != nil && prev.Response.CacheWriteTokens > 0 && res.CacheReadTokens == 0 && isMessagePrefix(prev.Request.Messages, req.Messages) && settingsFP == prevSettingsFP && toolsFP == prevToolsFP {
			add("P205", "warning", i, "cache written on previous turn but 0 tokens read on this turn")
		}

		hasTools := len(req.ToolNames) > 0
		prevHadCall := prev != nil && prev.Response.HadToolCall
		hasToolMsgs := hasRole(req.Messages, "tool")
		echoDec := c.ResolveEcho(hasTools, prevHadCall, hasToolMsgs)

		echoedUnits := req.EchoedUnits
		echoedHashes := req.EchoedHashes
		if !req.EchoObserved && echoedUnits == 0 && len(echoedHashes) == 0 {
			echoedUnits, echoedHashes = extractEchoedReasoning(req.Messages)
		}

		if prev != nil && prev.Response.HadToolCall && echoDec.Rule == "mandatory" {
			if echoedUnits < prev.Response.ReasoningUnits {
				add("P301", "error", i, fmt.Sprintf("missing mandatory reasoning echo: %d unit(s) from turn %d must round-trip verbatim (got %d)",
					prev.Response.ReasoningUnits, i-1, echoedUnits))
			}
		}
		if echoDec.Rule == "ignored" && echoedUnits > 0 {
			add("P302", "info", i, fmt.Sprintf("request echoes %d reasoning unit(s) that this model ignores in this scenario", echoedUnits))
		}
		if prev != nil && len(prev.Response.ReasoningHashes) > 0 && len(echoedHashes) > 0 && echoDec.Rule == "mandatory" {
			for _, wantH := range prev.Response.ReasoningHashes {
				if wantH == "" {
					continue
				}
				found := false
				for _, gotH := range echoedHashes {
					if gotH == wantH {
						found = true
						break
					}
				}
				if !found {
					add("P303", "error", i, "echoed reasoning unit differs from produced unit (verbatim round-trip required)")
					break
				}
			}
		}
		if c.Echo.PrefixBinding == "enforced" && echoedUnits > 0 && prev != nil {
			if req.System != prev.Request.System || toolsFP != prevToolsFP {
				add("P304", "error", i, "signature prefix binding violated: system/tools changed after signed reasoning blocks")
			}
		}
		if (req.ReasoningEffort == "none" || req.ReasoningEffort == "off") && c.Reasoning.Supported && !c.Reasoning.DisableAllowed {
			add("P305", "error", i, "request disables reasoning but model forbids it (HTTP 400 upstream)")
		}
		if req.ReasoningBudget > 0 && req.MaxOutput > 0 && req.ReasoningBudget >= req.MaxOutput {
			add("P306", "error", i, fmt.Sprintf("reasoning budget %d must be < max_output %d", req.ReasoningBudget, req.MaxOutput))
		}

		for _, feat := range requestFeatures(req) {
			if c.UnsupportedFeatures[feat] {
				add("P401", "error", i, fmt.Sprintf("request uses feature %q which this model does not support", feat))
			}
		}

		prev = t
		prevSettingsFP = settingsFP
		prevToolsFP = toolsFP
		prevFullFP = fullFP
	}

	ok := true
	for _, d := range diags {
		if d.Severity == "error" {
			ok = false
			break
		}
	}
	return AuditReport{
		Model:       c.ModelRef,
		MDSLID:      c.MDSLID,
		OK:          ok,
		Diagnostics: diags,
	}
}

// Explain formats a human-readable capability card for a resolved Contract.
func Explain(c Contract) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", c.ModelRef)
	if c.MDSLID != "" {
		fmt.Fprintf(&b, "MDSL contract: %s (ir v%s)\n", c.MDSLID, c.MDSLVersion)
	} else {
		fmt.Fprintf(&b, "MDSL contract: fallback defaults (no exact MDSL entry; ir v%s)\n", c.MDSLVersion)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "- vendor: %s", c.Vendor)
	if c.Family != "" {
		fmt.Fprintf(&b, "  family: %s", c.Family)
	}
	b.WriteString("\n")
	if len(c.Protocols) > 0 {
		fmt.Fprintf(&b, "- protocols: %s\n", strings.Join(c.Protocols, ", "))
	}

	b.WriteString("\n## Limits\n")
	fmt.Fprintf(&b, "- context_window: %d tokens\n", c.ContextWindow)
	if c.MaxInput > 0 {
		fmt.Fprintf(&b, "- max_input: %d tokens\n", c.MaxInput)
	}
	fmt.Fprintf(&b, "- max_output: %d tokens\n", c.MaxOutput)

	b.WriteString("\n## Reasoning\n")
	if !c.Reasoning.Supported {
		b.WriteString("- supported: false\n")
	} else {
		fmt.Fprintf(&b, "- control: %s\n", c.Reasoning.Control)
		if len(c.Reasoning.Levels) > 0 {
			fmt.Fprintf(&b, "- levels: [%s]\n", strings.Join(c.Reasoning.Levels, ", "))
		}
		if c.Reasoning.DefaultLevel != "" {
			fmt.Fprintf(&b, "- default_level: %s\n", c.Reasoning.DefaultLevel)
		}
		fmt.Fprintf(&b, "- disable_allowed: %t\n", c.Reasoning.DisableAllowed)
		if c.Reasoning.BudgetMin > 0 || c.Reasoning.BudgetMax > 0 {
			fmt.Fprintf(&b, "- budget_range: %d..%d tokens\n", c.Reasoning.BudgetMin, c.Reasoning.BudgetMax)
		}
	}

	b.WriteString("\n## Caching\n")
	if c.Caching.Mode == "" || c.Caching.Mode == "none" {
		b.WriteString("- mode: none\n")
	} else {
		fmt.Fprintf(&b, "- mode: %s\n", c.Caching.Mode)
		if c.Caching.MinPrefix > 0 {
			fmt.Fprintf(&b, "- min_prefix: %d tokens\n", c.Caching.MinPrefix)
		}
		if c.Caching.ExplicitKind != "" {
			fmt.Fprintf(&b, "- explicit: kind=%s marker=%s max_breakpoints=%d\n", c.Caching.ExplicitKind, c.Caching.Marker, c.Caching.MaxBreakpoints)
		}
		if len(c.Caching.TTLs) > 0 {
			fmt.Fprintf(&b, "- ttl: [%s]\n", strings.Join(c.Caching.TTLs, ", "))
		}
		if c.Caching.CacheKeyField != "" {
			fmt.Fprintf(&b, "- cache_key_field: %s\n", c.Caching.CacheKeyField)
		}
	}

	b.WriteString("\n## Echo (Reasoning Round-Trip)\n")
	if c.Echo.Unit == "" {
		b.WriteString("- unit: none\n")
	} else {
		fmt.Fprintf(&b, "- unit: %s\n", c.Echo.Unit)
		if c.Echo.Signature != "" {
			fmt.Fprintf(&b, "- signature: %s\n", c.Echo.Signature)
		}
		if c.Echo.PrefixBinding != "" {
			fmt.Fprintf(&b, "- prefix_binding: %s\n", c.Echo.PrefixBinding)
		}
		fmt.Fprintf(&b, "- verbatim: %t\n", c.Echo.Verbatim)
		if len(c.Echo.Branches) > 0 {
			for _, br := range c.Echo.Branches {
				when := br.When
				if when == "" {
					when = "always"
				}
				fmt.Fprintf(&b, "- when(%s): rule=%s scope=%s\n", when, br.Rule, br.Scope)
			}
		} else {
			fmt.Fprintf(&b, "- rule: %s (when=%s, scope=%s)\n", c.Echo.Rule, c.Echo.When, c.Echo.Scope)
		}
	}
	return b.String()
}

func estimateTraceTokens(req TraceRequest) int {
	chars := len(req.System)
	for _, m := range req.Messages {
		for _, blk := range m.Blocks {
			chars += len(blk.Text) + len(blk.Signature) + len(blk.Name) + 16
		}
	}
	chars += len(req.ToolNames) * 120
	return (chars + 3) / 4
}

func isTruncatedStop(reason string) bool {
	switch strings.ToLower(reason) {
	case "length", "max_tokens", "incomplete", "model_context_window_exceeded":
		return true
	default:
		return false
	}
}

func hasRole(msgs []TraceMessage, role string) bool {
	for _, m := range msgs {
		if m.Role == role {
			return true
		}
	}
	return false
}

func extractEchoedReasoning(msgs []TraceMessage) (int, []string) {
	var hashes []string
	count := 0
	for _, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		for _, blk := range m.Blocks {
			if blk.Type == "thinking" {
				count++
				if blk.Hash != "" {
					hashes = append(hashes, blk.Hash)
				}
			}
		}
	}
	return count, hashes
}

func isMessagePrefix(prev, cur []TraceMessage) bool {
	if len(prev) > len(cur) {
		return false
	}
	return hashJSON(prev) == hashJSON(cur[:len(prev)])
}

func requestFeatures(req TraceRequest) []string {
	var out []string
	if req.MaxOutput > 0 {
		out = append(out, "limits.max_output")
	}
	if req.ReasoningEffort != "" {
		out = append(out, "reasoning.effort")
	}
	if req.ReasoningBudget > 0 {
		out = append(out, "reasoning.enabled")
	}
	if len(req.ToolNames) > 0 {
		out = append(out, "tools.functions")
	}
	if req.CacheBreakpoints > 0 {
		out = append(out, "cache.breakpoint")
	}
	if req.CacheKey != "" {
		out = append(out, "cache.key")
	}
	if req.Stream {
		out = append(out, "io.stream")
	}
	return out
}

func hashJSON(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
