---
type: design
title: Plugin 扩展与按需工具激活系统
date: 2026-12-21
status: implemented
author: blades
parent: design-agent-framework.md
related: [design-agent-framework.md, design-tool-system.md, design-hook-extension.md, design-skills.md, design-model-provider.md]
tags: [agentos, plugin, skills, activator, inline-tools, concurrency, lanes]
---

# Plugin 扩展与按需工具激活系统

## 背景与动机

### 现状

Blades 核心已经按职责拆分为最小正交原语：`prompt.Builder`、`tools.Tool` / `tools.Resolver`、`policy.Policy`、`hook.Hook`、`compact.Compactor` 与 `model.ToolAnchors`。然而当开发者构建一个完整的高级 Agent 特性（例如 Skills 渐进式披露、按需工具激活器、带权限与工作区锁的文件系统套件、Memory 工具集、任务/计划管理）时，单一特性往往需要同时横跨多个扩展点：

1. **配套 System Prompt**（使用指南或轻量目录，如 `<available_skills>` / `<available_plugins>`）。
2. **一组内聚工具或动态 Resolver**，以及同批次调用间的并发/互斥调度规则（如同一路径的 `write_file` 与 `edit_file` 串行化）。
3. **Turn 级工具可见性裁剪与内联锚定（`model.ToolAnchors`）**，在压缩前估算真实 token 预算、在压缩后根据可见消息历史决定 `Request.Tools`、附加内联锚点并冻结当前 tool wave 的可执行工具集。
4. **插件自带的 `policy.Policy` 与 `hook.Hook`**，以及每次 `Agent.Run` 的独立运行态隔离。

此前 `skills/` 为了获得上述能力，不得不把 `*skills.Toolset`、`*skills.Runtime` 和 `skills.Disclosure` 直接硬编码进根包 `llmAgent`、`contextBuilder` 与 `agentLoop`。

### 问题

1. **根包耦合具体高级特性**：若每新增一种高级能力（如按需工具激活器 `activator`、Memory 插件、Workspace 插件）都修改 `llmAgent` 与 `contextBuilder`，根包会迅速膨胀并违背最小核心原则。
2. **Hook 无法覆盖工具披露与执行波次门控**：`hook.BeforeModel` 仅在压缩完成后修改 `*model.Request`，无法参与压缩前的工具集 token 计数，也无法向 `agentLoop` 贡献工具或过滤当前 tool wave 的 `execute.Runtime` 与 `tools.Resolver`。
3. **并行 Tool Wave 缺乏声明式顺序/资源互斥控制**：`agentLoop` 默认对单次响应中的所有 `ToolUse` 全并发启动 goroutine；当模型在同一批次发出顺序敏感调用（如连续发送消息）或同资源写操作（如对同一文件先 `write_file` 再 `edit_file`）时，缺少框架级的车道（lane）调度机制。

### 目标

- **Plugin 优先的高级特性抽象**：借鉴 LobeHub 插件分层思想，提供轻量、Go 惯用的 `plugin/` 包；高级能力统一封装为 `plugin.Plugin`，通过 `blades.WithPlugins(...)` 装配。
- **彻底解耦根包与 `skills/`**：根包运行循环与上下文构建器只依赖 `plugin/` 抽象，不再包含任何 `skills` 专属字段或分支；保留 `blades.WithSkills(...)` 作为 `WithPlugins(skills.NewPlugin(...))` 的便捷语法糖。
- **内建 LobeHub 风格按需插件激活器（`plugin/activator`）**：直接接收 `[]plugin.Plugin`，支持 `<available_plugins>` 目录注入、`activate_plugins` 按需激活、基于消息历史的确定性状态恢复、未激活调用的 `tools.ErrResolveFeedback` 引导，以及 通过 `model.ToolAnchors` 向支持内联声明的 Provider 提供锚点。
- **声明式 Tool-Wave 车道调度（`Ordered` / `SerializeBy`）**：在 `tools/` 与运行循环中支持同批次顺序执行车道与按参数值互斥车道，且不污染发往模型的 `tools.ToolSpec` JSON Schema。

