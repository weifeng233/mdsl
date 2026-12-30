# 05 · 协议层：protocol / convert / usage

MDSL 把「线格式」从模型描述里剥出来，单独描述。四种主流协议 +
各自的变体（OpenAI Chat Completions、OpenAI Responses、Anthropic Messages、
Google Gemini GenerateContent）覆盖了 99% 的调用面——ZenMux 的 rosetta-ai
正是用这四者做 **12 组两两转换**。MDSL 沿用同一底座，并把它变成可校验的数据。

## 1. protocol 块

```mdsl
protocol OpenAIChatCompletions {
    endpoint: "POST /v1/chat/completions"
    auth:     bearer                     # bearer | api_key_header | query_key | oidc
    stream:   sse                        # sse | json_array | none
    doc:      "OpenAI Chat Completions 线格式"

    # —— 请求字段表：每个字段绑定一个规范特征 ——
    request_fields {
        "model"                  { binds: null }               # 必填主键，不绑定特征
        "max_completion_tokens"  { binds: "limits.max_output", kind: tokens }
        "max_tokens"             { binds: "limits.max_output", kind: tokens, deprecated: true }
        "reasoning_effort"       { binds: "reasoning.effort",  kind: enum }
        "verbosity"              { binds: "reasoning.verbosity", kind: enum }
        "temperature"            { binds: "sampling.temperature", kind: float, range: [0, 2] }
        "stop"                   { binds: "sampling.stop_sequences", kind: list }
        "tools"                  { binds: "tools.functions",   kind: list }
        "web_search_options"     { binds: "web_search",        kind: map }
        "response_format"        { binds: "output.json_schema", kind: map }
        "prompt_cache_key"       { binds: "cache.key",         kind: string }
    }

    # —— 响应/用量/终止原因 ——
    response_fields { content: "choices[0].message.content", finish: "choices[0].finish_reason" }
    usage_fields {
        input:    "usage.prompt_tokens"
        output:   "usage.completion_tokens"
        cached:   "usage.prompt_tokens_details.cached_tokens"
        written:  "usage.input_tokens_details.cache_write_tokens"   # 协议缺失该字段时省略
        reasoning:"usage.completion_tokens_details.reasoning_tokens"
    }
    stop_reasons { natural: stop, length: length, filtered: content_filter, tools: tool_calls }
    reasoning_output { field: "message.reasoning", encrypted: null }
}
```

**规则**：`request_fields` 里没有绑定的字段 = 该协议不认这个规范特征。模型级偏差写在
model 的 `protocol_overrides` 里（见 §4）。字段名随时间演进（`max_tokens` 废弃），
所以同一规范特征允许多个绑定，用 `deprecated: true` 标记旧名。

## 2. 规范特征空间（canonical features）

固定命名空间（`spec/07-ir.md` 有完整表），只增不减：

| 类别 | 特征 |
|---|---|
| identity | `model` |
| limits | `limits.max_output`, `limits.max_input` |
| sampling | `sampling.temperature`, `sampling.top_p`, `sampling.top_k`, `sampling.stop_sequences`, `sampling.seed`, `sampling.penalty.frequency`, `sampling.penalty.presence`, `sampling.candidates` |
| reasoning | `reasoning.effort`, `reasoning.budget`, `reasoning.verbosity`, `reasoning.enabled`, `reasoning.summary` |
| output | `output.modalities`, `output.json_schema`, `output.verbosity`(=reasoning.verbosity 的协议侧名) |
| tools | `tools.functions`, `tools.choice`, `tools.parallel`, `web_search`, `code_execution` |
| cache | `cache.key`, `cache.ttl`, `cache.breakpoint`, `cache.resource`, `cache.mode` |
| state | `state.previous_id`, `state.store`, `state.metadata.user`, `state.service_tier` |
| io | `io.stream`, `io.logprobs`, `io.audio_in`, `io.audio_out` |
| misc | `safety.identifier`, `guardrails` |

## 3. convert：协议两两转换表

一个协议块内用 `convert from <Protocol> { ... }` 声明「从源码进来怎么落位」。
四种协议 × 3 个来源 = 12 组，构成完整转换矩阵。

```mdsl
protocol AnthropicMessages {
    endpoint: "POST /v1/messages"
    request_fields {
        "max_tokens"        { binds: "limits.max_output", kind: tokens, required: true }
        "thinking"          { binds: "reasoning.enabled",  kind: map }     # + reasoning.budget
        "output_config.effort" { binds: "reasoning.effort", kind: enum }
        "cache_control"     { binds: "cache.breakpoint",   kind: map }
        ...
    }

    convert from OpenAIChatCompletions {
        bind  "max_completion_tokens" -> "max_tokens"  { note: "缺省时默认 4096" }
        bind  "tools"                 -> "tools"        { note: "JSON Schema → input_schema" }
        map   "reasoning.effort"      -> "thinking"     { strategy: budget_from_effort, fidelity: approximate,
                                                          note: "low/medium/high → budget 2048/5120/10240" }
        rename "stop"                 -> "stop_sequences"
        rename "top_p"                -> "top_p"        { fidelity: exact }
        drop  "frequency_penalty"     { reason: "目标协议无对应字段" }
        drop  "seed"                  { reason: "目标协议无对应字段" }
        lossy "tool_result.images"    { reason: "OpenAI tool 角色只收文本" }
    }
    convert from OpenAIResponses { ... }
    convert from GeminiGenerateContent { ... }
}
```

### 3.1 条目类型

