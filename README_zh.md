<p align="center">
    <a href="https://github.com/go-kratos/blades/actions"><img src="https://github.com/go-kratos/blades/workflows/Go/badge.svg" alt="Build Status"></a>
    <a href="https://pkg.go.dev/github.com/go-kratos/blades"><img src="https://pkg.go.dev/badge/github.com/go-kratos/blades" alt="GoDoc"></a>
    <a href="https://deepwiki.com/go-kratos/blades"><img src="https://deepwiki.com/badge.svg" alt="DeepWiki"></a>
    <a href="https://github.com/go-kratos/blades/blob/main/LICENSE"><img src="https://img.shields.io/github/license/go-kratos/blades" alt="License"></a>
</p>

# Blades

[English](./README.md)

Blades 是一个 Go 语言的事件驱动多模态 Agent 框架。它提供小而稳定的公开 Agent 接口、与模型厂商解耦的模型协议、工具执行、会话历史、Prompt 构建、上下文压缩、策略校验、生命周期 Hook，以及多 Agent Flow 编排。

Blades 适合把 LLM Agent 当作普通 Go 组件嵌入应用：输入输出显式、运行时可取消、Provider 适配停留在边界层，核心协议保持轻量，扩展点也各自收敛在独立包里。

## 为什么选择 Blades

- **事件优先的运行时**：应用通过 `event.Input` 和 `event.Output` 与 Agent 交互，覆盖流式文本、工具生命周期、call-local assistant 结束、turn 结束、错误和 `Done` 等事件。
- **Provider 无关的核心**：OpenAI、Anthropic、Gemini、MCP 和可观测集成都放在 `contrib/`，根模块不依赖任何模型厂商 SDK。
- **统一多模态协议**：`content.Part` 是 Event、模型消息和工具结果共享、可扩展的内容接口。
- **内置工具循环**：工具由 `tools.ToolSpec` 描述、由 `tools.Tool` 执行，可经过 policy 校验、hook 观测，并写回 session 历史。
- **可组合的 Agent**：使用 `flow/` 做顺序、并行、循环、路由和 deep flow 编排，也可以用 `blades.NewAgentTool` 把任意 Agent 包装成工具。

## 安装

Blades 需要 Go 1.26 或更高版本。

```sh
go get github.com/go-kratos/blades
go get github.com/go-kratos/blades/contrib/openai
```

每个 Provider 集成都是独立 Go module。按应用实际需要安装对应 contrib 模块：

```sh
go get github.com/go-kratos/blades/contrib/anthropic
go get github.com/go-kratos/blades/contrib/gemini
go get github.com/go-kratos/blades/contrib/mcp
```

## 快速开始

```go
package main

import (
    "context"
    "log"
    "os"

    "github.com/go-kratos/blades"
    "github.com/go-kratos/blades/contrib/openai"
    "github.com/go-kratos/blades/event"
)

func main() {
    provider := openai.NewChat("gpt-5",
        openai.WithAPIKey(os.Getenv("OPENAI_API_KEY")),
    )

    agent, err := blades.NewAgent(
        "assistant",
        blades.WithModel(provider),
        blades.WithInstruction("You are a concise, accurate assistant."),
    )
    if err != nil {
        log.Fatal(err)
    }

    result, err := blades.NewRunner(agent).Run(
        context.Background(),
        event.NewPrompt("What is the capital of France?"),
    )
    if err != nil {
        log.Fatal(err)
    }

    log.Println(result.Text())
}
```

## Agent 接口

所有运行时都实现同一个小接口：

```go
type Agent interface {
    Name() string
    Description() string
    Run(context.Context, <-chan event.Input) (<-chan event.Output, error)
}
```

`blades.NewAgent(name, opts...)` 会构建默认的 LLM Agent。如果需要完全自定义运行时，直接实现 `Agent` 即可继续被 `Runner`、`flow/` 或 `blades.NewAgentTool` 使用。

部分模型返回的完整 assistant message 只包含 `content.Thinking`。可通过 `blades.WithThinkingAsText(true)` 将这类内容在 `event.AssistantMessageEnd` 中暴露为 `content.Text`。混合内容消息不会被转换，streaming delta、turn result 和 session history 仍保留原始 thinking part。

