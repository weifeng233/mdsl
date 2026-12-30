# MDSL — Model Service Description Language

**MDSL**（读作 "em-dee-ess-el"，文件后缀 `.mdsl`）是一种用来**描述模型 API 服务契约的声明式 DSL**。
它的目标只有一个，但很深：

> 用一份可执行、可校验、可编译的描述文件，回答调用一个模型时全部「协议层」问题：
> 它能吃什么输入、能吐多少输出、怎么让它推理、推理链要不要回传、缓存在哪里打断点、
> 以及当同一个请求在 OpenAI Chat Completions / OpenAI Responses / Anthropic Messages /
> Google Gemini 四种线格式之间转换时，会丢什么、近似什么。

## 1. 为什么需要它

今天任何一个认真做模型网关 / Agent 框架 / 多供应商适配层的人，都会反复撞上同一堵墙：
**同一件事，每家协议的字段名、粒度、语义、默认值都不一样，而且细节藏在各家文档里互相矛盾。**

举几个真实例子（全部来自本次调研的官方文档，2026-10 快照）：

| 事实 | OpenAI GPT-6 | Claude Sonnet 4.6 | Gemini 2.5 Flash | DeepSeek-V4 |
|---|---|---|---|---|
| 开推理的字段 | `reasoning_effort` / `reasoning.effort` | `thinking{type,budget_tokens}` + `output_config.effort` | `thinkingConfig.thinkingBudget` | `thinking{type}` + `reasoning_effort` |
| 显式缓存怎么做 | `prompt_cache_breakpoint`（content part 上） | `cache_control:{type:"ephemeral",ttl}` | `cachedContents` 资源 + `cachedContent` 引用 | 无显式，纯自动前缀缓存 |
| 推理链回传 | reasoning item 带 `encrypted_content`，function call 后必须回传 | thinking block 带 signature，tool_use 后必须原样回传 | `thoughtSignature` 必须放回原 Part | 带 tools 时 `reasoning_content` 必须回传，不带时 ignored |
| 缓存命中写哪 | `usage.input_tokens_details.cached_tokens` | `usage.cache_read_input_tokens` | `usageMetadata.cachedContentTokenCount` | `usage.prompt_cache_hit_tokens` |

这些差异导致三类反复出现的 bug：**忘带回传推理链导致 400 或缓存雪崩**、
**没打断点导致 Anthropic 完全不缓存**、**协议转换时 `stop`、`top_k`、图片被静默丢弃**。
MDSL 把这些知识从散落的文档里抽出来，变成机器可读、可测试的契约。

## 2. 核心概念

MDSL 的世界观是「**一个规范内核（canonical feature model）+ 每协议一份绑定表 + 每模型一份事实声明**」：

```
                ┌────────────────────────────────────────────┐
                │  canonical feature space（规范特征空间）      │
                │  limits.max_output · reasoning.effort ·     │
                │  cache.breakpoint · echo.rule · ...         │
                └───────▲───────────────────────▲────────────┘
                        │ binds                  │ binds
        ┌───────────────┴──┐                ┌────┴───────────────┐
        │ protocol         │                │ protocol           │
        │ OpenAIChatCompl. │                │ AnthropicMessages  │  ... 4+
        └──────────────────┘                └────────────────────┘
                        ▲                           ▲
                        │ protocol_overrides（按模型的偏差）
        ┌───────────────┴───────────────────────────┴────────────┐
        │ model "openai/gpt-6-astra" { ... }                     │
        │ model "anthropic/claude-sonnet-4-6" { ... }            │
        │ model "deepseek/deepseek-flash" { ... }                │
        └─────────────────────────────────────────────────────────┘
```

- **规范特征空间**：一套有限、稳定的能力名词（如 `reasoning.effort`、`cache.ttl`）。
  它是所有比较、校验、转换的「中间语」。类似数据库理论里的公共子模式。
- **protocol**：一种线格式（wire format）。声明它有哪些请求/响应字段、
  每个字段绑定到哪个规范特征、流式事件、用量字段、终止原因。
- **model**：一个具体模型的事实声明：模态、窗口、推理控制方式、缓存行为、
  推理链回传规则、支持哪些协议、对协议的偏差。
