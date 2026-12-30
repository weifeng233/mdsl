# 01 · 语法（Lexical & Grammar）

MDSL 是 brace-based 的块结构语言：**顶层是声明块，块内是 `key: value` 或嵌套块**。
设计目标是「一眼能读懂、写不错、好 diff」——和 Terraform HCL / Cap'n Proto schema 同一气质。

## 1. 词法

### 1.1 注释

```mdsl
# 行注释，到行尾
// 行注释，到行尾
/// 文档注释：附着到紧随其后的声明，进入 IR 的 doc 字段
/// 可以多行
model "demo/x" { }
```

### 1.2 标识符与路径

- 标识符：`[A-Za-z_][A-Za-z0-9_]*`
- **键路径**：标识符中允许 `.`，如 `limits.max_output: 128`，等价于嵌套块写法
  `limits { max_output: 128 }`。二者在 IR 里归一为同一棵树。
- **协议名 / 模型 ID**：协议名是标识符（`OpenAIChatCompletions`）；模型 ID 是字符串
  （`"openai/gpt-6-astra"`），因为 ID 里含 `/`。

### 1.3 字符串

- 双引号：`"..."`，支持 `\n \t \" \\ \/ \uXXXX`。
- 反引号 raw string：`` `C:\path` ``，不转义，用于 Windows 路径、正则等。

### 1.4 数字与量（quantity）

| 写法 | IR 表示 |
|---|---|
| `1024` | `{"type":"int","value":1024}` |
| `0.1` | `{"type":"float","value":0.1}` |
| `1_050_000` | 允许下划线分隔，值 `1050000` |
| `128_000 tokens` | quantity：`{"type":"quantity","value":128000,"unit":"tokens"}` |
| `30m` / `1h` / `24h` / `30d` | 时间量（duration） |
| `1024 MB` | 字节量 |
| `8000px` | 像素量 |
| `0.1x` | 倍率（rate，unit 为 `x`） |
| `$0.05` | 货币量：`{"type":"money","value":0.05,"currency":"USD"}` |

规则：**数字后紧跟（同行内，允许空格）一个字母开头的标识符 token，即构成量**。
跨行不合并。未登记的单位也能写（向前兼容），但 `check` 会对已知节做单位一致性校验。

### 1.5 字面量复合

```mdsl
flags: [text, image]                    # list
matrix: { read: 0.1x, write: 1.25x }    # map
neg: -5                                 # 负号
path: usage.input_tokens_details.cached_tokens
```

### 1.6 表达式（expression）

`when:` / `assert:` / `unless:` 接受布尔表达式。文法：

```
expr    := or
or      := and { "||" and }
and     := not { "&&" not }
not     := "!" not | cmp
cmp     := primary [ ( "==" | "!=" | "<" | "<=" | ">" | ">=" | "in" ) primary ]
primary := "(" expr ")" | path | literal | list
path    := ident { "." ident }          # 如 request.reasoning.effort、limits.max_output
literal := string | number | quantity | bool | ident
```

- `path` 在求值时对一个 **context 对象**做逐级查找；找不到即 `undefined`。
- `in` 右侧是 list：成员测试（`x in [a, b]`）。
- 裸标识符（如 `tools_present`）在 context 中解析为布尔。
- `==` 对不同 IR 标量类型：数字之间比数值，字符串/标识符比文本，quantity 比
  `value+unit`。未定义 `undefined` 与任何值比较为 `false`（不等于 `false`）。

## 2. 顶层声明

```
document := { item }
item  := docComment? ( import | enumDef | modelDef | protocolDef | policyDef
                     | constraintDef )
```

| 声明 | 形式 | 说明 |
|---|---|---|
| import | `import "./anthropic.mdsl"` | 引入另一文件的全部声明（按文件路径去重、循环检测） |
| enum | `enum Effort { none, minimal, low, ... }` | 符号枚举声明，供校验器做域检查 |
| protocol | `protocol OpenAIChatCompletions { ... }` | 线格式描述（spec/05） |
| model | `model "vendor/id" { ... }` | 模型契约（spec/02-04） |
| policy | `policy LongAgent { ... }` | 可复用会话策略（spec/03/04） |
| registry | `registry "openrouter" { ... }` | 网关/中转站自身行为（路由、粘性会话、共享 effort、缓存 auto），见 spec/05.6 |
| constraint | `constraint "budget<max_output" { ... }` | 命名约束（spec/06） |