## 方案设计

### 方案概述

新增核心能力包 `plugin/`，以单方法最小接口 `Plugin`（`Name() string`）为基座，通过可选小接口按需组合生命周期与 AgentOS 扩展缝隙：`Compiler`（接收 `CompileContext`）、`Validator`、`Merger`、`Runner`（单次 `Run` 隔离）、`Describer`、`PromptProvider`、`ContextProvider`、`ToolProvider`、`ResolverProvider`、`ModelRequestTransformer`（发送前转换请求）、`TurnPlanner`（压缩前后工具裁剪 + Resolver 门控 + `model.ToolAnchors`）、`PolicyProvider`、`HookProvider`。同时在 `tools/` 中引入纯框架侧调度元数据 `tools.Schedule`（`Ordered` / `SerializeBy` / `Scope`），插件工具自动以 `Plugin.Name()` 作为默认互斥作用域，由 `agentLoop` 在单次 tool wave 内按车道并发调度。

### 架构设计

```mermaid
flowchart TD
    subgraph Plugins["Capability Plugins"]
        SK["skills.Plugin (SKILL.md progressive disclosure)"]
        AC["activator.Plugin (on-demand activate_plugins)"]
        CU["Custom Domain Plugins (plugin.New / plugin.Base)"]
    end

    subgraph CorePlugin["plugin/ Package"]
        PI["Plugin + Lifecycle (Validator / Merger / Runner)"]
        CAP["Capabilities (Prompt / Tools / Resolver / TurnPlanner / Policy / Hook / ModelRequestTransformer)"]
    end

    subgraph RootRuntime["Root blades Runtime"]
        CB["contextBuilder (System + Pre/Post-Compact TurnPlan + ToolAnchors)"]
        AL["agentLoop (Hooks + Policy Chain + Lane Scheduler)"]
    end

    subgraph ToolsPkg["tools/ Package"]
        SC["ScheduledTool (Ordered / SerializeBy / Scope)"]
    end

    SK --> PI
    AC --> PI
    CU --> PI
    PI --> CAP
    CAP --> CB
    CAP --> AL
    SC --> AL
```

### 详细设计

#### 1. `plugin/` 核心接口与组合器

`plugin/` 仅向下依赖 `content`、`tools`、`model`、`prompt`、`policy`、`hook` 与 `github.com/go-kratos/feature`，不反向依赖根包 `blades`，保持包依赖图严格有向无环：

```go
package plugin

type Plugin interface {
    Name() string
}

// 构造期编译配置、校验与同名合并（如 Fork 时追加 Skills）
type CompileContext struct {
    Features model.Features
}

type Compiler interface {
    Compile(ctx CompileContext) Plugin
}

type Validator interface {
    Validate() error
}

type Merger interface {
    Merge(other Plugin) (Plugin, error)
}

// 单次 Agent.Run 运行态隔离；无状态插件无需实现
type Runner interface {
    NewRun(ctx context.Context) (Plugin, error)
}

// AgentOS 扩展能力（按需实现）
type DisplayNamer     interface { DisplayName() string }
type Describer        interface { Description() string }
type PromptProvider   interface { Prompt() prompt.Builder }
type ContextProvider  interface { ContextInjector() ContextInjector }
type ToolProvider     interface { Tools() []tools.Tool }
type ResolverProvider interface { Resolver() tools.Resolver }
type PolicyProvider   interface { Policy() policy.Policy }
type HookProvider     interface { Hook() hook.Hook }

type ContextInjector interface {
    InjectContext(ctx context.Context, messages []*model.Message) ([]*model.Message, error)
}

type TurnContext struct {
    Messages []*model.Message
    Tools    []tools.Tool
    Resolver tools.Resolver
}

type TurnPlan struct {
    Tools    []tools.Tool
    Resolver tools.Resolver
    Anchors  model.ToolAnchors
}

type ModelRequestTransformer interface {
    TransformRequest(ctx context.Context, req *model.Request) (*model.Request, error)
}

type TurnPlanner interface {
    PlanTurn(ctx context.Context, turn TurnContext) (TurnPlan, error)
}
```

