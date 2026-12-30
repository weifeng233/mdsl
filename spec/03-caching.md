# 03 · 缓存语义（caching）

缓存是「**前缀复用经济**」：请求的前缀与之前某次请求的前缀逐字节一致（且在 TTL 内、
未被驱逐、路由到同一端点），则前缀部分按折扣价计费。MDSL 把每个模型的缓存行为拆成
五个正交问题：**模式、怎么标记、标记放哪、活多久、什么会让它失效**。

## 1. mode：缓存模式

| `mode` | 语义 | 代表 |
|---|---|---|
| `implicit` | 自动前缀缓存，客户端零操作 | OpenAI（全系自动）、Gemini 2.5+、DeepSeek、GLM、Kimi、MiniMax 被动模式、xAI、Groq、Together、Fireworks |
| `explicit` | 必须客户端打标记，否则不缓存 | Anthropic `cache_control`、DashScope 显式标记、Bedrock `cachePoint`、阿里国际/部分 Qwen |
| `both` | 自动 + 可打标记增强/控制边界 | OpenAI GPT-5.6+（隐式断点+显式断点）、Gemini（隐式 + `cachedContents` 资源）、DashScope（显式+隐式互斥单请求择一） |
| `auto` | 由中间层（网关）代打标记 | Vercel AI Gateway `caching:'auto'` 对 Anthropic/MiniMax/Alibaba 自动加 `cache_control` |
| `none` | 不缓存 | 少数模型/部署 |

## 2. implicit（自动缓存）

```mdsl
caching {
    mode: implicit
    implicit: {
        min_prefix:    1_024 tokens      # 前缀下限，不足不缓存（各厂 512/1024/2048/4096 不等）
        prefix_scopes: [system, tools, messages]   # 哪些内容参与前缀
        granularity:   2_048 tokens      # 隐式断点按固定间隔（gpt-5.5 的做法）
        perturbation:  [reasoning_effort, verbosity, tools, text_format]  # 改这些=换前缀
    }
}
```

> 关键运维事实：**「达到最小长度」≠「命中」**。隐式缓存是 best-effort，可能因路由到
> 不同机器、请求频率（>15 req/min 溢出）、设置变化而 miss。契约里用
> `guarantee: none` 表达这一点。

## 3. explicit（显式缓存）

```mdsl
caching {
    mode: both
    explicit: {
        kind: breakpoint                 # breakpoint | resource | auto
        # —— breakpoint：在内容块上打标记 ——
        marker:      "prompt_cache_breakpoint"      # 字段名
        marker_at:   content_part                    # 打在哪：content_part | block | tool_def | message | system
        marker_shape: "{ mode: \"explicit\" }"      # 标记的字面形状（Anthropic: {type:"ephemeral",ttl}）
        scopes:      [instructions, messages, tools]   # 可打标的层级（Anthropic: tools→system→messages）
        max_breakpoints: 4
        lookback_window: 20                            # Anthropic 20-block lookback（连续 tool_use/result 各算 1 位）
        auto_last:  true      # 顶层 cache_control：自动把断点放最后一个可缓存块并随会话前移
        ttl:        ["5m", "1h"]                       # 可选 TTL
        ttl_default: "5m"
        pricing:    { write_5m: 1.25x, write_1h: 2x, read: 0.1x }
        warmup:     { method: "max_tokens=0", mutex: [stream, thinking, output_config.format] }  # 预热互斥项

        # —— resource：预创建缓存资源（Gemini cachedContents）——
        # kind: resource
        # resource_api: "POST /v1beta/cachedContents"
        # resource_fields: { model, contents, systemInstruction, tools, ttl, expireTime, displayName }
        # storage_price: $0.50 / 1M tokens / hour
        # reference_field: "cachedContent"
        # read_only_content: true        # 内容不可变
    }
    isolation: organization          # organization | account | api_key | session | none
    diagnostics: true               # 是否支持 miss 原因诊断
    usage_fields: { cached: "usage.cache_read_input_tokens", written: "usage.cache_creation_input_tokens" }
    ttl_refresh_on_hit: true        # 命中即免费续期（Anthropic/Kimi 行为）
    sticky_routing: false           # 网关级粘性路由（OpenRouter 10 分钟/会话）
}
```

### 3.1 三种显式缓存的形态

1. **breakpoint（断点式）**：在消息内容块/工具定义/system 上打 `cache_control` 标记，
   一次请求可打多个，服务端从长到短找最长命中前缀。上限通常 4 个
   （OpenAI 显式断点每请求最多写 4 个、查询考虑最近 80 个）。