多个文件编译成一份 IR：`{"documents":[...], "protocols":{...}, "models":{...}, "policies":{...}, "constraints":{...}, "enums":{...}}`。

## 3. model 块

```mdsl
model "vendor/model-id" {
    doc:            "..."                 # 可选的人类说明
    vendor:         "Vendor"
    family:         "family-name"
    aliases:        ["alias1", "alias2"]  # 旧名/别名，explain 时会提示
    expires:        "2027-01-01"          # 可选：下线日期
    base:           "vendor/other-model"  # 可选：继承另一个 model，深合并、子胜父
    protocols:      [OpenAIChatCompletions]           # 原生支持的线格式（必填）

    protocol_overrides { <ProtocolIdent> { ... } }    # 按协议的偏差（spec/05.4）

    capabilities { ... }     # 模态与工具能力（spec/02.1）
    limits      { ... }      # 上下文与输出（spec/02.2）
    reasoning   { ... }      # 推理控制（spec/02.3）
    caching     { ... }      # 缓存（spec/03）
    echo        { ... }      # 推理链回传（spec/04）
    usage       { ... }      # 用量字段路径（spec/05.2）
    constraints { "name" { ... } }                      # 行内约束（spec/06）
}
```

**未列出的节** → 校验器报 `unknown-section` 错误（严格 schema，防止拼写错误被静默忽略）。

## 4. policy 块

```mdsl
policy "long-agent" {
    caching {
        mode: explicit
        place:  [system, last_message]     # 断点放置计划
        ttl:    "1h"
        key:    "session"                  # 用什么做缓存隔离 key
    }
    echo {
        strategy: full                      # full | since_last_user | last_only | none
        verify_signature: true
    }
    session {
        state: stateless                    # stateless | server_state | hybrid
        history: append_only
    }
}
```

model 可以通过 `plan: "long-agent"` 引用策略；`plan` 与 model 内联的
`caching {}` / `echo {}` 合并时，**内联优先**。

## 5. base 继承

```mdsl
model "anthropic/claude-opus-4-5" { base: "anthropic/claude-4-5-base" ... }
```

合并规则：
- map/节：递归深合并；**list 不合并，直接覆盖**（list 是完备枚举，不是集合）。
- 标量：子覆盖父。
- `base` 链必须无环；被引用模型可来自 import 的其他文件。
- 引用了不存在的 base → `check` 报 `unknown-base`。

## 6. 字面量书写示例（风格）

```mdsl
/// 注释解释「为什么」，不复述字段名
capabilities {
    input {
        image: {
            formats: [jpeg, png, gif, webp]
            max_edge: 8000px
            max_bytes: 10 MB
            sources: [base64, url, file_id]
        }
        file: { pdf: true, kinds: [txt, md, json, csv, docx, xlsx, pptx] }
    }
    tools {
        functions: { parallel: true, strict: true }
        server:    [web_search, code_interpreter, image_generation]
    }
}
limits      { context: 1_048_576 tokens, max_output: 65_536 tokens }
reasoning   { control: budget, budget: { min: 128, max: 32_768, dynamic: -1 } }
caching     { mode: implicit, implicit: { min_prefix: 2048 tokens } }
echo        { rule: ignored, when: no_tools; rule: mandatory, when: tool_use }
```

> 注意最后一行：**同一个节允许多条目规则**（以 `rule:`/`when:` 组合表达条件化语义），
> 求值时按出现顺序取第一条匹配。所有节都支持这种「条件列表」写法，详见 spec/04.3。

## 7. 错误与容错

- 词法/语法错误带行列号，报 `E1xxx`；语义错误报 `E2xxx`；约束违反报 `W3xxx/E3xxx`。
- 一个文件出错不影响其他文件的解析结果（`check` 汇总全部错误后一次输出）。
- 未知 key 一律报错（严格模式），不做「静默忽略」——本语言的全部价值在于不错过任何一个字段。
