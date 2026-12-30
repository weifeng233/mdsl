# 06 · 校验：constraint / 文档检查 / 轨迹检查器

MDSL 的校验分三层：**词法语法**（语法错误，带行列）→ **文档语义**（模式/域/交叉引用）
→ **约束与轨迹**（`constraint` 求值 + 会话轨迹检查）。前两层在 `mdsl check` 完成，
第三层在 `mdsl plan` 完成。

## 1. constraint 块

```mdsl
constraint "budget_below_max_output" {
    doc:     "推理预算必须小于输出上限（interleaved 除外）"
    target:  model                       # model | session | request
    when:    reasoning.control == budget
    unless:  reasoning.interleaved
    assert:  reasoning.budget < limits.max_output
    severity: error                      # error | warning
    code:     E3001
}
```

- `when`/`unless`/`assert` 的表达式文法见 spec/01.1.6。
- `target: model` → 在 `check` 时对**描述自身**求值（context = 模型规范化后的事实）。
- `target: session` / `target: request` → 在 `plan` 时对**轨迹**求值。
- `severity: error` 让 `check`/`plan` 以非零码退出。
- 每个模型可 `constraints { "name" { ... } }` 行内声明，或引用顶层
  `include: ["budget_below_max_output"]`。

### 1.1 内置约束（checker 自带，catalog 里 model 不必重复写）

| code | 规则 |
|---|---|
| E3001 | `reasoning.control == budget` 时 `reasoning.budget < limits.max_output`，除非 `reasoning.interleaved` |
| E3002 | `caching.explicit.max_breakpoints ≥ 1`；`ttl` 非空 |
| E3003 | `model.protocols ⊆ 已声明的 protocol`；`protocol_overrides` 的 key 必须是已声明协议 |
| E3004 | `echo.rule == mandatory` 时 `scope` 不能是 `none` |
| E3005 | `caching.mode ∈ {implicit,explicit,both,auto,none}`；`explicit` 时必须给 `marker` 或 `resource_api` |
| E3006 | `limits.max_input ≤ limits.context` |
| E3007 | `reasoning.levels` 里出现 `none` 时 `disable ≠ forbidden`（矛盾声明） |
| E3008 | `echo.unit` 与 `protocols` 兼容性：unit 的载体字段必须在某协议 `reasoning_output` 里存在 |
| W3009 | `caching.mode: implicit` 但 `usage_fields.cached` 缺失（无法观测命中） |
| W3010 | `echo.rule: mandatory` 但 `signature: none`（无法校验完整性） |

## 2. 文档级检查（`mdsl check`）

对每个文件/整个编译单元：
1. 语法（E1xxx）+ 未知节/键（E2xxx，严格 schema）。
2. 量纲检查：`limits.*` 必须是 tokens；`caching.pricing` 必须是 `x` 倍率或 money；
   TTL 必须是时间量。单位错误 → E2011。
3. 交叉引用：`base:`/`plan:`/`include:`/`protocols:` 全部解析。
4. enum 域：`levels` 等引用 `enum` 声明或内置域（spec/07 表）。
5. model ID 全局唯一；别名不冲突。
6. convert 表自洽：同一 (source, target) 内，同一规范特征不得既 `bind`/`map` 又 `drop`；
   `bind`/`map` 的目标字段必须在目标协议 `request_fields` 中登记（E2013）。
7. 内置约束 + 自定义约束求值。

## 3. 轨迹检查器（`mdsl plan`）

输入是一份**会话轨迹 JSON**（多个 turn，每 turn 一条规范请求 + 观测到的响应）：

```json
{
  "model": "anthropic/claude-sonnet-4-6",
  "turns": [
    { "request": { "...": "canonical request, 见 spec/07" },
      "response": { "reasoning_units": 2, "had_function_call": true,
                    "usage": { "input_tokens": 12000, "cache_read_input_tokens": 9000,
                               "cache_creation_input_tokens": 3000, "output_tokens": 800 } } }
  ]
}
```