| 条目 | 语义 | fidelity 取值 |
|---|---|---|
| `bind a -> b` | 字段改名（含值形状不变） | exact |
| `map a -> b { strategy }` | 需要变换（档位↔预算、形状重排） | exact / approximate / lossy |
| `rename a -> b` | bind 的同义词，显式表达纯改名 | exact |
| `drop a { reason }` | 源有目标无 | none |
| `lossy a { reason }` | 有映射但语义/数据有损 | lossy |

### 3.2 内置 strategy（转换器实现）

| strategy | 用途 |
|---|---|
| `budget_from_effort` | 档位→token 预算（Anthropic/Gemini 方向）。默认表：`low:2048, medium:5120, high:10240, xhigh:20480`，可被模型 `protocol_overrides` 覆盖 |
| `effort_from_budget` | 预算→档位（反向）。默认：`≤2048→low, ≤5120→medium, >5120→high` |
| `budget_share_of_max_output` | Vercel 式：minimal ~10% / low ~20% / medium ~50% / high~xhigh ~80% of max_output，clamp 1,024–64,000 |
| `effort_to_thinking_level` | Gemini 3 方向：low→low，其余→high |
| `thinking_budget_fixed` | Vercel Gemini 2.5：none→0, minimal→min, low→1024, medium→8192, high+→24576 |
| `join_system_text` | messages.system/developer → system / instructions / systemInstruction |
| `messages_to_input_items` | messages[] → Responses input items（tool_use→function_call 等） |
| `usage_remap` | 按 §5 的 usage 表映射 |
| `stop_reason_remap` | 按 stop_reasons 表映射 |
| `identity` | 原样传递 |

## 4. protocol_overrides：模型级偏差

「协议支持 ≠ 模型支持」。每个模型可以declared 偏差：

```mdsl
model "openai/gpt-6-astra" {
    protocols: [OpenAIChatCompletions, OpenAIResponses]
    protocol_overrides {
        OpenAIChatCompletions {
            unsupported: ["tools.functions"]         # Astra 在 CC 上不支持 function calling
            deprecated_warn: ["max_tokens"]
        }
        OpenAIResponses {
            defaults { store: true, reasoning_summary: "auto" }
        }
    }
}
```

`unsupported` 里的规范特征在 `mdsl convert` / `mdsl plan` 时触发
`field.unsupported` 诊断；`defaults` 在转换时填充协议默认值。

## 5. usage 字段转换表

用量字段是观测缓存/推理的唯一入口，四协议映射（数据来自 ZenMux 转换表 + 各家 usage 字段）：

| 规范量 | Chat Completions | Messages | Responses | Gemini |
|---|---|---|---|---|
| input | `prompt_tokens` | `input_tokens` | `input_tokens` | `promptTokenCount + toolUsePromptTokenCount` |
| output | `completion_tokens` | `output_tokens` | `output_tokens` | `candidatesTokenCount + thoughtsTokenCount` |
| cached_read | `prompt_tokens_details.cached_tokens` | `cache_read_input_tokens` | `input_tokens_details.cached_tokens` | `cachedContentTokenCount` |
| cache_written | （5.6+）`input_tokens_details.cache_write_tokens` | `cache_creation_input_tokens`（= 5m + 1h 分项之和） | 同 CC | — |
| reasoning | `completion_tokens_details.reasoning_tokens` | `output_tokens_details.thinking_tokens` | `output_tokens_details.reasoning_tokens` | `thoughtsTokenCount` |
| web_search | `prompt_tokens_details.web_search` | `server_tool_use.web_search_requests` | 同 CC | — |
| 注意 | `inputTokens`(Bedrock) 不含缓存部分 | | | `promptTokenCount` **含** cachedContent |

## 6. 流式（streaming）

```mdsl
protocol OpenAIChatCompletions {
    stream: sse
    stream_events { text: "chunk", reasoning: "reasoning delta", tool: "tool_calls delta", usage: "final chunk + stream_options.include_usage" }
}
```

规范事件集合：`text_delta, reasoning_delta, tool_call_delta, tool_result, web_search, usage, done`。
转换器按此集合对齐事件（ZenMux 转换表的流式行即此意）。**流式中回传推理链的坑**：
用 `response.output_item.done` 里已完成的 reasoning item，不要用 `.added` 里的半成品。

## 7. 12 组转换的支持矩阵（数据速查）

读法：行=源协议，列=目标协议，格子=该方向**已知有损/丢弃**的规范特征。

| 源 ↓ / 目标 → | ChatCompletions | Messages | Responses | Gemini |
|---|---|---|---|---|
| **ChatCompletions** | — | drop: penalties, seed, n, logprobs; lossy: file→占位文本 | drop: penalties, seed, n, logprobs, **stop** | bind: penalties/seed/n/logprobs |
| **Messages** | drop: top_k; lossy: tool_result 内图片/文档 | — | drop: **stop_sequences**, top_k, previous_response_id, cache key | drop: metadata |
| **Responses** | bind: include→top_logprobs(20); drop: previous_response_id | drop: previous_response_id, cache fields | — | drop: metadata, parallel_tool_calls, cache fields |
| **Gemini** | drop: safetySettings, cachedContent, responseModalities | drop: seed, penalties, n, safetySettings, cachedContent | 同左 + parallel_tool_calls | — |

> 完整的逐字段表在 `catalog/protocols.mdsl`，是可执行数据而非文档——`mdsl check`
> 会校验它自身一致性（如同一 (源,目标,特征) 不得同时 bind 和 drop）。