为降低自定义插件编写成本，`plugin/` 同时提供：

- **`plugin.Base`**：可嵌入的基础结构体（提供 `Name()` 与 `SetName(name)`），所有内建/嵌入式插件统一提供 `DefaultPluginName` 与 `WithName(name)` 选项，允许在同一 Agent 上挂载多个命名实例。
- **`plugin.New(name, opts...)`**：函数式构造器（`WithDisplayName`、`WithDescription`、`WithInstruction`、`WithPrompt`、`WithContextInjector`、`WithTools`、`WithResolver`、`WithPolicy`、`WithHook`、`WithModelRequestTransformer`、`WithModelRequestTransformerFunc`、`WithTurnPlanner`、`WithTurnPlannerFunc`、`WithToolNameMaxLength`、`WithValidator`），数行代码即可把一组工具、提示词、策略与生命周期钩子封装为独立插件。
- **`plugin.ChainResolvers(resolvers...)`**：组合多个 `tools.Resolver`（保留 `tools.DynamicResolver` 能力；当某个 Resolver 返回 `tools.ErrResolveFeedback` 时，仅在后续 Resolver 均未命中该工具时才将引导错误返回给模型）。

#### 2. Tool-Wave 车道调度（`tools.Schedule`）

借鉴 LobeHub `LobeChatPluginApi` 的 `ordered` 与 `serializeBy` 设计，在 `tools/` 中新增纯框架侧调度声明（绝不序列化进模型可见的 `ToolSpec`）：

```go
package tools

type Schedule struct {
    // Ordered 将同作用域内标记为 Ordered 的调用放入同一 FIFO 车道按模型输出顺序串行执行。
    Ordered bool
    // SerializeBy 指定顶层 JSON 参数名（如 "path"）；同作用域且该参数非空值相同的调用进入同一互斥车道按顺序执行，不同资源值仍并发执行。
    SerializeBy string
    // Scope 限定 Ordered 与 SerializeBy 的协调命名空间；插件提供的工具在 Scope 为空时自动默认填充为 Plugin.Name()。
    Scope string
}

type ScheduledTool interface {
    Tool
    Schedule() Schedule
}

func WithSchedule(t Tool, s Schedule) Tool
func Ordered(t Tool) Tool
func SerializeBy(t Tool, arg string) Tool
```

在 `agentLoop.executeToolWave` 中：

1. `BeforeTool` 按模型输出顺序执行。车道规划读取 Hook 改写后的 `call.Input`。`Policy.Check` 在车道内执行，`Modify` 不会重新分组。
2. `event.ToolStart` 仍按源顺序发出。
3. 车道规划器将调用下标划分为若干车道（`[][]int`）：
   - `Ordered == true`：归入 `(Scope, ordered)` 车道，优先于 `SerializeBy`。
   - `SerializeBy` 指向顶层 JSON 字段，按 `(Scope, resource)` 分组。字符串去掉首尾空白，数字和布尔值使用文本形式，字段名不参与分组。
   - 其余调用各自独立单元素车道。
4. 每条车道启动一个 goroutine 顺序执行其内部调用，车道之间并发执行；`AfterTool` / `event.ToolEnd` 按完成顺序发出，最终 `content.ToolResult` 仍按源顺序写入 `Session`。

#### 3. 根包装配与运行流程

`blades.NewAgent` 与 `blades.Fork` 通过 `blades.WithPlugins(plugins ...plugin.Plugin)` 收集插件，并在构造阶段执行同名 `Merger` 合并、重名冲突检测与 `Validator.Validate()` 快速失败校验。

每次 `Agent.Run` 启动时：

