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
		"claude-opus-5-6": "anthropic/claude-opus-5-6",
		"accounts/fireworks/models/kimi-k3p2-flash":    "moonshot/kimi-k3-2-flash",
		"accounts/fireworks/models/kimi-k3p1-pro":      "moonshot/kimi-k3-1-pro",
		"accounts/fireworks/models/glm-5p3-flash":      "zhipu/glm-5-3-flash",
		"accounts/fireworks/models/minimax-m4":         "minimax/MiniMax-M4",
		"accounts/fireworks/models/minimax-m3p1-flash": "minimax/MiniMax-M3-1-Flash",
		"glm-5.4":                           "zhipu/glm-5-4",
		"qwen4-max":                         "alibaba/qwen4-max",
		"qwen3.8-flash":                     "alibaba/qwen3-8-flash",
		"deepseek/deepseek-v4.1-flash-1214": "deepseek/deepseek-flash",
		"openai/gpt-6-3-astra":              "openai/gpt-6-3-astra",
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

func TestUnifiedInheritanceResolutionAndExactLookup(t *testing.T) {
	base, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Child declared before parent must inherit identically across CompileDocuments, CloneWithOverlay(Strict), and LoadWithDirs.
	forwardSrc := `
model "lab/derived" { base: "lab/later" }
model "lab/later"   { limits { context: 10_000 tokens } }
`
	docForward, err := ParseSource("forward.mdsl", forwardSrc)
	if err != nil {
		t.Fatal(err)
	}
	cCompiled, err := CompileDocuments(docForward)
	if err != nil {
		t.Fatalf("CompileDocuments forward ref: %v", err)
	}
	cOverlay := base.CloneWithOverlay(docForward)
	cStrict, err := base.CloneWithOverlayStrict(docForward)
	if err != nil {
		t.Fatalf("CloneWithOverlayStrict forward ref: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "forward.mdsl"), []byte(forwardSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	cDir, err := LoadWithDirs(dir, "")
	if err != nil {
		t.Fatalf("LoadWithDirs forward ref: %v", err)
	}
	for name, cat := range map[string]*Catalog{
		"compile": cCompiled,
		"overlay": cOverlay,
		"strict":  cStrict,
		"dir":     cDir,
	} {
		ctx, _ := cat.Models["lab/derived"].Map.Get("limits.context").AsInt()
		if ctx != 10000 {
			t.Fatalf("%s: expected derived context=10000, got %d", name, ctx)
		}
		if diags := cat.Validate(); len(diags) != 0 {
			t.Fatalf("%s: unexpected diagnostics: %+v", name, diags)
		}
	}

	// 2. Missing parent and inheritance cycle must be rejected consistently.
	for _, tc := range []struct {
		name string
		src  string
		want string
	}{
		{"missing-base", `model "lab/derived" { base: "lab/missing" }`, "E2001"},
		{"cycle", `model "lab/a" { base: "lab/b" } model "lab/b" { base: "lab/a" }`, "E2003"},
	} {
		d, err := ParseSource(tc.name+".mdsl", tc.src)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := CompileDocuments(d); err == nil {
			t.Fatalf("%s: expected CompileDocuments error", tc.name)
		}
		if _, err := base.CloneWithOverlayStrict(d); err == nil {
			t.Fatalf("%s: expected CloneWithOverlayStrict error", tc.name)
		}
		ov := base.CloneWithOverlay(d)
		diags := ov.Validate()
		found := false
		for _, dg := range diags {
			if dg.Code == tc.want {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: expected Validate diagnostic %s, got %+v", tc.name, tc.want, diags)
		}
		badDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(badDir, "bad.mdsl"), []byte(tc.src), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadWithDirs(badDir, ""); err == nil {
			t.Fatalf("%s: expected LoadWithDirs error", tc.name)
		}
	}

	// 3. FindModelExact must never fall back to bare names or aliases.
	if m := base.FindModelExact("deepseek/deepseek-flash"); m == nil {
		t.Fatal("FindModelExact should match exact ID deepseek/deepseek-flash")
	}
	if m := base.FindModelExact("a/deepseek-chat"); m != nil {
		t.Fatalf("FindModelExact must not guess alias for a/deepseek-chat, got %+v", m.ID)
	}
	if m := base.FindModelExact("deepseek-chat"); m != nil {
		t.Fatalf("FindModelExact must not match alias deepseek-chat, got %+v", m.ID)
	}

	// 4. Non-existent qualified "provider/model" base MUST NOT silently resolve to another vendor.
	badQualDoc, err := ParseSource("bad_qual.mdsl", `model "lab/test" { base: "missing-provider/deepseek-flash" }`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.CloneWithOverlayStrict(badQualDoc); err == nil {
		t.Fatal("CloneWithOverlayStrict must reject unknown qualified base missing-provider/deepseek-flash")
	}

	// 5. Audit must trust EchoObserved=true with EchoedUnits=0 and NOT emit false-positive P302.
	ds := ResolveContract(base, ModelMeta{Provider: "deepseek", ID: "deepseek-flash", API: "openai-completions"})
	rep := Audit(ds, []TraceTurn{{
		Request: TraceRequest{
			EchoObserved: true,
			EchoedUnits:  0,
			Messages: []TraceMessage{
				{Role: "user", Blocks: []TraceBlock{{Type: "text", Text: "x"}}},
				{Role: "assistant", Blocks: []TraceBlock{{Type: "thinking", Text: "old"}, {Type: "text", Text: "hi"}}},
				{Role: "user", Blocks: []TraceBlock{{Type: "text", Text: "next"}}},
			},
		},
		Response: TraceResponse{StopReason: "stop"},
	}})
	for _, d := range rep.Diagnostics {
		if d.Code == "P302" {
			t.Fatalf("unexpected P302 when EchoObserved=true and EchoedUnits=0: %+v", rep.Diagnostics)
		}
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

func TestUnsupportedConstraintHandling(t *testing.T) {
	src := `
model "lab/c-test" {
    protocols: [OpenAIChatCompletions]
}

constraint "require_budget" {
    when: reasoning.budget > 0
}
`
	doc, err := ParseSource("custom.mdsl", src)
	if err != nil {
		t.Fatalf("ParseSource: %v", err)
	}
	if len(doc.SkippedConstraints) != 1 || doc.SkippedConstraints[0].Name != "require_budget" || doc.SkippedConstraints[0].Source.File != "custom.mdsl" || doc.SkippedConstraints[0].Source.Line != 6 {
		t.Fatalf("unexpected SkippedConstraints: %+v", doc.SkippedConstraints)
	}

	base, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.CloneWithOverlayStrict(doc); err == nil || !strings.Contains(err.Error(), "require_budget") || !strings.Contains(err.Error(), "custom.mdsl:6") {
		t.Fatalf("expected strict overlay error referencing constraint name and location, got %v", err)
	}

	nonStrict := base.CloneWithOverlay(doc)
	var foundWarn bool
	for _, d := range nonStrict.Validate() {
		if d.Code == "W2004" && d.Severity == "warning" && strings.Contains(d.Message, "require_budget") && strings.Contains(d.Message, "custom.mdsl:6") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected W2004 warning on non-strict overlay, got %+v", nonStrict.Validate())
	}
}