2. **resource（资源式）**：先调 `cachedContents` API 创建命名缓存资源，请求里用
   `cachedContent: "cachedContents/{id}"` 引用。内容不可变、按 TTL 收存储费
   （Gemini 默认 1 小时 TTL、存储 $0.50–8.10 /1M tokens/hour 按模型档位）。
3. **auto（代打式）**：中间层自动插入断点。Vercel AI Gateway 的策略值得抄进契约：
   断点放在**最后一条消息**（写全量）+ **倒数第二条 user 消息或 system**（保稳定前缀），
   可用 `cache_anchor_items` 加第三个；`cache_ttl: "5m"|"1h"` 透传，不支持的值降级并
   在 `provider_metadata.gateway.warnings` 里回警告。

### 3.2 失效矩阵（invalidation）

写契约时把「改什么会让缓存失效」显式列出——这是排障时最贵的知识：

```mdsl
caching {
    invalidated_by: [
        { change: "tools_definitions",  affects: [tools, system, messages] },   # Anthropic 矩阵
        { change: "tool_choice",        affects: [system, messages] },
        { change: "reasoning_params",   affects: [messages], conditional: "model_dependent" },
        { change: "prefix_edit",        affects: [messages] },                   # 改/删/重排历史消息
        { change: "schema_or_effort_or_verbosity", affects: [everything] },      # OpenAI: text.format/effort/verbosity
        { change: "ttl_expiry",         affects: [everything] },
        { change: "provider_failover",  affects: [everything] }                  # 网关换 provider = 丢缓存
    ]
}
```

规则化表述（推荐）：`affects` 枚举 = `everything | tools | system | messages`，
`conditional` 表达「视模型而定」（如 thinking 参数变化在 keep-all/keep-last 模型上行为不同）。

## 4. 计价模型

缓存从来不是免费午餐，计费三件套：**写、读、存**。

```
uncached input  × 1.0     # 未命中部分
cached input    × read    # 命中部分（OpenAI 0.1x~0.5x；Anthropic 0.1x，Fable 5.1 0.025x）
cache write     × write   # 写部分（OpenAI GPT-5.6+ 1.25x；Anthropic 5m 1.25x / 1h 2x）
storage fee     × 时长     # 仅资源式（Gemini：$/1M tokens/hour）
```

用 `pricing { write, read, storage }` 声明倍率；`storage` 用 money+unit 表达
（`$0.50 / 1M tokens / hour`）。**网关视角**：OpenRouter 的 `cache_discount`
把「净节省」直接回给客户端（Anthropic 写为负折扣、读为正折扣），
`prompt_tokens_details.cached_tokens / cache_write_tokens` 是通用观测字段。

## 5. 会话缓存计划（policy）

单次请求的断点选择是战术问题，会话级计划才是战略：

```mdsl
policy "agent-loop" {
    caching {
        mode:   explicit
        place:  [tools, system, last_message]   # 自后向前的断点放置序列
        prefer_ttl: "1h"                        # 长任务用长 TTL：多花 0.75x 写费换 30 分钟+ 续命
        key:    "session_id"                    # 隔离 key：prompt_cache_key / session_id / x-grok-conv-id
        assume: { hit_rate_at_least: 0.8, observed_write: true }
    }
}
```

放置序列的语义：**从后往前**放 `max_breakpoints` 个断点。`last_message` 让下一轮
只付新增部分；`system`/`tools` 保底稳定前缀；`prefer_ttl` 与价格权衡必须连起来看
（Anthropic 1h 写 2x、读 0.1x：一次读就回本 0.9x）。

## 6. 从 vendor 事实到契约的映射速查

| 厂商 | mode | marker | max bp | TTL | min prefix | read/write |
|---|---|---|---|---|---|---|
| OpenAI（≤5.5） | implicit | 隐式断点 | — | 内存 5–10h | 1024 | 0.1–0.5x / 无写费 |
| OpenAI（5.6+） | both | `prompt_cache_breakpoint` | 4 | `30m` | 1024 | 0.1x（sol 0.05x）/ 1.25x |
| Anthropic | explicit | `cache_control{type:ephemeral}` | 4 | `5m`/`1h` | 512–4096（按模型） | 0.1x / 1.25x–2x |
| Gemini | both | `cachedContents` 资源 | — | 默认 1h | 2048（2.5） | 折扣价 + 存储费 |
| DeepSeek | implicit | 无 | — | 数小时–数天 | — | 折扣价 |
| Kimi | implicit | `prompt_cache_options{ttl}` | — | `5m`/`1h` | — | ~0.1x / 1x–2x |
| GLM / MiniMax / xAI / Groq | implicit 或 explicit（MiniMax Anthropic 端点） | 见 02 | | | 512–1024 | |
| Vercel Gateway | auto | 自动 `cache_control` | 2（+anchor） | `5m`/`1h` | 上游决定 | 上游决定 |