1. 调用实现 `plugin.Runner` 的插件生成本次 Run 独立的插件实例切片。
2. 汇总静态工具、组合 `Resolver`。用 `plugin.ChainPolicies` 按插件注册顺序组合策略，最后执行 Agent 策略。拥有工具或 Resolver 的插件只检查自己的工具，纯策略插件可以检查所有工具。插件 Hook 先于 Agent Hook 执行。
3. 每个 Turn 在 `contextBuilder` 中：
   - 先构建 Agent 的系统提示词，再追加一个 `<plugins>` 块。非空 `Prompt()` 放入 `<plugin.instructions>`，否则使用非空 `Description()`。名称和描述会转义，指令按可信提示词原样嵌入，可包含 `<available_skills>` 等标记。
   - `FirstUserPrompt` 在首条用户消息前插入文本，`EveryUserPrompt` 与 `LastUserPrompt` 分别在每条和末条用户消息后追加文本。`TailUserPrompt` 追加到末尾的用户消息，若末尾为其他角色则新增用户消息。这些助手只修改请求视图。自定义 `ContextInjector` 也应复制要修改的消息及其内容。
   - **压缩前**：在执行 `ContextInjector` 后的请求消息视图上运行 `TurnPlanner.PlanTurn`。配置了 Compactor 时，按 `model.ContextWindow.Threshold()` 判断是否压缩（`Compactor` 仍作用在原始 `Session` 消息快照上，避免重复注入）。
   - **压缩后**：在压缩后的消息视图上重新执行 `ContextInjector` 并运行 `TurnPlanner.PlanTurn`，得到最终 `Request.Tools`、合并后的 `model.ToolAnchors`（写入 `Request.Options`），以及冻结给本次 `executeToolWave` 的工具集与 `Resolver` 快照。
   - **发送前**：所有 `BeforeModel` 完成后，主模型调用按注册顺序执行运行实例的 `ModelRequestTransformer.TransformRequest`，再将最终请求交给 Provider。转换只执行一次，不参与计数、压缩或工具授权。输入视为只读，未修改时直接返回原请求，改写时只复制受影响的字段和消息。例如图片可在此时转换为内联数据，避免改写会话历史。`AfterModel` 仍接收转换前的请求。转换失败或返回空请求会跳过 Provider 并通知 `AfterModel`。

#### 4. `skills/` 迁移为标准 Plugin

`skills/` 保持顶层包路径 `github.com/go-kratos/blades/skills` 与现有全部公开 API 不变，新增 `skills.NewPlugin(skillList []Skill, opts ...Option) *Plugin`：

- 嵌入 `plugin.Base` 并支持 `skills.WithName`、`skills.WithListToolName`、`skills.WithLoadToolName`、`skills.WithLoadResourceToolName`、`skills.WithSystemInstruction` 与 `skills.WithToolNameMaxLength`。
- 实现 `Plugin`（默认 `Name() == "skills"`）、`Compiler`、`Validator`、`Merger`、`Runner`、`PromptProvider`、`ToolProvider`、`TurnPlanner`。
- 根包 `agent.go`、`context_builder.go`、`agent_loop.go`、`fork.go` 移除所有 `skills` 字段与导入；`option.go` 中的 `blades.WithSkills(skillList...)` 简化为 `WithPlugins(skills.NewPlugin(skillList))`。

#### 5. `plugin/activator`（按需插件激活器）

新增 `github.com/go-kratos/blades/plugin/activator`，将重型插件、MCP 连接器或独立工具按需披露，直接复用 `plugin.Plugin` 而不引入平行的包装结构体：