## 运行时模块

| 包 | 职责 |
| --- | --- |
| `content/` | 共享的多模态 `Part` union，覆盖 text、blob、thinking、tool use 和 tool result。 |
| `event/` | 面向用户和应用层的输入输出事件，覆盖 prompt、steer、abort、streaming、tool、assistant response end、turn end、error 和 done。 |
| `model/` | 面向 Provider 的 request、message、chunk、response、usage、option 和 `model.Provider` 接口。 |
| `tools/` | 工具 spec、执行接口、resolver/filter 辅助能力和 tool context。 |
| `plugin/` | 组合提示词、工具、策略、Hook 和每轮工具规划。通过 `plugin/activator` 按需提供指令和工具。 |
| `skills/` | 按需加载 `SKILL.md` 指令、资源及相关工具。 |
| `session/` | append-only 模型消息历史和 context helper。 |
| `prompt/` | system prompt builder 和有序 section。 |
| `compact/` | 上下文压缩策略和模型驱动的 summary。 |
| `policy/` | 工具调用决策，例如 allow、deny、ask、modify。 |
| `hook/` | turn、model call、tool call 周围的生命周期回调。 |
| `flow/` | 顺序、并行、循环、路由和 deep flow 等 Agent 组合原语。 |
| `contrib/` | OpenAI、Anthropic、Gemini、MCP、OpenTelemetry 等 Provider 和集成模块。 |

## Provider

Provider 实现 `model.Provider`：

```go
type Provider interface {
    Name() string
    Generate(context.Context, *model.Request) (*model.Response, error)
    Stream(context.Context, *model.Request) iter.Seq2[*model.Chunk, error]
}
```

Provider 相关配置留在对应 contrib 模块里：

```go
provider := openai.NewChat("gpt-5",
    openai.WithAPIKey(os.Getenv("OPENAI_API_KEY")),
    openai.WithParallelToolCalls(true),
)
```

Agent 默认并发执行同一条 assistant 消息中的工具调用。在同一批次、同一作用域内，使用 `tools.Ordered(t)` 可让标记为有序的调用按模型输出顺序执行，使用 `tools.SerializeBy(t, "path")` 可让同一路径的调用串行执行。若希望模型每轮最多返回一个工具调用，可设置 `openai.WithParallelToolCalls(false)` 或 `anthropic.WithParallelToolCalls(false)`。

每个 turn 精确对应一次 primary `Provider.Stream` 调用及其可选 tool wave。每个完整响应都强制输出携带标准化 call-local usage 的 `event.AssistantMessageEnd`。`AssistantMessageEnd.Usage` 与 `TurnEnd.Usage` 直接使用 `model.Usage`，包括 provider 特有的 `Raw`。有工具时顺序固定为全部 `ToolEnd` → `AssistantMessageEnd` → `TurnEnd`；无工具时为 `AssistantMessageEnd` → `TurnEnd`。

## 工具与 Agent

工具暴露 schema 和 handler：

```go
type Tool interface {
    Spec() tools.ToolSpec
    Handle(context.Context, json.RawMessage) (*tools.Result, error)
}
```

使用 `blades.WithTools(...)` 为 Agent 绑定静态工具，使用 `blades.WithToolsResolver(...)` 动态解析工具，使用 `blades.WithPolicy(...)` 给工具调用加策略约束。任意 Agent 也可以被包装成工具：

```go
researcher, _ := blades.NewAgent("researcher", blades.WithModel(provider))
writer, _ := blades.NewAgent(
    "writer",
    blades.WithModel(provider),
    blades.WithTools(blades.NewAgentTool(researcher)),
)
_ = writer
```

## 插件

用 `blades.WithPlugins` 直接注册插件，模型从第一轮起就能使用插件的指令和工具。也可以通过[激活器](./docs/design-plugin.md)按需提供插件。每个目标插件至少要提供非空白指令、工具或 Resolver 中的一项。

```go
reports := plugin.New("reports",
    plugin.WithDescription("Guidance for writing reports."),
    plugin.WithInstruction("Lead with the main finding and cite the supporting evidence."),
)
files := plugin.New("files",
    plugin.WithDescription("Read and update workspace files."),
    plugin.WithTools(readFile, tools.SerializeBy(writeFile, "path")),
)
agent, err := blades.NewAgent("assistant",
    blades.WithModel(provider),
    blades.WithPlugins(activator.NewPlugin([]plugin.Plugin{reports, files})),
)
```

