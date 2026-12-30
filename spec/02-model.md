# 02 · 模型契约：capabilities / limits / reasoning

## 1. capabilities（能力）

```mdsl
capabilities {
    input  { text: true, image: {...}, audio: {...}, video: {...}, file: {...} }
    output { text: true, audio: false, image: false, video: false }
    tools  { functions: {...}, server: [...], structured_output: {...} }
    features { batch: false, logprobs: true, seed: false, ... }
}
```

### 1.1 模态

模态是**分层的**：`input.file.pdf` 是 `input.file` 的特例。写 `true` 表示「支持且无特殊约束」；
写 map 表示「支持且带约束」；缺席或 `false` 表示不支持。

| 模态 | 约束字段 | 说明 |
|---|---|---|
| `text` | — | 纯文本 |
| `image` | `formats`、`max_edge`、`max_bytes`、`max_count`、`sources`、`max_megapixels` | `sources: [base64, url, file_id]` |
| `audio` | `in`、`out`、`formats`、`max_seconds` | 输入/输出分开声明 |
| `video` | `formats`、`max_seconds`、`fps` | |
| `file` | `pdf`、`kinds`、`max_bytes`、`max_pages`、`sources` | `sources` 含 `file_url` 的只有 Responses 类协议支持 |

`output.audio: true` 表示模型可输出音频——**注意**：OpenAI 的 `modalities:["audio"]`
是请求侧开关，属于参数而非纯能力；若模型仅在带参时输出音频，写
`output { audio: { requires_param: "modalities=audio" } }`。

### 1.2 工具

```mdsl
tools {
    functions: {
        parallel: true                  # parallel_tool_calls
        strict:   true                  # strict JSON Schema 模式
        choice:   [auto, none, required, named]   # tool_choice 支持面
        streaming_fields: false          # eager_input_streaming / fine-grained
    }
    server: [web_search, file_search, code_interpreter, computer_use, image_generation, mcp, url_context]
    mcp:    false
}
```

### 1.3 其他特性开关

`features {}` 放长尾能力：`batch`、`logprobs`、`seed`、`prediction`（predicted outputs）、
`safety_identifier`、`service_tiers: [auto, flex, priority, standard_only]`、
`finish_reason_refusal` 等。缺席视为 `false`。

## 2. limits（长度限制）

```mdsl
limits {
    context:  1_050_000 tokens      # 上下文窗口（输入+输出+推理的总额）
    max_input: 922_000 tokens       # 输入上限（可 < context）
    max_output: 128_000 tokens      # 输出上限
    output_is_share_of_context: true # max_output 是否占用 context 预算
    reasoning_counts_toward_output: true   # 推理 token 是否计入 max_output
    reasoning_counts_toward_input: false   # 历史推理回传后是否计入输入
    reasoning_overhead_hint: "budget"      # OpenAI 官方建议：推理+输出预留 ≥25k
    request_max_messages: 100_000           # 单请求 messages 条数上限（Anthropic）
    request_max_bytes: 32 MB                # 请求体上限（Anthropic）
}
```

语义要点（来自官方文档，写契约时要准确）：
- `context` 是**总窗口**；有效可用输入 = `context - 已生成输出 - 预留输出`。
- OpenAI 系（`max_completion_tokens`/`max_output_tokens`）「上限含推理 token」；
  output 触顶时 Responses 返回 `status:"incomplete"` +
  `incomplete_details.reason:"max_output_tokens"`。
- Anthropic 系 `max_tokens` 必填、可为 0（预热缓存），推理预算须 `< max_tokens`
  （interleaved thinking 下可超出，因为预算覆盖整个 assistant turn）。
- 部分厂商输入超窗返回 400，部分（Claude 4.5+）「受理但生成到窗沿」以
  `model_context_window_exceeded` 停止——用 `overflow_behavior` 声明：