- `activator.NewPlugin(plugins []plugin.Plugin, opts ...Option)` 和 `activator.New` 接收插件列表。可用 `activator.PluginFromTool(t)` 或 `activator.PluginsFromTools(ts...)` 将工具转成插件。
- 高级用法可通过 `activator.NewEngine(targets, activator.WithName(name))` 构建自定义激活器。宿主插件嵌入 `*activator.Engine`，自行决定目录位置和提示词，在 `Compile`、`NewRun` 和 `Merge` 中将返回的引擎包装为同一宿主类型。引擎提供目标校验、工具、Hook、策略和每轮规划，默认激活器也使用同一实现。
- 使用自定义激活工具时，可将 `Engine.TargetTools()` 与宿主工具一同注册。规划时通过 `Engine.Restore(turn.Messages)` 获取不可变快照，用 `State.Plan` 生成工具列表、Resolver 和锚点。工具调用 `State.Activate` 后，将 `activator.Result` 编码为 JSON 返回。成功结果随历史消息在下一轮生效。
- 目标插件至少要提供非空白指令、静态工具或 Resolver 中的一项。仅提供目录描述的插件无法激活。纯指令插件可用 `plugin.WithInstruction` 或 `plugin.WithPrompt` 定义，激活结果包含指令和 `"tools": []`，不新增工具或锚点。激活器在激活时列举 Resolver 工具，之后每次规划都刷新已激活的 Resolver。目标插件的 Hook 从 Run 启动时就参与组合。
- **固定前缀友好设计**：
  - 支持通过 `activator.WithName` 与 `activator.WithToolName` 自定义激活器插件标识（默认 `"activator"`）与激活工具名（默认 `"activate_plugins"`），可在同一 Agent 上并存多个独立激活器实例。
  - `Prompt()` 仅向 `<plugins>` 系统块注入静态的激活指引，`ContextInjector()` 通过 `plugin.FirstUserText` 将 `<available_plugins>` XML 目录注入首条用户消息副本，运行期绝不改写 `Request.System`。
  - 始终暴露激活引导工具（参数 `identifiers []string`、`reason string`），支持按精确插件 `Name()`、忽略大小写的 `Name()` / 唯一 `DisplayName()` 或唯一的静态工具名解析目标插件。默认将目标指令放在激活结果中。`activator.WithAnchorInstructions(true)` 将指令加入锚点，同时开启 Agent 的 `InlineTools` 时，只有本次激活提供了工具的插件才会在结果中省略指令。若 Provider 可能忽略锚点或回退到顶层工具，应保留默认设置。
- **基于消息历史的状态推导与内联锚定**：
  - `PlanTurn` 扫描当前可见 `Messages` 中成功的 `activate_plugins` `ToolResult`：未激活插件的工具从 `Request.Tools` 中隐藏；已激活插件的工具放行并生成指向首次激活 `ToolResult.ID` 的 `model.ToolAnchor`。按插件 ID 恢复时使用当前工具列表。若结果缺少调用 ID，静态工具和 Resolver 工具仍可见，但不生成锚点。若结果被压缩移除，则需重新激活。
  - 包装当前 turn 的 `tools.Resolver`：当模型在未激活（或同一并行波次）直接调用能确定所属插件的静态工具时，返回 `&tools.ErrResolveFeedback` 明确提示先调用 `activate_plugins` 激活对应插件。

工具可见性和调用权限分别由 `TurnPlanner` 和 `policy.Policy` 控制。激活插件不会授予额外权限。多个插件应使用不同的工具名，或开启命名空间以区分同名工具。

#### 6. Feature Gate 控制的插件工具命名空间（`FeatureToolNamespace`）

多插件装配场景下，不同插件或不同 MCP 连接器常暴露同名工具（例如多个连接器均提供 `search` 或 `list_issues`）。为消除跨插件工具重名冲突、同时避免破坏既有裸工具名行为，工具名命名空间改写通过 Feature Gate `plugin.FeatureToolNamespace`（`"ToolNamespace"`，默认 `false`）按需开启：

```go
gates, _ := model.ParseFeatureGates("ToolNamespace=true")
agent, err := blades.NewAgent(
    "assistant",
    blades.WithModel(provider),
    blades.WithFeatures(gates),
    blades.WithPlugins(githubPlugin, notionPlugin, actPlugin),
)
```

开启 `ToolNamespace=true` 时，对标 LobeHub `ToolNameResolver` 执行双向转换与容错修复：

