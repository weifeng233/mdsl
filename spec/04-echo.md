# 04 · 推理链回传语义（echo）

「回传推理链」指：多轮/工具调用会话中，客户端把模型上一轮产出的**推理材料**
（thinking block、reasoning item、reasoning_content、thoughtSignature……）
**原样放回后续请求**。各家协议起什么名、什么时候必须、丢了会怎样，完全不同。
MDSL 用 `echo {}` 一节把这个知识结构化。

## 1. unit：回传单元

| `unit` | 协议/厂商 | 载体字段 | 形态 |
|---|---|---|---|
| `reasoning_item` | OpenAI Responses | `output[].type=="reasoning"`，带 `encrypted_content` | 密文，不可读 |
| `reasoning_item` | xAI Responses | `reasoning.encrypted_content` | 密文 |
| `thinking_block` | Anthropic Messages | assistant content block `thinking{signature,thinking}` + `redacted_thinking{data}` | 签名+（可选）摘要文本 |
| `reasoning_content` | OpenAI Chat 兼容第三方 | message.`reasoning_content` | **明文**，可读 |
| `thought_part` | Gemini | `Part.thought=true` + `Part.thoughtSignature` | 明文+签名 |
| `tool_plan` | Cohere | `message.tool_plan` | 文本 |

## 2. rule：强制级

| `rule` | 语义 | 违反后果 | 代表 |
|---|---|---|---|
| `mandatory` | 指定场景下必须原样回传 | 400 或缓存失效/推理失效 | Anthropic（tool_use turn）、OpenAI（function call 后）、DeepSeek（带 tools）、Kimi k3、xAI（多轮） |
| `recommended` | 强烈建议，不回传也能跑 | 推理连贯性下降/丢缓存 | OpenAI 非工具轮、Anthropic 跨 turn、Perplexity |
| `optional` | 可回传，纯客户端选择 | 无 | Cohere、Groq（`reasoning_format`） |
| `ignored` | 服务端收下但不拼上下文、不计费 | 浪费带宽 | DeepSeek **不带** tools 时回传 `reasoning_content`（被忽略）；Anthropic keep-last 模型的旧 thinking（自动剥离不计费） |
| `forbidden` | 不能出现在请求里 | 400 | （少数模型对 `redacted_thinking` 外泄的防护场景） |

## 3. when / scope：何时、回传多大范围

```mdsl
echo {
    unit:   thinking_block
    rule:   mandatory
    when:   tool_use_turn                # last_turn_had_tool_use
    scope:  since_last_user_message      # 只回最后一个 user 消息之后的全部材料
    // scope 取值：
    //   since_last_user_message —— OpenAI 官方：自最后一个 user message 起的
    //                              reasoning/function_call/function_call_output 全回传
    //   last_assistant_turn     —— Anthropic keep-last 模型：只有最后一轮有效
    //   all_history             —— keep-all 模型（Opus 4.5+/Sonnet 4.6+/Kimi k3）：全量保留
    //   current_turn_only       —— 只回当前轮（OpenAI reasoning.context=current_turn）
    //   none                    —— 不回传
}
```

**同一节允许多条目**（spec/01.6 的条件列表），表达「场景化规则」。顺序即优先级：

```mdsl
echo {
    rule: mandatory,  when: tool_use_turn,       scope: since_last_user_message   # 工具轮：必须
    rule: recommended, when: any_turn,           scope: all_history               # 其他轮：建议全量
    rule: ignored,    when: no_tools && plain_chat                                  # 纯闲聊：无所谓
}
```

### 3.1 各厂事实速查（写契约时逐条核对）

- **Anthropic**：tool_use turn 内 thinking block（含 `redacted_thinking`）必须完整、
  不改动、按原序回传；改动任一 → 400。跨 turn 建议全量。continue 工具轮的 user 消息
  只能含 `tool_result`。`signature` 是加密副本，opaque。keep-all 模型旧 thinking 留
  上下文按 input 计费；keep-last 模型自动剥离不计费。Fable 5.1+ 起 signature 绑定
  **前缀不变性**：block 之前的 system/tools/messages 必须未变，否则该块及之后全部
  失效（400 或按 beta 策略丢弃）。`count_tokens` 会计入当前 turn 的 thinking。
