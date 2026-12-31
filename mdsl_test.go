package mdsl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadEmbeddedAndValidate(t *testing.T) {
	cat, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	if len(cat.Protocols) != 4 {
		t.Fatalf("expected 4 embedded protocols, got %d (%v)", len(cat.Protocols), cat.ProtocolIDs())
	}
	if len(cat.Models) != 24 {
		t.Fatalf("expected 24 embedded models, got %d (%v)", len(cat.Models), cat.ModelIDs())
	}
	for _, proto := range cat.Protocols {
		if len(proto.Convert) != 3 {
			t.Fatalf("protocol %s expected 3 convert blocks, got %d", proto.Name, len(proto.Convert))
		}
	}
	if diags := cat.Validate(); len(diags) > 0 {
		t.Fatalf("embedded catalog validation failed: %+v", diags)
	}

	if !cat.Protocols[ProtoOpenAIChat].BindsFeature("limits.max_output") {
		t.Fatal("expected OpenAIChatCompletions to bind limits.max_output")
	}
	if !cat.Protocols[ProtoOpenAIResponses].BindsFeature("reasoning.effort") {
		t.Fatal("expected OpenAIResponses to bind reasoning.effort")
	}
	if cat.Protocols[ProtoAnthropic].BindsFeature("sampling.seed") {
		t.Fatal("expected AnthropicMessages NOT to bind sampling.seed")
	}
}

func TestInheritanceDoesNotLeakAliases(t *testing.T) {
	cat, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	if m := cat.FindModel("minimax-m4"); m == nil || m.ID != "minimax/MiniMax-M4" {
		t.Fatalf("expected minimax-m4 -> minimax/MiniMax-M4, got %+v", m)
	}
	if m := cat.FindModel("gemini-4-argon"); m == nil || m.ID != "google/gemini-4-carbon" {
		t.Fatalf("expected gemini-4-argon -> google/gemini-4-carbon, got %+v", m)
	}
	if m := cat.FindModel("google/gemini-2.5-flash-lite"); m != nil {
		t.Fatalf("expected removed alias gemini-2.5-flash-lite not to match, got %+v", m)
	}
}

func TestFindModelAndMultiSegmentPaths(t *testing.T) {
	cat, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	cases := map[string]string{
		"claude-opus-5-6":                                "anthropic/claude-opus-5-6",
		"accounts/fireworks/models/kimi-k3p2-flash":      "moonshot/kimi-k3-2-flash",
		"accounts/fireworks/models/kimi-k3p1-pro":        "moonshot/kimi-k3-1-pro",
		"accounts/fireworks/models/glm-5p3-flash":        "zhipu/glm-5-3-flash",
		"accounts/fireworks/models/minimax-m4":           "minimax/MiniMax-M4",
		"accounts/fireworks/models/minimax-m3p1-flash":   "minimax/MiniMax-M3-1-Flash",
		"glm-5.4":                                        "zhipu/glm-5-4",
		"qwen4-max":                                      "alibaba/qwen4-max",
		"qwen3.8-flash":                                  "alibaba/qwen3-8-flash",
		"deepseek/deepseek-v4.1-flash-1214":              "deepseek/deepseek-flash",
		"openai/gpt-6-3-astra":                           "openai/gpt-6-3-astra",
	}
	for in, want := range cases {
		m := cat.FindModel(in)
		if m == nil || m.ID != want {
			t.Fatalf("FindModel(%q) = %+v, want %s", in, m, want)
		}
	}
}

func TestConversionWarningsAndOverrides(t *testing.T) {
	cat, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	astra := cat.FindModel("openai/gpt-6-3-astra")
	if astra == nil {
		t.Fatal("missing openai/gpt-6-3-astra")
	}
	warns := cat.ConversionWarnings(ProtoAnthropic, ProtoOpenAIChat, astra, []string{"tools.functions", "sampling.top_k"})
	hasC201, hasC102 := false, false
	for _, w := range warns {
		if w.Code == "C201" && w.Feature == "tools.functions" {
			hasC201 = true
		}
		if w.Code == "C102" && w.Feature == "top_k" {
			hasC102 = true
		}
	}
	if !hasC201 || !hasC102 {
		t.Fatalf("expected C201 and C102 warnings, got %+v", warns)
	}
	// Fields not present in the request must not produce false-positive C102 warnings.
	noPrev := cat.ConversionWarnings(ProtoOpenAIResponses, ProtoOpenAIChat, nil, []string{"limits.max_output", "tools.functions"})
	for _, w := range noPrev {
		if w.Code == "C102" && w.Feature == "previous_response_id" {
			t.Fatalf("unexpected false-positive C102 for absent previous_response_id: %+v", noPrev)
		}
	}
	withPrev := cat.ConversionWarnings(ProtoOpenAIResponses, ProtoOpenAIChat, nil, []string{"state.previous_id"})
	foundPrev := false
	for _, w := range withPrev {
		if w.Code == "C102" && w.Feature == "previous_response_id" {
			foundPrev = true
		}
	}
	if !foundPrev {
		t.Fatalf("expected C102 when state.previous_id is present, got %+v", withPrev)
	}
}