激活器将插件目录注入请求中首条用户消息的副本。激活 `reports` 后，`activate_plugins` 的结果会包含指令和 `"tools": []`，即使启用了内联工具也一样。激活 `files` 后，模型可从下一轮开始调用其工具。如果上下文压缩移除了激活结果，模型可以重新激活对应插件。调用权限由 `blades.WithPolicy` 控制。

如需构建业务自定义的激活器，可将 [`activator.Engine`](./plugin/activator/engine.go) 嵌入自定义插件中并自行提供 `Prompt` 或 `ContextInjector`。使用宿主插件名调用 `activator.NewEngine(targets, activator.WithName(name))` 构造引擎，并在 `Compile`、`NewRun` 和 `Merge` 中将返回的引擎重新包装为同一宿主类型；提升出的 `Tools` 和 `PlanTurn` 方法可直接提供标准的激活工具与可见性规则。

如需自定义激活工具 schema，可将 `engine.TargetTools()` 与自定义激活工具一同注册：在每轮规划时将 `state := engine.Restore(turn.Messages)` 绑定到该工具，并对同一快照调用 `state.Plan(ctx, turn.Tools, turn.Resolver)`；激活工具成功执行后，在所配置的激活工具名下返回 `state.Activate(ctx, identifiers)` 结果的 JSON 编码，下一轮即可从历史消息中恢复激活状态。

特性开关默认关闭。通过 `blades.WithFeatures` 配置插件工具命名空间和会话缓存键。内联工具声明和缓存映射需在 [OpenAI](./contrib/openai/README.md) 或 [Anthropic](./contrib/anthropic/README.md) Provider 上单独设置。

## Skills

Skills 用来把特定任务才需要的规则从常驻系统提示词中拆出去。Agent 启动时只看到精简目录，真正需要时再通过 `load_skill` 和 `load_skill_resource` 加载完整规则与资源。

```go
skillList, err := skills.NewFromDir("./skills")
if err != nil {
    return err
}
agent, err := blades.NewAgent(
    "assistant",
    blades.WithModel(provider),
    blades.WithSkills(skillList...),
)
```

每个 Skill 遵循 `SKILL.md` 目录格式，并可包含 `references/`、`assets/` 和 `scripts/`。内置工具可以读取脚本文件，但不会执行脚本。`blades.WithSkills(skillList...)` 注册默认 Skills 插件。匹配 `allowed-tools` 的业务工具在对应 Skill 成功加载后的下一轮才可见，调用权限仍由 `WithPolicy` 控制。

## 流式输出

应用需要增量输出时，可以使用 `Runner.RunStream`：

```go
out, err := blades.NewRunner(agent).RunStream(ctx, event.NewPrompt("Write a haiku."))
if err != nil {
    return err
}
for e := range out {
    switch v := e.(type) {
    case event.TextDelta:
        fmt.Print(v.Text)
    case event.AssistantMessageEnd:
        log.Printf("本次调用 usage: %+v", v.Usage)
    case event.Error:
        return v.Err
    }
}
```

如果应用需要在 Agent 运行过程中继续发送 steer 或 abort 等输入，可以使用 `Runner.RunLive`。

## 文档

- [文档索引](./docs/INDEX.md)
- [Event 系统与 Agent Loop](./docs/design-event-agent-loop.md)
- [Model 与 Provider](./docs/design-model-provider.md)
- [工具系统](./docs/design-tool-system.md)
- [Agent 组合与编排](./docs/design-agent-orchestration.md)
- [开发规范](./docs/DEVELOPMENT_GUIDE.md)

## 开发

根目录 `Makefile` 会发现所有 Go module，并逐个运行检查：

```sh
make tidy
make build
make test
make all
```

针对性迭代可以直接跑包级测试：

```sh
go test -race ./event
go test -race ./tests/agent
(cd contrib/openai && go test -race ./...)
```

## 许可证

Blades 使用 MIT 许可证，详见 [LICENSE](LICENSE)。
