# MDSL — Model Service Description Language

**纯 Go 零依赖的 LLM 模型与协议契约库**，为网关（`trochili`）与 Agent（`essence`）提供单一真相源。

```text
mdsl/
├── go.mod                  ← module github.com/weifeng233/mdsl（仅标准库）
├── catalog/                ← //go:embed 直接内嵌：4 大线协议 + 9 家原厂 24 模型
│   ├── enums.mdsl            内置枚举域
│   ├── protocols.mdsl        OpenAIChatCompletions / OpenAIResponses / AnthropicMessages / GeminiGenerateContent
│   └── *.mdsl                openai / anthropic / google / deepseek / qwen / glm / moonshot / minimax / xai
├── node.go                 ← 类型化 Node 树与合并/路径工具
├── parser.go               ← 原生 .mdsl 词法/语法解析器（含 protocol/convert/model/registry/policy）
├── catalog.go              ← 内嵌编译、继承解析、多路径查找、档位映射、协议转换警告与校验
├── contract.go             ← 运行期契约（Reasoning/Caching/Echo 规则求值）
├── audit.go                ← 会话轨迹审计（P1xx–P4xx）与人读能力卡（Explain）
├── cmd/mdsl/               ← 纯 Go CLI（check / models / protocols / explain / ir）
├── spec/ grammar/ schema/  ← 语言规范、EBNF 语法与 IR Schema
└── examples/               ← 规范请求与会话轨迹样例
```

## 快速使用

### 作为 Go 库引入

```go
import "github.com/weifeng233/mdsl"

cat, err := mdsl.LoadEmbedded()
m := cat.FindModel("deepseek-flash")
c := mdsl.ResolveContract(cat, mdsl.ModelMeta{Provider: "deepseek", ID: "deepseek-flash"})
fmt.Print(mdsl.Explain(c))
```

### CLI

```bash
go test ./...
go run ./cmd/mdsl check
go run ./cmd/mdsl models
go run ./cmd/mdsl protocols
go run ./cmd/mdsl explain deepseek/deepseek-flash
go run ./cmd/mdsl ir -o catalog.ir.json
```