- **session / policy**：会话级策略（缓存计划 + 回传计划 + 有状态/无状态），可复用。
- **constraint**：可执行约束，挂在 model 上，作用于「描述本身」或「一次会话轨迹」。

## 3. 语言能回答的问题（示例）

```mdsl
/// GPT-6 Astra：不支持 'none' effort；显式缓存断点每请求最多 4 个；30 分钟 TTL。
model "openai/gpt-6-astra" {
    protocols: [OpenAIChatCompletions, OpenAIResponses]
    limits      { context: 1_050_000 tokens, max_output: 128_000 tokens }
    reasoning   { control: effort, levels: [low, medium, high, xhigh, max], default_level: medium, disable: forbidden }
    caching     { mode: both, explicit { kind: breakpoint, marker: "prompt_cache_breakpoint", max_breakpoints: 4, ttl: ["30m"] } }
    echo        { unit: reasoning_item, rule: mandatory, when: last_user_message_had_function_call }
}
```

有了它，工具链可以做四件事（参考实现全部提供，见 `impl/`）：

1. **`mdsl check`** — 解析 + 语义校验 + 交叉引用检查（含内置约束）。
2. **`mdsl explain <model>`** — 生成人读的能力卡（模态/窗口/缓存计划/回传计划）。
3. **`mdsl plan <model> <transcript.json>`** — 用会话轨迹（多轮请求/响应）跑
   **轨迹检查器**：上下文预算、缓存命中/未命中及原因、推理链回传合规、字段支持性、
   输出截断、约束违反。这是本语言最有价值的运行时用法。
4. **`mdsl convert <req.json> --from X --to Y`** — 在四种线格式间转换请求，
   并按 `convert` 表输出保真度警告。

## 4. 文档地图

| 文档 | 内容 |
|---|---|
| [spec/01-syntax.md](spec/01-syntax.md) | 词法、语法、字面量、表达式、import、base 继承 |
| [spec/02-model.md](spec/02-model.md) | model 块全部语义节：capabilities / limits / reasoning |
| [spec/03-caching.md](spec/03-caching.md) | 缓存语义：implicit/explicit/auto 三种模式、断点、TTL、计价、失效 |
| [spec/04-echo.md](spec/04-echo.md) | 推理链回传语义：rule/when/scope/signature/计费 |
| [spec/05-protocols.md](spec/05-protocols.md) | protocol 块、convert 表、12 组协议转换的表示约定 |
| [spec/06-validation.md](spec/06-validation.md) | 约束语言、文档校验、轨迹检查器规则清单 |
| [spec/07-ir.md](spec/07-ir.md) | 规范 IR（JSON）说明，映射到 schema/mdsl.schema.json |
| [grammar/mdsl.ebnf](grammar/mdsl.ebnf) | 形式语法 |

## 5. 设计原则（为什么这样设计）

1. **规范内核要小而稳**。四大协议的字段名每年都在变（`max_tokens`→`max_completion_tokens`→
   `max_output_tokens`；`reasoning_effort`→`reasoning.effort`），但「最大输出」「推理力度」
   这些概念不变。DSL 的模型描述只谈规范特征，协议差异全部收拢在 protocol 绑定表里，
   厂商改名只改一张表，不动任何模型描述。
2. **区分「能力」与「配置」**。`reasoning.control: effort` 是能力（模型只接受 effort 这种旋钮）；
   `reasoning.default_level: medium` 是默认值。二者在 DSL 里节不同，校验规则也不同。
3. **缓存和回传是一等公民**。它们不是「参数」，而是**会话级协议**：有触发条件
   （`when`）、有强制级（`rule`）、有失效矩阵、有计费口径。所以 MDSL 把
   `caching {}` 和 `echo {}` 从普通参数里提出来，各占一节。
4. **一切可校验**。描述文件本身要过 `check`；用它跑会话轨迹要过 `plan`。
   知识只有变成会失败的测试才是知识。
5. **对损失保持诚实**。协议转换不许「假装无损」。`convert` 表的每一项都有
   `fidelity: exact | approximate | lossy | none`，转换器必须据此产生警告。