- **出站名称编码（`plugin.MangleToolName` / `plugin.MangleTool`）**：
  - 插件工具统一编码为 `<plugin>____<tool>`（如 `skills____load_skill`、`activator____activate_plugins`；被 `activator` 托管的目标插件子工具按目标 `Plugin.Name()` 编码为 `<targetPlugin>____<tool>`）；直接通过 `blades.WithTools` 注册的根级工具保持原名不变。
  - 若分段包含 `[^A-Za-z0-9_-]` 字符、保留分隔符 `____` 或以 `MD5HASH_` 开头，通过 `plugin.NormalizeToolNameComponent` / `plugin.HashToolNameComponent` 自动哈希为 `MD5HASH_<12-hex>` 以满足严格模型的函数名校验。
  - 当总长度达到阈值（默认 `64`，可通过 `plugin.WithToolNameMaxLength(0)` 或给 `plugin.MangleToolNameWithMaxLen` 传入 0 来关闭长度压缩）时，依次对工具名分段与插件名分段执行 `MD5HASH_<12-hex>` 压缩。
  - 插件自有的 `Policy()` 自动解包自身 `NamespacedTool`，插件内部仍可按局部工具名编写策略规则；`skills` 的 `allowed-tools` 同时兼容局部原名与编码名匹配。
- **入站反向解析、容错修复与第三方公开函数（`plugin.UnmangleToolName` / `plugin.SplitToolName` / `plugin.ResolveToolCall` / `plugin.WrapRepairResolver` / `plugin.SquashToolName`）**：
  - **精确命中与哈希反查**：`ResolverProvider` 与 `plugin.UnmangleToolName` 自动拆分 `____` 并支持将 `MD5HASH_` 分段反查回原始 `(Plugin, Tool)` 或 `tools.Tool`。
  - **裸名回退（Bare-Name Fallback）**：若模型省略前缀直接输出裸工具名（如 `activate_plugins`），在当前 turn 已披露工具集中唯一匹配 `OriginalName` 时自动命中；若同时命中多个活跃插件的同名工具（如 `github____search` 与 `notion____search`），返回 `tools.ErrResolveFeedback` 提示模型改用完整工具名。
  - **分隔符纠错（Squashed Repair）**：若模型将 `____` 误写为 `~~__` 等变体，归一化比较字母数字序列并在当前 turn 披露工具集中唯一命中时自动修复。

## 致谢

特别感谢 [LobeHub](https://github.com/lobehub/lobe-chat) 团队在 Agent 插件分层与 Prompt Cache 工程实践上的开源探索。Blades 插件系统的多项核心设计直接受益于 LobeHub 代码库中的架构思路：

- **插件分层与系统提示词组织**（`@lobechat/builtin-tools`、`@lobechat/prompts`）：启发我们将高级 Agent 能力封装为自包含插件，并在 Blades 中收敛为语义清晰的 `<plugins><plugin name="...">...</plugin></plugins>` 系统块以维持稳定的缓存前缀。
- **按缓存生命周期划分的上下文注入器**（`@lobechat/context-engine`）：参考 `BaseFirstUserContentProvider`、`BaseEveryUserContentProvider`、`BaseLastUserContentProvider` 与 `BaseVirtualLastUserContentProvider` 的分层方式，在 `plugin/` 中抽象出 `ContextInjector` 及四档槽位构造器，使会话级动态目录与高频步级状态不再污染跨会话的 `Request.System`。
- **插件工具命名空间编码与容错反解**（`@lobechat/context-engine` `ToolNameResolver`）：通过 `<plugin>____<tool>` 命名空间隔离、`MD5HASH_` 非法字符与超长名称压缩，以及裸名回退和分隔符损坏修复，解决多插件同名工具冲突与模型拼写漂移问题。
- **按需激活与内联锚定协同**（`@lobechat/builtin-tool-activator`）：启发我们通过首条用户消息承载 `<available_plugins>` 目录、配合 `activate_plugins` 与历史锚点内联注入，在按需扩展大规模插件及其工具集的同时保持已有上下文的 Prompt Cache 命中。
- **Tool-Wave 车道调度**（`ordered` 与 `serializeBy`）：在不向模型暴露额外 Schema 字段的前提下，为单次并行工具调用波次提供顺序车道与同资源互斥车道控制。