func TestScopedSubscriptionOverrideAndOverlay(t *testing.T) {
	subDir := t.TempDir()
	src := `
registry "bailian" {
    name: "百炼"
    enabled: true
    protocol: OpenAIResponses
}

model "bailian/deepseek-v4.1-flash-1214" {
    base: "deepseek/deepseek-flash"
    protocols: [OpenAIResponses]
    limits { context: 600_000 tokens }
    protocol_overrides {
        OpenAIResponses {
            reasoning_disable { reasoning { effort: "none" } }
            reasoning_effort  { effort_path: "reasoning.effort" }
        }
    }
}
`
	if err := os.WriteFile(filepath.Join(subDir, "bailian.mdsl"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cat, err := LoadWithDirs("", subDir)
	if err != nil {
		t.Fatalf("LoadWithDirs: %v", err)
	}
	m := cat.FindModel("bailian/deepseek-v4.1-flash-1214")
	if m == nil {
		t.Fatal("expected scoped bailian model")
	}
	if ctx, ok := m.Map.Get("limits.context").AsInt(); !ok || ctx != 600000 {
		t.Fatalf("expected overridden context=600000, got %d (%v)", ctx, ok)
	}
	if patch := m.ReasoningDisablePatch(ProtoOpenAIResponses); len(patch) == 0 {
		t.Fatal("expected reasoning_disable patch")
	}
	if _, path := m.ReasoningEffortOverride(ProtoOpenAIResponses); path != "reasoning.effort" {
		t.Fatalf("expected effort_path reasoning.effort, got %q", path)
	}

	// CloneWithOverlay must not mutate base catalog.
	baseCat, _ := LoadEmbedded()
	doc, err := ParseSource("custom.mdsl", `
model "trochili/deepseek" {
    base: "deepseek/deepseek-flash"
    limits { context: 600_000 tokens }
}
`)
	if err != nil {
		t.Fatalf("ParseSource: %v", err)
	}
	overlaid := baseCat.CloneWithOverlay(doc)
	if baseCat.FindModel("trochili/deepseek") != nil {
		t.Fatal("base catalog should not be mutated")
	}
	cm := overlaid.FindModel("trochili/deepseek")
	if cm == nil {
		t.Fatal("expected overlaid trochili/deepseek")
	}
	if ctx, _ := cm.Map.Get("limits.context").AsInt(); ctx != 600000 {
		t.Fatalf("expected overlaid context 600000, got %d", ctx)
	}
}

func TestResolveContractExplainAndAudit(t *testing.T) {
	cat, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	c := ResolveContract(cat, ModelMeta{Provider: "deepseek", ID: "deepseek-flash", API: "openai-completions"})
	if c.MDSLID != "deepseek/deepseek-flash" {
		t.Fatalf("unexpected MDSLID: %q", c.MDSLID)
	}
	if c.ContextWindow != 1000000 || c.MaxOutput != 384000 {
		t.Fatalf("unexpected limits: ctx=%d out=%d", c.ContextWindow, c.MaxOutput)
	}
	// DeepSeek echo: mandatory with tools, ignored without tools.
	if dec := c.ResolveEcho(true, true, true); dec.Rule != "mandatory" {
		t.Fatalf("expected mandatory echo with tools, got %+v", dec)
	}
	if dec := c.ResolveEcho(false, false, false); dec.Rule != "ignored" {
		t.Fatalf("expected ignored echo without tools, got %+v", dec)
	}
	// Explain renders cleanly.
	txt := Explain(c)
	if !strings.Contains(txt, "MDSL contract: deepseek/deepseek-flash") || !strings.Contains(txt, "context_window: 1000000 tokens") {
		t.Fatalf("unexpected Explain output:\n%s", txt)
	}

	// Audit P301 on missing reasoning echo after tool call.
	rep := Audit(c, []TraceTurn{
		{
			Request:  TraceRequest{ToolNames: []string{"bash"}, MaxOutput: 4096},
			Response: TraceResponse{HadToolCall: true, ReasoningUnits: 1, ReasoningHashes: []string{HashReasoning("plan", "", "")}},
		},
		{
			Request:  TraceRequest{ToolNames: []string{"bash"}, MaxOutput: 4096, Messages: []TraceMessage{{Role: "tool"}}},
			Response: TraceResponse{},
		},
	})
	if rep.OK {
		t.Fatalf("expected audit failure (P301), got %+v", rep)
	}
	foundP301 := false
	for _, d := range rep.Diagnostics {
		if d.Code == "P301" {
			foundP301 = true
		}
	}
	if !foundP301 {
		t.Fatalf("expected P301 diagnostic, got %+v", rep.Diagnostics)
	}
}