对每个 turn 依次跑以下规则，输出诊断（`{code, severity, turn, message, evidence}`）：

### 3.1 上下文预算
| code | 检查 |
|---|---|
| P101 | `Σ(input_tokens of last N) + max_output ≤ limits.context`（超了 → error） |
| P102 | 估算输入（无 usage 时按 4 chars/token 启发式）> `limits.max_input` → warning |
| P103 | 上轮 `finish_reason == length` 且本次继续追加 → warning「输出被截断后未处理」 |

### 3.2 缓存
| code | 检查 | 依据 |
|---|---|---|
| P201 | 预测命中：本 turn 前缀与上 turn 的差异（消息增删改、system/tools 变化、`reasoning.effort`/`verbosity`/`json_schema` 变化）→ `cache.miss` + reason（`input_changed`/`settings_changed`/`effort_changed`/`tools_changed`/`ttl_expired`） | spec/03.2 失效矩阵 |
| P202 | `caching.mode == explicit` 且轨迹显示 breakpoint 数 < 1 → warning「该模型不会自动缓存」 |
| P203 | `caching.mode == explicit` 且 breakpoints > `max_breakpoints` → error |
| P204 | 前缀 tokens < `implicit.min_prefix` 或显式最小可缓存长度 → info「尚未达到可缓存长度」 |
| P205 | 观测：上轮 `cache_creation_input_tokens > 0` 且本 turn `cache_read_input_tokens == 0` 且前缀未变 → warning「写了没读到，检查 TTL/路由」 |
| P206 | 预估节省：`cache_read × (1 - pricing.read) - cache_write × (pricing.write - 1)`，输出净节省估算 |

### 3.3 推理链回传（核心）
| code | 检查 | 依据 |
|---|---|---|
| P301 | 上轮 `had_function_call == true` 且本 turn 未出现在 `echo` 要求的 units（请求里带的 reasoning 单元数 < 上轮产出数）→ **error** `echo.missing_mandatory` | spec/04.3 各厂事实 |
| P302 | `echo.rule == ignored`（如 DeepSeek 无 tools 场景）却回传了 reasoning unit → info「服务端会忽略且不计费」 |
| P303 | 回传的 unit 与上轮产出不一致（载荷哈希不同）→ error `echo.not_verbatim`（Anthropic/GLM/Kimi 逐字节要求） |
| P304 | `echo.prefix_binding == enforced` 且本 turn 修改了 signature 之前的 system/tools/messages → error |
| P305 | `reasoning.disable == forbidden` 但请求带了关闭值 → error（对照 400 行为） |
| P306 | 请求带 `reasoning.control: budget` 但 `budget ≥ limits.max_output` → error（E3001 的请求侧版本） |

### 3.4 字段支持与协议
| code | 检查 |
|---|---|
| P401 | 请求字段 ⊆（协议 `request_fields` − 模型 `protocol_overrides.unsupported`） |
| P402 | 使用了 `deprecated` 字段（如 `max_tokens`）→ warning |
| P403 | `io.stream` 但协议 `stream: none` → error |

### 3.5 约束
对本 turn 的 canonical request + 累积轨迹求值所有 `target: session/request` 约束。

## 4. 诊断输出契约

```jsonc
{
  "model": "anthropic/claude-sonnet-4-6",
  "ok": false,
  "diagnostics": [
    { "code": "P301", "severity": "error", "turn": 3,
      "message": "missing mandatory reasoning echo: 2 thinking blocks from turn 2 must round-trip verbatim",
      "evidence": { "expected_units": 2, "observed_units": 0,
                    "rule": "mandatory", "when": "tool_use_turn" } }
  ]
}
```

`mdsl plan` 的退出码 = 最高 severity：error→1，warning→2，info/ok→0。
CI 里可以直接用它守门：**「任何 Agent 会话回放一遍，回传和缓存必须合规」**。