- **OpenAI**：function calling 后必须回传自最后 user message 起的 reasoning item +
  function_call + function_call_output；stateless（`store:false` 或 ZDR）必须把
  `output[]` 全量 replay（`encrypted_content` 默认填充）。`reasoning.context`
  (`auto|current_turn|all_turns`) 控制后续轮把哪些 reasoning item 渲染回模型；
  gpt-5.6 家族默认 `all_turns`。reasoning 只在同模型家族内可复用。
- **Gemini**：`thoughtSignature` 必须放回**原 Part**；不得与无签名 Part 合并、不得合并
  两个签名。缺签名 → `finishReason: MISSING_THOUGHT_SIGNATURE`。
- **DeepSeek**：带 `tools` 的会话，**所有历史轮**的 `reasoning_content` 必须回传
  （含没有工具调用的轮），否则 400；不带 tools 时回传会被忽略。
- **Kimi**：k3/k2.7-code 的 preserved thinking 始终开启，必须原样回传每轮 assistant
  消息的 `reasoning_content`；切换 `reasoning_effort` 档位会破坏前缀缓存。
- **xAI**：多轮必须回传上轮 `reasoning_content`（遗漏它是缓存 miss 的首要原因）；
  Chat Completions 无密文字段，Responses 才有 `encrypted_content`。
- **GLM**：交错思考+工具必须显式保留并回传 reasoning content；preserved thinking
  （Coding Plan 默认开）必须完整未改回传，否则降效并影响缓存命中。
- **MiniMax**（Anthropic 端点）、**DashScope**（Anthropic 兼容）：随 Anthropic 规则。

## 4. signature：签名校验

```mdsl
echo {
    signature: encrypted_content   # encrypted_content | signature | thought_signature | none
    prefix_binding: enforced       # enforced | optional | none（Anthropic Fable 5.1+）
    opaque: true                   # 客户端不得解析
    echo_must_be_verbatim: true    # 逐字节一致（含图片）
    validation_error: 400          # 违反时的错误码
}
```

## 5. 计费与上下文

```mdsl
echo {
    counts_as_input: true          # 回传的推理 token 按 input 计价（keep-all 模型为 true）
    stripped_by_api: false         # keep-last 模型：true（服务端剥离不计费）
    blocks_prefill: true           # thinking 开启时不允许 prefill assistant
}
```

## 6. 有状态会话（state）

回传规则和「服务端是否帮你记历史」强相关：

| `state` | 语义 | 回传责任 |
|---|---|---|
| `stateless` | 服务端不留存 | 客户端全量 replay（`store:false` + `encrypted_content`） |
| `server_state` | 服务端续接（`previous_response_id`、`conversation`、Gemini Interactions `previous_interaction_id`） | 客户端只发新消息；reasoning 由服务端携带（同家族内） |
| `hybrid` | 二者并存 | 切家族/切协议时回传兼容性由 `family_compat` 声明 |

```mdsl
echo {
    state: server_state
    state_fields: { resume: "previous_response_id", thread: "conversation" }
    retention: 30d                # 服务端留存时长
    family_compat: ["gpt-6-*"]    # 跨快照同家族可复用 reasoning
}
```

## 7. 排障清单（写给未来读契约的人）

「推理链没回传」的典型症状，全部来自调研：
1. 400 invalid_request_error（Anthropic 改动 thinking block、DeepSeek 漏传 tools 轮 reasoning）。
2. 缓存命中率跳水（xAI/Kimi/OpenAI 明文指出这是 miss 首因）。
3. 答案变笨但无报错（reasoning 被静默剥离，keep-last 模型）。
4. `MISSING_THOUGHT_SIGNATURE` finish reason（Gemini 函数调用）。
5. signature 前缀校验失败 → 后续 block 全失效（Anthropic 2026-08-31 后新账户默认强制）。