```mdsl
limits { overflow_behavior: reject_400 }        # 或 accept_then_stop
overflow_stop_reason: model_context_window_exceeded   # 前者可选
```

## 3. reasoning（推理控制）

这是 DSL 里最需要小心的一节：**「怎么开推理」在不同协议里有四种互不兼容的旋钮**。

### 3.1 control：控制范式

| `control` 取值 | 含义 | 代表 |
|---|---|---|
| `effort` | 命名档位 | OpenAI `reasoning_effort`、xAI、Mistral、DeepSeek、MiniMax、Kimi |
| `budget` | token 预算（数字、可含 0 关/-1 动态） | Gemini `thinkingBudget`、Claude 4.5 及更早 `thinking.budget_tokens` |
| `level` | 命名档位（另一套枚举） | Gemini 3 `thinkingLevel` |
| `toggle` | 开/关 + 预算 | Claude `thinking{type,budget_tokens}`、Cohere、GLM、Kimi |
| `adaptive` | 模型自决深度，不传预算 | Claude 4.6+ `thinking{type:"adaptive"}`、MiniMax |
| `none` | 无推理能力或纯推理不可关 | 纯推理模型（Kimi k3、MiniMax M3） |

可以列出多个：`control: [adaptive, toggle]` 表示两种旋钮都接受（新老协议并存时常见）。

### 3.2 各控制范式的字段

```mdsl
reasoning {
    control: [adaptive, toggle, effort]

    # —— effort/level 范式 ——
    levels: [low, medium, high, xhigh, max]   # 或 Effort[...] 引用 enum
    default_level: medium
    disable: forbidden        # 见 3.4

    # —— budget 范式 ——
    budget: {
        min: 1_024            # 低于则拒
        max: 32_768
        dynamic: -1           # 特殊值：-1 表示动态预算
        off_value: 0          # 0 表示关闭；缺省 = 无关闭方式
    }

    # —— 输出侧 ——
    visible: { summary: [auto, concise, detailed], thought_parts: true, reasoning_content: true }
    encrypted: true           # 是否产出可回传的密文推理（encrypted_content / signature）
    usage_field: "output_tokens_details.reasoning_tokens"   # 推理 token 计量字段

    # —— 与采样参数的相互作用（容易踩坑，必须写进契约）——
    restrictions: {
        temperature: must_be_1        # must_be_1 | ignored | frozen_0.6 ...
        top_p: ge_0.99                # ge_0.99 | ignored
        top_k: forbidden
        frequency_penalty: ignored
        prefill_assistant: forbidden  # thinking 开启时不允许 prefill
    }
}
```

### 3.3 verbosity（答案详略，独立于推理深度）

OpenAI 特有：`verbosity: [low, medium, high]`，**会影响缓存前缀**（切换 verbosity = 换前缀）。
其他厂商暂无对应物——这正是规范特征里单列 `reasoning.verbosity` 的原因。

### 3.4 disable：能否关掉推理

| 取值 | 语义 |
|---|---|
| `allowed` | `none`/`disabled`/`budget=0` 可用 |
| `forbidden` | 传关闭值 → HTTP 400（如 GPT-6 Astra、Kimi k3、MiniMax M3） |
| `ignored` | 传关闭值不报错但无效 |
| `n_a` | 模型不推理 |

## 4. 完整范例

```mdsl
model "google/gemini-2.5-flash" {
    protocols: [GeminiGenerateContent]
    limits    { context: 1_048_576 tokens, max_output: 65_536 tokens,
                reasoning_counts_toward_output: true }
    reasoning {
        control: budget
        budget:  { min: 0, max: 24_576, dynamic: -1, off_value: 0 }
        visible: { thought_parts: true, reasoning_content: false }
        restrictions: { temperature: any, top_k: free  }
    }
    caching   { mode: implicit, implicit: { min_prefix: 2_048 tokens } }
    echo      { unit: thought_signature, rule: mandatory, when: function_calling }
}
```
