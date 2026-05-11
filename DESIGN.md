# go-statemachine 设计文档

## 概述

`go-statemachine` 是一个通用有向图状态机引擎。核心思路：**编译期定义状态图（Graph），运行时创建状态机实例（Machine），由管理器（Manager）以 key 统一管理多个实例生命周期**。

状态机实例按照预定义的有向图进行状态流转，不允许跳跃。**外部系统驱动状态转移：外部设置目标状态并可指定附带执行的自执行行动，状态机内部查找并执行对应的推进行动。** 行动分为 **推进行动**（Transition）和 **自执行行动**（SelfAction）。外部系统通过实现行动接口与状态机对接。

**节点可分组，同组节点共享截面与自执行行动。** 管理器支持持久化，崩溃后可恢复未完成的实例。

### 并发策略：裸结构体 + Actor 插件

核心状态机实例是**裸结构体**，内置并发访问检测——多 goroutine 无同步并发访问会直接 panic，和 Go 原生 `map` 行为一致。对于需要并发安全的场景，框架提供 **Actor 包装器**作为可选插件，通过 goroutine + channel 串行化所有变更操作，读操作通过原子快照无锁返回，对外暴露完全相同的接口。

两层分离：状态机逻辑（图遍历、hook/handler 执行）与并发策略（串行化、重入检测）是独立的正交关注点，拆分后各自简洁、可独立测试。

---

## 核心概念

### 状态图（Graph）

编译期构建的不可变有向图定义。一个 Graph 可被多个 Machine 实例共享。

- **系统定义的起始节点 `NodeStart`（`__start__`）**：所有状态机实例从此节点开始
- **系统定义的终止节点 `NodeEnd`（`__end__`）**：所有路径最终汇聚到此节点
- 起始和终止节点由系统常量定义，不可由用户配置
- 节点间的连接关系在构建时确定，运行时不可修改

### 状态节点（Node）

图中的一个顶点，代表一个确定的状态。

| 属性 | 说明 |
|------|------|
| `ID` | 节点唯一标识 |
| `Transitions` | 推进行动列表，按目标节点索引 |
| `SelfActions` | 命名自执行行动映射（name → handler），含 Group 展开后的自执行行动 |
| `OnEnter` | 进入截面列表：Group.OnEnter → Node.OnEnter，按序执行 |
| `OnExit` | 退出截面列表：Node.OnExit → Group.OnExit，按序执行 |

**一个节点的推进行动（子节点）数量不受限制。** 自执行行动数量同样不限。

### 节点组（Group）

一组节点的集合，共享相同的截面和自执行行动。

- **Group 截面包裹 Node 截面**：进入时 Group.OnEnter → Node.OnEnter；退出时 Node.OnExit → Group.OnExit
- **Group 自执行行动合并到节点自执行行动 map 中**：构建时展开，运行时透明，名称冲突则 Build 报错
- 一个节点最多属于一个 Group
- Group 是构建期的组织概念，`Build()` 后展开到各成员节点，运行时不存在独立的 Group 结构

### 行动（Action）

节点上挂载的操作单元。

| 类型 | 说明 |
|------|------|
| **推进行动（Transition）** | 执行后将状态推进到目标节点。触发当前节点 OnExit → 执行 Handler（若有）→ 进入目标节点 OnEnter。**Handler 可选**：不指定时为纯状态记录（事件模式） |
| **自执行行动（SelfAction）** | 通过名称标识，在当前节点执行操作，不改变状态。典型场景：自旋、重试、数据采集 |

行动处理逻辑由外部实现 `ActionHandler` 接口提供。

**TransitTo 可附带指定自执行行动名称**：若指定，先执行指定的自执行行动，再执行推进；若未指定，直接推进。

### 状态机截面（Machine Hook）

状态机实例级别的生命周期钩子，在 Graph 上定义，所有实例共享。

| 截面 | 触发时机 |
|------|----------|
| `OnMachineEnter` | 实例创建后、进入起始节点 OnEnter 之前 |
| `OnMachineExit` | 实例到达终止节点（Completed）或被取消（Cancelled）后触发 |

- 在 Builder 上通过 `b.OnMachineEnter()` / `b.OnMachineExit()` 设置
- `OnMachineExit` 对 Completed 和 Cancelled 都触发，Context 中可通过 Machine 状态区分
- 与节点截面独立，执行顺序：OnMachineEnter → NodeStart.OnEnter ... NodeEnd.OnExit → OnMachineExit

### 截面（Hook）与行动的区分

| | 截面（OnEnter / OnExit） | 行动（Action） |
|---|---|---|
| **触发方式** | 状态变更时自动触发 | 显式触发（外部调用驱动） |
| **语义** | 生命周期回调，处理节点进入/退出的副作用 | 业务操作，执行实际工作 |
| **是否影响状态** | 不影响 | 推进行动改变状态，自执行行动不改变 |
| **执行时机** | 进入节点之后 / 离开节点之前 | 经调度后执行 |

**结论：截面和行动分离。** 截面是被动的生命周期钩子，行动是主动的业务操作，职责不同，不应混为一体。

### 持久化（Persistence）

支持将状态机实例的运行状态持久化到外部存储，崩溃后通过管理器恢复。

- **自动快照**：每次成功的写操作（`TransitTo`、`RunSelf`、`Cancel`、`ForceState`）后自动保存快照到 Store
- **崩溃恢复**：启动时调用 `Manager.Recover()` 从 Store 加载所有未完成实例，恢复到最后已知状态继续运行
- **完成清理**：实例到达终止节点或被取消后，自动从 Manager 的 map 中移除并从 Store 删除快照
- **存储接口**：由外部实现 `Store` 接口，适配不同存储后端（Redis、MySQL、文件等）
- **可选启用**：不配置 Store 时，Manager 行为与无持久化时完全一致

### context.Context 集成

所有运行时方法（Machine、Manager、Store）的第一个参数为 `context.Context`，支持：

- **取消传播**：通过 `ctx.Done()` 感知调用方取消
- **超时控制**：通过 `ctx.Deadline()` 读取截止时间
- **值传递**：通过 `ctx.Value()` 传递请求级元数据（trace ID 等）

`Context` 结构体嵌入 `context.Context`，Handler 和 Hook 通过 `ctx.Done()`、`ctx.Value()` 等方法直接访问 Go 上下文。

---

## 模块设计

### 项目结构

```
go-statemachine/
├── go.mod
├── statemachine.go     // 核心类型：NodeID, MachineState, Machine 接口, Context, ActionHandler, Hook, Snapshot, 常量
├── node.go             // TransitionDef, NodeDef, GroupDef 定义
├── graph.go            // Graph 不可变有向图
├── builder.go          // Builder（Gin 风格闭包 API）
├── machine.go          // machine 裸结构体（非并发安全）
├── actor.go            // actor 包装器（并发安全，可选插件）
├── manager.go          // Manager：key → Machine 映射管理 + Store 接口
├── store.go            // Store 持久化接口
├── errors.go           // 所有错误定义
├── statemachine_test.go
└── cmd/example/main.go
```

单包 `statemachine`，所有类型定义和逻辑在同一个包内，对外暴露简洁的 API。

---

## 类型定义

### 基础类型

```go
package statemachine

import "context"

type NodeID string

// 系统定义的起始和终止节点，所有状态图共用，不可由用户配置。
const (
    NodeStart NodeID = "__start__"
    NodeEnd   NodeID = "__end__"
)
```

### Machine 接口

`Machine[T]` 是状态机实例的**操作接口**。所有用户代码通过此接口与状态机交互。
裸实现 `*machine[T]`（非并发安全）和 Actor 包装 `*actor[T]`（并发安全）均实现此接口。

接口是使 Manager 能透明管理两种实现的关键——Manager.Create/Get 返回 `Machine[T]`，用户代码无需关心底层是裸实例还是 Actor。

```go
// Machine 是状态机实例的操作接口。
// New() 返回裸实现，并发访问直接 panic（同 Go map）。
// NewActor() 返回并发安全的 Actor 实现。
type Machine[T any] interface {
    // 身份
    ID() string

    // 读取状态
    CurrentNode() NodeID
    State() MachineState
    IsCompleted() bool
    Snapshot() Snapshot[T]
    BuildContext(ctx context.Context, event any) Context[T]

    // 变更操作
    TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error
    RunSelf(ctx context.Context, name string, event any) error
    Cancel(ctx context.Context, force bool) error
    ForceState(ctx context.Context, targetNode NodeID) error

    // 生命周期
    Close() error // 释放资源；裸实现为 no-op，Actor 停止 event loop。关闭后变更返回 ErrMachineNotRunning
}
```

### Handler 接口

```go
type ActionHandler[T any] interface {
    Execute(ctx Context[T]) error
}

type ActionHandlerFunc[T any] func(ctx Context[T]) error

func (f ActionHandlerFunc[T]) Execute(ctx Context[T]) error { return f(ctx) }

type Hook[T any] func(ctx Context[T]) error

// Context 嵌入 context.Context，Handler 和 Hook 可通过 ctx.Done()、ctx.Value() 等
// 直接访问 Go 标准库上下文。T 为用户自定义的元数据类型，编译期类型安全。
type Context[T any] struct {
    context.Context
    MachineID   string
    CurrentNode NodeID
    State       MachineState
    Metadata    T
    Event       any
}
```

### 推进行动定义

```go
// TransitionDef 一条推进行动（边）的定义
type TransitionDef[T any] struct {
    Target   NodeID              // 目标节点
    Handlers []ActionHandler[T]  // 可选：空切片表示纯状态记录（事件模式）
}
```

### 节点组定义

```go
// GroupDef 构建期的节点组定义，Build() 后展开到各成员节点
type GroupDef[T any] struct {
    Name        string
    OnEnter     Hook[T]                        // 组共享进入截面
    OnExit      Hook[T]                        // 组共享退出截面
    SelfActions map[string]ActionHandler[T]    // 组共享命名自执行行动
}
```

### 节点定义

```go
type NodeDef[T any] struct {
    ID          NodeID
    Transitions []TransitionDef[T]            // 推进行动列表
    SelfActions map[string]ActionHandler[T]   // 命名自执行行动（Group 展开 + Node 自身）
    OnEnter     []Hook[T]                     // 进入截面列表
    OnExit      []Hook[T]                     // 退出截面列表
}
```

### 状态图

```go
// Graph 不可变的状态图定义，编译期构建，运行时共享。
// 起始和终止节点由系统常量 NodeStart/NodeEnd 确定，Graph 不存储 start/end 字段。
type Graph[T any] struct {
    nodes          map[NodeID]*NodeDef[T]
    onMachineEnter Hook[T]
    onMachineExit  Hook[T]
}
```

### 裸状态机实例（machine）

`machine[T]` 是 Machine 接口的裸实现。**内置并发访问检测**，和 Go 原生 `map` 的 `hashWriting` 标志机制相同——并发访问直接 panic，不是返回 error。单 goroutine 顺序调用时，这是最简单、最高效的形式。

```go
type MachineState int

const (
    MachineRunning   MachineState = iota
    MachineCompleted
    MachineCancelled
)

// machine 是 Machine[T] 接口的裸实现，非并发安全。
// 未导出，通过 New() 构造函数创建，返回 Machine[T] 接口。
type machine[T any] struct {
    id            string
    graph         *Graph[T]
    current       NodeID
    state         MachineState
    cancelPending bool
    metadata      T
    onPersist     func(context.Context, Snapshot[T]) error
    writing       atomic.Uint32  // 并发访问检测（同 Go map 的 hashWriting）
}
```

**对比当前设计变更的字段：**

| 字段 | 变更 | 说明 |
|----------|--------|----------|
| `mu sync.Mutex` | 移除 | 裸结构体无需同步原语 |
| `busy bool` | 替换为 `writing atomic.Uint32` | 旧 `busy` 返回 `ErrMachineBusy`（民主协商）；新 `writing` 直接 panic（和 map 一样诚实——并发访问裸结构体是 bug，不是“繁忙”） |
| `ctxKey *struct{}` | 移至 Actor 层 | 重入检测是并发层职责 |

### Actor 包装器（actor）

`actor[T]` 是 Machine 接口的并发安全实现。内部持有一个 `*machine[T]` 和一个 event loop goroutine，所有操作通过 channel 串行化，消除并发冲突。

```go
// actor 是 Machine[T] 接口的并发安全实现。
// 未导出，通过 NewActor() 构造函数创建，返回 Machine[T] 接口。
type actor[T any] struct {
    inner  *machine[T]
    ops      chan op          // 变更操作信箱（unbuffered）
    quit     chan struct{}    // Close 信号
    done     chan struct{}    // event loop 退出信号
    ctxKey   *struct{}        // 每实例唯一，context.Value 重入检测键
    closed   atomic.Int32     // 0=运行中 1=已关闭
    snapshot atomic.Value     // 存储 Snapshot[T]，read 方法从此处无锁读取
}

type op struct {
    fn   func()
    done chan struct{}
}
```

### 快照

```go
// Snapshot 状态机实例的可序列化快照，用于持久化与恢复
type Snapshot[T any] struct {
    MachineID     string       `json:"machine_id"`
    CurrentNode   NodeID       `json:"current_node"`
    State         MachineState `json:"state"`
    CancelPending bool         `json:"cancel_pending"`
    Metadata      T            `json:"metadata"`
}
```

### 持久化接口

```go
// Store 外部存储接口，由使用方实现以适配不同后端。
// 所有方法的第一个参数为 context.Context，支持取消和超时控制。
type Store[T any] interface {
    Save(ctx context.Context, key string, snapshot Snapshot[T]) error
    Load(ctx context.Context, key string) (Snapshot[T], error)
    Delete(ctx context.Context, key string) error
    ListAll(ctx context.Context) (map[string]Snapshot[T], error)
}
```

### 管理器

Manager 通过 `wrap` 工厂函数决定并发策略。默认返回裸实例；配置 `WithActor()` 后返回 Actor 包装。Manager 对外统一返回 `Machine[T]` 接口，调用方无感知。

```go
type Manager[T any] struct {
    graph    *Graph[T]
    machines map[string]Machine[T]                // Machine 接口，可能是裸实例或 Actor
    store    Store[T]                             // 可选，nil 表示不持久化
    wrap     func(*machine[T]) Machine[T]         // 工厂：裸模式返回 *machine，Actor 模式返回 *actor
    mu       sync.RWMutex
}
```

---

## API 设计

### Graph 构建（Gin 风格闭包 API）

```go
b := NewBuilder[OrderMeta]()

// NodeStart 是系统常量，必须由用户声明并配置 Transition
b.Node(NodeStart, func(n *NodeBuilder[OrderMeta]) {
    n.Transition("created", initHandler)
})

b.Node("created", func(n *NodeBuilder[OrderMeta]) {
    n.OnEnter(func(ctx Context[OrderMeta]) error {
        log.Println("进入 created 状态")
        return nil
    })
    n.Transition("paid", payHandler)
    n.Transition("cancelled", cancelHandler)
})

// 节点组：组内节点共享截面和自执行行动
b.Group("fulfillment", func(g *GroupBuilder[OrderMeta]) {
    g.OnEnter(func(ctx Context[OrderMeta]) error {
        log.Println("进入 fulfillment 组节点")
        return nil
    })
    g.OnExit(func(ctx Context[OrderMeta]) error {
        log.Println("离开 fulfillment 组节点")
        return nil
    })
    g.Self("audit", auditHandler) // 组共享命名自执行行动

    g.Node("paid", func(n *NodeBuilder[OrderMeta]) {
        n.Self("retry", retryPayment)            // 节点独有命名自执行行动
        n.Transition("shipped", shipHandler)
    })
    g.Node("shipped", func(n *NodeBuilder[OrderMeta]) {
        n.Transition(NodeEnd, completeHandler)    // 转移到系统终止节点
    })
})

b.Node("cancelled", func(n *NodeBuilder[OrderMeta]) {
    n.Transition(NodeEnd)  // 无 Handler，纯状态记录（事件模式）
})

// NodeEnd 如果未声明，Build() 会自动创建为空终止节点

// 状态机级别截面
b.OnMachineEnter(func(ctx Context[OrderMeta]) error {
    log.Printf("状态机 %s 启动", ctx.MachineID)
    return nil
})
b.OnMachineExit(func(ctx Context[OrderMeta]) error {
    log.Printf("状态机 %s 结束", ctx.MachineID)
    return nil
})

// 不再需要 .Start().End()，起止由系统常量决定
g, err := b.Build()
```

**构建时 Group 展开规则：**

以上例中 `paid` 节点为例，展开后等价于：

```go
NodeDef[OrderMeta]{
    ID: "paid",
    Transitions: []TransitionDef[OrderMeta]{
        {Target: "shipped", Handler: shipHandler},
    },
    SelfActions: map[string]ActionHandler[OrderMeta]{
        "audit": auditHandler,      // Group 自执行行动
        "retry": retryPayment,      // Node 自执行行动
    },
    OnEnter: []Hook[OrderMeta]{groupEnterHook, nodeEnterHook},
    OnExit:  []Hook[OrderMeta]{nodeExitHook, groupExitHook},
}
```

**Builder 在 `Build()` 时执行校验：**
- `NodeStart` 节点必须声明（用户必须配置起始 Transition）
- `NodeEnd` 若未声明则自动创建为空终止节点
- `NodeEnd` 节点不得有 Transition 行动
- 所有 Transition 的 Target 节点存在
- 图的可达性检查（从 NodeStart 可达所有节点，所有节点可达 NodeEnd）
- 同一节点不得出现在多个 Group 中
- Group 与 Node 的自执行行动名称不得冲突

### Machine 实例

```go
ctx := context.Background()

// ── 裸模式（默认）──────────────────────────────────
// 返回 Machine[T] 接口，底层是 *machine[T]，非并发安全。
m := statemachine.New[OrderMeta]("order-123",
    g,
    statemachine.WithMetadata(OrderMeta{OrderID: "123"}),
)
defer m.Close() // no-op，但保持 defer Close 的习惯

m.TransitTo(ctx, "created", nil)   // __start__ → created
m.TransitTo(ctx, "paid", nil)      // created → paid
m.TransitTo(ctx, "shipped", nil)   // paid → shipped
m.TransitTo(ctx, sm.NodeEnd, nil)  // shipped → __end__ (completed)

// ── Actor 模式（并发安全）────────────────────────────
// 先创建裸实例，再用 NewActor 包装。
raw := statemachine.New[OrderMeta]("order-456", g)
a := statemachine.NewActor(raw)    // 启动 event loop goroutine
defer a.Close()                     // 停止 event loop

// 多个 goroutine 可安全并发调用
a.TransitTo(ctx, "created", nil)   // 串行化执行
a.RunSelf(ctx, "audit", nil)       // 排队等待

// ── 通过 Manager（推荐）───────────────────────────────
// Manager 统一管理创建、持久化、Actor 包装。
mgr := statemachine.NewManager(g, statemachine.WithActor[OrderMeta]())
m, _ := mgr.Create(ctx, "order-789",
    statemachine.WithMetadata(OrderMeta{OrderID: "789"}),
)
// m 是 Machine[T] 接口，底层自动包装为 Actor
m.TransitTo(ctx, "created", nil) // 并发安全
```

### 对外暴露接口

#### 1. 构造函数

```go
// New 创建裸状态机实例（Machine[T] 接口），从 NodeStart 开始。非并发安全。
func New[T any](id string, g *Graph[T], opts ...Option[T]) Machine[T]

// NewActor 将裸实例包装为并发安全的 Actor。启动 event loop goroutine。
// 构造时存储初始快照到 atomic.Value，确保 read 方法立即可用。
// m 必须是 New() 或 FromSnapshot() 返回的裸实例。
func NewActor[T any](m Machine[T]) Machine[T]

// FromSnapshot 从快照恢复裸实例。
func FromSnapshot[T any](g *Graph[T], snap Snapshot[T]) Machine[T]
```

#### 2. 状态转移（外部驱动）

```go
// TransitTo 外部驱动状态转移到目标节点
// ctx: Go 标准上下文，支持取消和超时
// event: 单次调用瞬态数据，通过 ctx.Event 传递给所有 handler/hook；不需要时传 nil
// selfActions: 可选，指定在转移前执行的自执行行动名称
func TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error
```

#### 3. 自执行行动

```go
// RunSelf 触发当前节点上指定名称的自执行行动
// event: 单次调用瞬态数据，通过 ctx.Event 传递；不需要时传 nil
func RunSelf(ctx context.Context, name string, event any) error
```

#### 4. 取消

```go
// Cancel 取消状态机实例
// force=true: 立即设为 Cancelled，触发 OnMachineExit
// force=false: 设置 cancelPending 标记，下一次 TransitTo 时生效
func Cancel(ctx context.Context, force bool) error
```

#### 5. 状态校正

```go
// ForceState 强制校正到指定节点，绕过图规则，不执行 Hook/Handler
// 清除 cancelPending。targetNode 必须是图中存在的节点
func ForceState(ctx context.Context, targetNode NodeID) error
```

#### 6. 查询

```go
func ID() string
func CurrentNode() NodeID
func State() MachineState
func IsCompleted() bool
func Snapshot() Snapshot[T]
func BuildContext(ctx context.Context, event any) Context[T]
```

#### 7. 生命周期

```go
// Close 释放资源。裸实例为 no-op；Actor 停止 event loop 并等待退出。
// 已关闭的 Actor：变更方法一律返回 ErrMachineNotRunning；读方法从原子快照返回最后已知状态。
func Close() error
```

### Manager 接口

```go
func NewManager[T any](g *Graph[T], opts ...ManagerOption[T]) *Manager[T]

type ManagerOption[T any] func(*Manager[T])

// WithStore 启用持久化。
func WithStore[T any](s Store[T]) ManagerOption[T]

// WithActor 启用 Actor 模式，所有通过 Manager 创建的实例自动包装为 Actor。
func WithActor[T any]() ManagerOption[T]

type Option[T any] func(*machine[T])

func WithMetadata[T any](m T) Option[T]

// WithOnPersist 设置持久化回调（仅用于无 Manager 的独立使用场景）。
func WithOnPersist[T any](fn func(context.Context, Snapshot[T]) error) Option[T]

// Create 创建状态机实例，返回 Machine[T] 接口。
// 裸模式返回 *machine[T]；Actor 模式返回 *actor[T]。调用方无感知。
func (mgr *Manager[T]) Create(ctx context.Context, key string, opts ...Option[T]) (Machine[T], error)

// Get 查询实例，返回 Machine[T] 接口。
func (mgr *Manager[T]) Get(key string) (Machine[T], bool)

func (mgr *Manager[T]) Cancel(ctx context.Context, key string, force bool) error

func (mgr *Manager[T]) ForceState(ctx context.Context, key string, targetNode NodeID) error

func (mgr *Manager[T]) Recover(ctx context.Context) error

func (mgr *Manager[T]) Range(fn func(key string, m Machine[T]) bool)
```

#### 取消机制

**裸实例（无并发）：**

| 模式 | 行为 |
|------|------|
| **强制取消** | 立即 state = Cancelled → OnMachineExit → persist |
| **非强制取消** | 设置 `cancelPending` 标记。下次 TransitTo 触发 |

**Actor 模式（并发安全）：**

| 模式 | 行为 |
|------|------|
| **强制取消** | Cancel 操作排队进入 channel。等待任何 in-flight 操作完成后立即执行取消。**force=true 永远意味着真正的强制取消**，不会退化为 cancelPending |
| **非强制取消** | Cancel 操作排队进入 channel。执行时设置 `cancelPending` 标记 |

**对比旧设计的改进：** 旧设计中 `Cancel(force=true)` 在 busy 时退化为 cancelPending，是一个语义泄漏。新设计中 Actor 串行化保证 force=true 始终立即生效——用户请求强制取消，就一定得到强制取消。

---

## 执行流程图

### 整体生命周期

```mermaid
graph TB
    subgraph "Graph (编译期定义，不可变)"
        NodeStartN["__start__"] -->|Transition| Node1
        Node1 -->|Transition| Node2
        Node2 -->|Transition| Node3
        Node3 -->|Transition| NodeEndN["__end__"]
    end

    Graph["Graph"] --> NewManager["NewManager(graph, opts...)"]
    NewManager --> Manager

    subgraph "Manager (key → Machine[T] 接口)"
        Manager -->|"Create(ctx, 'id-1')"| M1["Machine-1\n(裸 or Actor)"]
        Manager -->|"Create(ctx, 'id-2')"| M2["Machine-2\n(裸 or Actor)"]
    end

    External["外部系统"] -->|"m.TransitTo(ctx, 'Node1')"| M1
    External -->|"mgr.Get('id-1')"| Manager
    External -->|"mgr.Cancel(ctx, 'id-2', force)"| Manager
```

### Machine 接口路由

```mermaid
graph LR
    User["调用方"] -->|"m.TransitTo()"| MI{Machine 接口}
    MI -->|裸模式| Bare["*machine[T]\n直接执行"]
    MI -->|Actor 模式| Actor["*actor[T]\nchannel 串行化"]
    Actor -->|"ops channel"| Loop["event loop goroutine"]
    Loop -->|调用| Bare2["*machine[T]\n直接执行"]
```

### 状态转移流程（TransitTo · 裸实例）

不再有 split-phase locking、acquireBusy/releaseBusy。纯线性执行流：

```mermaid
flowchart TD
    A["TransitTo(ctx, target, event, selfActions...)"] --> B{"state == Running?"}
    B -->|否| E1["❌ ErrMachineNotRunning"]
    B -->|是| CP{"cancelPending?"}
    CP -->|是| CPC["state = Cancelled\nOnMachineExit → persist"]
    CPC --> E4["❌ ErrCancelPending"]
    CP -->|否| C{"查找 Transition → target"}
    C -->|找不到| E2["❌ ErrNoTransition"]
    C -->|找到| D{"验证 selfActions 名称"}
    D -->|无效| E3["❌ ErrSelfActionNotFound"]
    D -->|有效| SA["执行 selfActions"]
    SA -->|失败| F1["❌ 返回错误，状态不变"]
    SA -->|成功| EXIT["执行 OnExit 截面"]
    EXIT -->|失败| F2["❌ 返回错误，状态不变"]
    EXIT -->|成功| HANDLER["执行 Transition Handlers"]
    HANDLER -->|失败| F3["❌ 返回错误，状态不变"]
    HANDLER -->|成功| COMMIT["━━ 提交点 ━━\ncurrent = target"]
    COMMIT --> ENTER["OnEnter 截面"]
    ENTER --> J{"target == NodeEnd?"}
    J -->|是| K["state = Completed\nOnMachineExit"]
    K --> PERSIST["persist snapshot"]
    J -->|否| PERSIST
    PERSIST --> DONE["返回 postErr"]
```

### 状态转移流程（TransitTo · Actor 包装）

```mermaid
flowchart TD
    A["actor.TransitTo(ctx, target, event, selfActions...)"] --> RE{"ctx 含 actor.ctxKey?"}
    RE -->|是·重入| DIRECT["直接调用 machine.TransitTo\n（跳过 channel）"]
    RE -->|否| CL{"actor.closed?"}
    CL -->|是| DIRECT2["直接调用 machine.TransitTo\n（返回状态错误）"]
    CL -->|否| ENRICH["enrichedCtx = ctx + actor.ctxKey"]
    ENRICH --> SEND["发送 op 到 channel"]
    SEND --> WAIT{"select"}
    WAIT -->|"op.done"| RESULT["返回结果"]
    WAIT -->|"ctx.Done()"| TIMEOUT["返回 ctx.Err()"]
    WAIT -->|"actor.done"| DIRECT3["Actor 已关闭\n直接调用 machine.TransitTo"]
```

### 自执行行动流程（RunSelf）

```mermaid
flowchart TD
    A["RunSelf(ctx, name, event)"] --> B{"state == Running?"}
    B -->|否| E1["❌ ErrMachineNotRunning"]
    B -->|是| C{"SelfActions[name]\n存在?"}
    C -->|否| E2["❌ ErrSelfActionNotFound"]
    C -->|是| E["执行 Handler.Execute"]
    E --> R["返回结果"]
```

---

## 错误设计

```go
var (
    ErrMachineNotRunning       = errors.New("statemachine: machine is not running")
    ErrNoTransition            = errors.New("statemachine: no transition to target state from current node")
    ErrSelfActionNotFound      = errors.New("statemachine: self-action not found by name")
    ErrMachineExists           = errors.New("statemachine: machine with this id already exists")
    ErrMachineNotFound         = errors.New("statemachine: machine not found")
    ErrGraphInvalid            = errors.New("statemachine: graph validation failed")
    ErrCancelPending           = errors.New("statemachine: cancel is pending, waiting for completion")
    ErrNodeInMultipleGroups    = errors.New("statemachine: node belongs to multiple groups")
    ErrSelfActionConflict      = errors.New("statemachine: self-action name conflict between group and node")
    ErrStoreFailure            = errors.New("statemachine: store operation failed")
    ErrOnEnterFailed           = errors.New("statemachine: OnEnter hook failed after commit")
    ErrOnMachineExitFailed     = errors.New("statemachine: OnMachineExit hook failed after commit")
    ErrNodeNotFound            = errors.New("statemachine: node not found in graph")
)
```

**对比旧设计移除的错误：**

| 移除错误 | 原用途 | 移除原因 |
|----------|--------|----------|
| `ErrMachineBusy` | busy flag 拒绝并发调用 | 裸实例改为 panic（`writing` 检测器）；Actor 排队而非拒绝 |

---

## 并发模型

### 双层设计：裸结构体 + Actor 插件

状态机逻辑（图遍历、hook/handler 执行）与并发策略（串行化、重入检测）是两个**独立的正交关注点**。
框架将它们分到两个层次，各自简洁、可独立测试。

```
┌──────────────────────────────────────────┐
│  actor[T]  （可选 · 并发安全）             │ ← goroutine + channel 串行化
│  职责：并发序列化、重入检测、ctx 背压       │    ctxKey 重入检测
├──────────────────────────────────────────┤
│  machine[T]  （核心 · 裸结构体）           │ ← writing 检测（同 map）
│  职责：图遍历、hook/handler 执行、持久化    │    并发访问直接 panic
└──────────────────────────────────────────┘
```

### 裸实例 · Model B

`machine[T]` 不包含 `sync.Mutex`、`ctxKey`。所有方法是**纯线性代码**，不存在 lock/unlock 交错。

**契约：并发访问直接 panic，和 Go 原生 `map` 行为一致。** `writing atomic.Uint32` 是并发访问检测器（不是同步原语），机制与 map 的 `hashWriting` 相同：

- **公开变更方法**（`TransitTo`、`RunSelf`、`Cancel`、`ForceState`）入口 `CAS(0→1)` 失败则 panic，出口 `Store(0)`
- **公开读方法**（`CurrentNode`、`State`、`Snapshot` 等）检查 `writing != 0` 则 panic（concurrent read and write）
- **handler 内重入同一裸实例同样 panic**——裸实例重入会破坏 outer TransitTo 的状态假设，panic 是正确行为

**实现分层：公开方法 = enterWrite + 内部方法 + exitWrite。** 实际状态机逻辑在未导出方法（`doTransitTo`、`doRunSelf`、`doCancel`、`doForceState`）中，不含 writing 检查。内部读方法（`snapshot`）同理。公开方法只是薄壳：

```go
func (m *machine[T]) TransitTo(...) error {
    m.enterWrite()
    defer m.exitWrite()
    return m.doTransitTo(...)
}
```

**Actor 为何天然绕过检测**：`actor[T]` 与 `machine[T]` 同包，直接调用 `a.inner.doTransitTo()` 等未导出方法。不经公开方法，不触发 enterWrite，无需任何"禁用"机制——标准 Go 同包访问。

单 goroutine 顺序调用时，检测器零开销（一次无竞争 CAS）。

TransitTo 的执行流从当前设计的 5 阶段 split-phase locking 退化为直线代码：

```
0. enterWrite（CAS 0→1，失败则 panic）
1. 状态校验（state, cancelPending）
2. 查找 Transition、校验 selfActions
3. 执行 selfActions → OnExit → Handlers    ← 失败则返回，状态不变
4. ━━ 提交 ━━  current = target
5. 执行 OnEnter → OnMachineExit（if completed）
6. 持久化 snapshot
7. exitWrite（Store 0）
```

没有 mu.Lock/Unlock，没有 acquireBusy/releaseBusy，没有 isRoot 追踪。代码量从当前 ~150 行降至 ~70 行。

### Actor 包装器 · Model A

`actor[T]` 为 Machine 接口的并发安全实现。内部结构：

```go
type actor[T any] struct {
    inner    *machine[T]        // 被包装的裸实例
    ops      chan op             // 变更操作信箱（unbuffered）
    quit     chan struct{}       // Close() 信号
    done     chan struct{}       // event loop 退出信号
    ctxKey   *struct{}           // 每 actor 唯一的 context.Value 键
    closed   atomic.Int32        // 0=运行中 1=已关闭
    snapshot atomic.Value        // 原子快照，read 方法从此处无锁读取
}
```

**event loop**：一个 goroutine 从 `ops` channel 逐条取出操作执行。天然串行，零锁竞争。构造时 `NewActor` 先存储初始快照（`a.snapshot.Store(a.inner.snapshot())`），确保 loop 启动前 read 方法就能返回有效值。

```go
func (a *actor[T]) loop() {
    defer close(a.done)
    for {
        select {
        case op := <-a.ops:
            op.fn()
            a.snapshot.Store(a.inner.snapshot()) // 更新原子快照
            close(op.done)
            if a.inner.isTerminal() {
                a.closed.Store(1)
                return // 自动退出
            }
        case <-a.quit:
            a.closed.Store(1)
            return
        }
    }
}
```

**发送模式**：

```go
func (a *actor[T]) TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
    // 1. 重入检测：同一执行链内直接调用内部方法，跳过 channel 和 writing 检测
    if ctx.Value(a.ctxKey) != nil {
        return a.inner.doTransitTo(ctx, target, event, selfActions...)
    }

    // 2. Actor 已关闭：一律返回 ErrMachineNotRunning，不转发到底层 machine
    if a.closed.Load() == 1 {
        return ErrMachineNotRunning
    }

    // 3. 注入 ownership token，通过 channel 串行化
    enrichedCtx := context.WithValue(ctx, a.ctxKey, struct{}{})
    errCh := make(chan error, 1)
    done := make(chan struct{})

    select {
    case a.ops <- op{
        fn:   func() { errCh <- a.inner.doTransitTo(enrichedCtx, target, event, selfActions...) },
        done: done,
    }:
        select {
        case err := <-errCh:
            return err
        case <-ctx.Done():
            return ctx.Err() // 调用方放弃等待，op 继续在 loop 中执行
        }
    case <-ctx.Done():
        return ctx.Err()
    case <-a.done:
        // Actor 在等待期间关闭（终态或 Close），直接返回错误
        return ErrMachineNotRunning
    }
}
```

**Context 超时行为**：当调用方 ctx 超时返回时，已进入 loop 的操作继续执行完毕（不中断 handler）。调用方不知道操作是否成功完成。Handler 自身应通过 `ctx.Done()` 协作式检查超时。这与数据库驱动的超时语义一致：你可以取消等待，但查询可能继续。

### Actor 可重入机制

每个 Actor 持有唯一的 `ctxKey *struct{}`。首次通过 Actor 调用时，ownership token 注入 context：

```
ctx = context.WithValue(ctx, actor.ctxKey, struct{}{})
```

当 handler 内嵌套调用同一 Actor 的方法时：

```go
if ctx.Value(a.ctxKey) != nil {
    return a.inner.doTransitTo(ctx, ...)  // 调用内部方法，跳过 channel 和 writing 检测
}
```

**为什么安全（不死锁）：** 重入调用发生在 event loop goroutine 内部（或由它驱动的调用链中）。channel 被跳过，操作在同一执行流中线性执行。`machine[T]` 是裸结构体，无锁可死锁。

### 跨 Machine 可重入

不同 Machine/Actor 的 `ctxKey` 是不同的指针值。Context 链可同时持有多个 ownership token：

```
machineA.handler 内调用 actorB.TransitTo(ctx):
  ctx 有 A 的 token，无 B 的 → 不是 B 的重入 → 通过 B 的 channel 串行化 ✓

actorB.handler 内调用 actorA.TransitTo(ctx):
  ctx 有 A 和 B 的 token → 是 A 的重入 → 直接调用 A.inner ✓
```

**跨 Machine 调用的安全性证明：**

```
1. G1 调用 actorA.TransitTo → 发送 op → G1 阻塞
2. G2 (A的loop) 收到 op → 调用 machineA.doTransitTo → handler 运行
3. G2 调用 actorB.TransitTo → 发送 op → G2 阻塞
4. G3 (B的loop) 收到 op → 调用 machineB.doTransitTo → handler 运行
5. G3 调用 actorA.TransitTo → ctx 有 A.ctxKey → 重入 → 直接调用 machineA.doTransitTo

步骤 5：G3 访问 machineA。G2 (A的loop) 阻塞在步骤 3。
→ 任意时刻只有一个 goroutine 访问 machineA。安全 ✓
```

### Actor 生命周期管理

| 事件 | 行为 |
|------|------|
| 机器到达终态（Completed / Cancelled） | event loop 检测到 `isTerminal()` → 设 closed=1 → loop 退出 → goroutine 回收 |
| 手动调用 `Close()` | 关闭 quit channel → loop 收到信号退出 → `<-a.done` 等待退出完毕 |
| Actor 关闭后的调用 | 检测到 closed=1 → 变更方法一律返回 `ErrMachineNotRunning`，不转发到底层 machine（避免并发访问裸实例）；读方法从原子快照返回最后已知状态 |

**goroutine 无泄漏保证**：终态自动退出 + Close 手动退出，两条路径覆盖所有场景。Manager 的持久化回调在删除 map 条目时无需显式 Close Actor——Actor 在同一操作中检测到终态后自行退出。

### Cancel 与 Actor 的交互

| 场景 | 裸实例 | Actor |
|------|--------|-------|
| `Cancel(force=true)` | 立即取消 | 排队串行，等待 in-flight op 完成 → 立即取消 |
| `Cancel(force=false)` | 设 cancelPending | 排队串行 → 设 cancelPending |
| 取消后调用 TransitTo | ErrMachineNotRunning | Actor 排队 → ErrMachineNotRunning；已关闭则直接返回 ErrMachineNotRunning |

**关键改进**：旧设计 `Cancel(force=true)` 在 busy 时退化为 cancelPending，语义不诚实。新设计 Actor 串行化保证 force=true **总是立即执行**——等当前 op 结束后立即取消，不退化。

### 其他保证

- `Manager` 使用 `sync.RWMutex` 保护 `machines map`，读操作（Get、Range）并发安全，写操作（Create、Recover）互斥
- `Graph` 不可变（Group 已展开），无需加锁
- `Store` 的并发安全由实现方保证
- Actor 的 read 方法（`CurrentNode`、`State`、`IsCompleted`、`Snapshot`）从 `atomic.Value` 快照无锁读取，不经 channel，无死锁风险。event loop 每次 op 完成后更新快照。handler 内读同一 Actor 的状态安全无阻塞

---

## 事务与可靠性

### 提交语义

TransitTo 是多步操作，需要明确提交点——即「状态转移在哪一步算成功」。

**规则：Handler 执行成功即提交。** Handler 可能产生不可回滚的外部副作用（扣款、发短信、调第三方 API），所以提交点只能在 Handler 之后。

完整执行序列与失败行为：

```
1. 状态校验
   state != Running → ErrMachineNotRunning
   cancelPending   → state=Cancelled → OnMachineExit → persist → ErrCancelPending

2. 查找与校验
   find transition → 未找到：ErrNoTransition
   validate selfActions → 不存在：ErrSelfActionNotFound

3. 前置执行（提交前）
   selfActions    → 失败：返回 error，状态不变
   OnExit 截面    → 失败：返回 error，状态不变
   Handlers       → 失败：返回 error，状态不变

4. ━━ 提交点 ━━
   current = target
   if NodeEnd: state = Completed

5. 后置执行（提交后）
   OnEnter 截面    → 失败：返回 ErrOnEnterFailed，转移已提交
   OnMachineExit   → 仅终止节点触发，失败返回 ErrOnMachineExitFailed

6. 持久化
   snapshot → persist → 失败：返回 ErrStoreFailure，转移已提交
```

**实现方式（裸实例，无锁）：**

```go
// TransitTo 是公开方法壳：enterWrite + doTransitTo + exitWrite
func (m *machine[T]) TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
    m.enterWrite()
    defer m.exitWrite()
    return m.doTransitTo(ctx, target, event, selfActions...)
}

// doTransitTo 是实际逻辑，不含 writing 检测。Actor 直接调用此方法。
func (m *machine[T]) doTransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
    // ── 1. 状态校验 ──
    if m.state != MachineRunning {
        return ErrMachineNotRunning
    }
    if m.cancelPending {
        m.state = MachineCancelled
        m.cancelPending = false
        smCtx := m.buildContext(ctx, event)
        // OnMachineExit...
        // persist...
        return ErrCancelPending
    }

    // ── 2. 查找与校验 ──
    node := m.graph.node(m.current)
    trans := findTransition(node, target)
    if trans == nil {
        return ErrNoTransition
    }
    for _, name := range selfActions {
        if _, ok := node.SelfActions[name]; !ok {
            return fmt.Errorf("%w: %s", ErrSelfActionNotFound, name)
        }
    }

    smCtx := m.buildContext(ctx, event)

    // ── 3. 前置执行 ──
    for _, name := range selfActions {
        if err := node.SelfActions[name].Execute(smCtx); err != nil {
            return err
        }
    }
    for _, hook := range node.OnExit {
        if err := hook(smCtx); err != nil {
            return err
        }
    }
    for _, h := range trans.Handlers {
        if err := h.Execute(smCtx); err != nil {
            return err
        }
    }

    // ── 4. 提交 ──
    m.current = target
    smCtx.CurrentNode = target
    completed := target == NodeEnd
    if completed {
        m.state = MachineCompleted
        smCtx.State = MachineCompleted
    }

    // ── 5. 后置执行 ──
    var postErr error
    targetNode := m.graph.node(target)
    for _, hook := range targetNode.OnEnter {
        if err := hook(smCtx); err != nil {
            postErr = fmt.Errorf("%w: %w", ErrOnEnterFailed, err)
            break
        }
    }
    if completed && m.graph.OnMachineExit() != nil {
        if err := m.graph.OnMachineExit()(smCtx); err != nil && postErr == nil {
            postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
        }
    }

    // ── 6. 持久化 ──
    if m.onPersist != nil {
        snap := m.snapshot()
        if err := m.onPersist(ctx, snap); err != nil && postErr == nil {
            postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
        }
    }

    return postErr
}
```

**对比旧设计：** 无 mu.Lock/Unlock 交错，无 acquireBusy/releaseBusy，无 isRoot 追踪。公开方法（`TransitTo`）是 `enterWrite` + `doTransitTo` + `exitWrite` 的薄壳；`doTransitTo` 是纯线性代码。Actor 直接调用 `doTransitTo`，天然绕过 writing 检测。

关键点：
- 自执行行动按名称查找，不存在则返回 `ErrSelfActionNotFound`
- Transition Handler 可选：`nil` 表示事件模式，直接提交状态变更
- 非强制取消仅在下一次 TransitTo 调用时生效

### 持久化一致性

**问题**：Handler 成功 → `current = target` → 进程崩溃 → snapshot 未落盘 → Recover 恢复到上一个快照 → Handler 被重新执行。

**框架保证 at-least-once 语义**：Handler 至少执行一次，可能因崩溃重放。

**使用方契约：Handler 必须幂等。** 框架提供 Context 信息辅助去重：

```go
type Context[T any] struct {
    context.Context                // Go 标准上下文（取消、超时、值传递）
    MachineID   string             // 实例唯一标识
    CurrentNode NodeID             // 当前节点（去重 key 的一部分）
    State       MachineState       // 实例状态
    Metadata    T                  // 业务元数据，编译期类型安全
    Event       any                // 单次调用瞬态数据，通过 TransitTo/RunSelf 传入
}
```

### 有序性

| 范围 | 保证 | 实现 |
|------|------|------|
| 单 Machine 内（裸） | **并发访问直接 panic** | `writing` 检测器，同 Go map 的 `hashWriting` |
| 单 Machine 内（Actor） | **严格串行** | channel 天然 FIFO |
| 跨 Machine | **无排序** | 实例间完全隔离 |
| 外部调用顺序 | **调用方负责** | 框架不缓存/排队/重排请求（裸模式） |

### 幂等性

**TransitTo 对同一目标天然不可重入**：第一次调用成功后 `current` 已变更，第二次调用时从新节点找不到同名 Transition，返回 `ErrNoTransition`。

### 截面失败策略

| 截面 | 位置 | 失败行为 |
|------|------|----------|
| OnExit | 提交点前 | 中止转移，状态不变 |
| OnEnter | 提交点后 | 转移已提交，返回错误 |
| OnMachineEnter | 实例创建时 | 创建失败，实例不注册到 Manager |
| OnMachineExit | 实例结束时 | 状态已变更，返回错误 |

### Create 实现

Manager.Create 先创建裸 machine、配置持久化回调，再通过 `wrap` 工厂包装为最终的 Machine 接口。

```go
func (mgr *Manager[T]) Create(ctx context.Context, key string, opts ...Option[T]) (Machine[T], error) {
    mgr.mu.Lock()
    defer mgr.mu.Unlock()

    if _, exists := mgr.machines[key]; exists {
        return nil, ErrMachineExists
    }

    // 创建裸实例（同包访问未导出类型）
    m := newMachine(key, mgr.graph, opts...)

    if hook := mgr.graph.OnMachineEnter(); hook != nil {
        if err := hook(m.buildContext(ctx, nil)); err != nil {
            return nil, err
        }
    }

    startNode := mgr.graph.node(NodeStart)
    for _, hook := range startNode.OnEnter {
        if err := hook(m.buildContext(ctx, nil)); err != nil {
            return nil, err
        }
    }

    // 注入持久化回调
    m.onPersist = mgr.persistCallback(key)

    if mgr.store != nil {
        if err := mgr.store.Save(ctx, key, m.snapshot()); err != nil {
            return nil, err
        }
    }

    // 通过工厂函数包装（裸模式返回 m 本身，Actor 模式返回 newActor(m)）
    wrapped := mgr.wrap(m)
    mgr.machines[key] = wrapped
    return wrapped, nil
}
```

### 取消实现

裸实例的 Cancel 同样是公开壳 + 内部逻辑的分层：

```go
func (m *machine[T]) Cancel(ctx context.Context, force bool) error {
    m.enterWrite()
    defer m.exitWrite()
    return m.doCancel(ctx, force)
}

func (m *machine[T]) doCancel(ctx context.Context, force bool) error {
    if m.state != MachineRunning {
        return ErrMachineNotRunning
    }

    if !force {
        m.cancelPending = true
        // persist...
        return nil
    }

    // force=true — 立即取消
    m.state = MachineCancelled
    smCtx := m.buildContext(ctx, nil)
    // OnMachineExit...
    // persist...
    return postErr
}
```

**对比旧设计：** 移除了 `if m.busy { 退化为 cancelPending }` 分支。裸实例通过 `writing` 检测器保证并发访问直接 panic。Actor 通过 channel 串行化保证 force=true 总是立即执行。

### 崩溃恢复流程

```go
func (mgr *Manager[T]) Recover(ctx context.Context) error {
    if mgr.store == nil {
        return nil
    }

    mgr.mu.Lock()
    defer mgr.mu.Unlock()

    snapshots, err := mgr.store.ListAll(ctx)
    if err != nil {
        return err
    }

    for key, snap := range snapshots {
        if _, exists := mgr.machines[key]; exists {
            continue
        }
        if mgr.graph.node(snap.CurrentNode) == nil {
            continue
        }
        m := fromSnapshot(mgr.graph, snap)
        m.onPersist = mgr.persistCallback(key)
        mgr.machines[key] = mgr.wrap(m) // 根据模式自动包装
    }

    return nil
}
```

### 状态校正（ForceState）

裸实例的 ForceState 同样是公开壳 + 内部逻辑的分层：

```go
func (m *machine[T]) ForceState(ctx context.Context, targetNode NodeID) error {
    m.enterWrite()
    defer m.exitWrite()
    return m.doForceState(ctx, targetNode)
}

func (m *machine[T]) doForceState(ctx context.Context, targetNode NodeID) error {
    if m.graph.node(targetNode) == nil {
        return ErrNodeNotFound
    }

    m.current = targetNode
    m.cancelPending = false

    if targetNode == NodeEnd {
        m.state = MachineCompleted
    } else {
        m.state = MachineRunning
    }

    // persist...
    return nil
}
```

**ForceState 与 TransitTo 的职责分离：**

| | TransitTo | ForceState |
|---|---|---|
| **调用方** | 业务系统 | 对账/运维系统 |
| **遵守图规则** | 是 | 否 |
| **执行 Hook/Handler** | 是 | 否 |
| **持久化** | 是 | 是 |

### 设计约束汇总

| 约束 | 框架保证 | 使用方职责 |
|------|----------|-----------|
| 原子性 | Handler 前失败回滚，Handler 后提交 | — |
| 一致性 | 状态转移严格按图执行，不可跳跃 | — |
| 持久化一致性 | at-least-once，快照在提交后写入 | Handler 幂等 |
| 有序性（裸） | 无 | 调用方保证单线程或外部同步 |
| 有序性（Actor） | 单实例严格串行 | — |
| 幂等性 | TransitTo 同目标第二次自然失败 | RunSelf/Handler 幂等 |
| 状态校正 | ForceState 绕过图规则直接修正 | 对账逻辑判断何时调用 |

---

## 使用示例

### 裸模式 — 单 goroutine 驱动

```go
package main

import (
    "context"
    sm "go-statemachine"
    "log"
)

type OrderMeta struct {
    OrderID string
    Amount  float64
}

func main() {
    ctx := context.Background()
    b := sm.NewBuilder[OrderMeta]()

    b.Node(sm.NodeStart, func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("pending", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Println("订单创建")
            return nil
        }))
    })

    b.Node("pending", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("paid", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("执行支付: order=%s, amount=%.2f", ctx.Metadata.OrderID, ctx.Metadata.Amount)
            return nil
        }))
        n.Transition("cancelled", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Println("订单取消")
            return nil
        }))
    })

    b.Group("fulfillment", func(g *sm.GroupBuilder[OrderMeta]) {
        g.OnEnter(func(ctx sm.Context[OrderMeta]) error {
            log.Println("进入 fulfillment 阶段")
            return nil
        })
        g.Self("audit", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Println("审计记录")
            return nil
        }))
        g.Node("paid", func(n *sm.NodeBuilder[OrderMeta]) {
            n.Transition("shipped", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
                log.Printf("执行发货: order=%s", ctx.Metadata.OrderID)
                return nil
            }))
        })
        g.Node("shipped", func(n *sm.NodeBuilder[OrderMeta]) {
            n.Transition(sm.NodeEnd, sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
                log.Println("订单完成")
                return nil
            }))
        })
    })

    b.Node("cancelled", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition(sm.NodeEnd) // 无 Handler，纯状态记录（事件模式）
    })

    g, _ := b.Build()

    // 裸模式：New() 返回 Machine[T] 接口，底层是非并发安全的裸实例
    m := sm.New[OrderMeta]("order-001", g,
        sm.WithMetadata(OrderMeta{OrderID: "001", Amount: 99.90}),
    )
    defer m.Close() // no-op for bare, good practice

    m.TransitTo(ctx, "pending", nil)
    m.TransitTo(ctx, "paid", nil)
    m.RunSelf(ctx, "audit", nil)
    m.TransitTo(ctx, "shipped", nil, "audit")
    m.TransitTo(ctx, sm.NodeEnd, nil)
    log.Println("order-001 state:", m.State()) // MachineCompleted
}
```

### Actor 模式 — 多 goroutine 并发安全

```go
func main() {
    ctx := context.Background()
    g := buildOrderGraph() // 同上的 Graph 构建

    // Manager + Actor 模式：所有实例自动包装为 Actor
    mgr := sm.NewManager(g,
        sm.WithActor[OrderMeta](),
        sm.WithStore(myRedisStore),
    )

    m, _ := mgr.Create(ctx, "order-001",
        sm.WithMetadata(OrderMeta{OrderID: "001", Amount: 99.90}),
    )
    // m 是 Machine[T] 接口，底层自动包装为 Actor
    // 多个 goroutine 可安全并发调用

    var wg sync.WaitGroup
    wg.Add(2)

    // Goroutine 1: 推进状态
    go func() {
        defer wg.Done()
        m.TransitTo(ctx, "pending", nil) // 串行化执行
        m.TransitTo(ctx, "paid", nil)
    }()

    // Goroutine 2: 执行自执行行动
    go func() {
        defer wg.Done()
        m.RunSelf(ctx, "audit", nil) // 排队等待，不返回 ErrMachineBusy
    }()

    wg.Wait()
}
```

### 独立 Actor 包装（不使用 Manager）

```go
// 先创建裸实例
raw := sm.New[OrderMeta]("order-001", g,
    sm.WithMetadata(OrderMeta{OrderID: "001"}),
    sm.WithOnPersist(myPersistFunc),
)

// 包装为 Actor
a := sm.NewActor(raw)
defer a.Close() // 重要：停止 event loop goroutine

// 并发安全使用
a.TransitTo(ctx, "pending", nil)
a.TransitTo(ctx, "paid", nil)
```

---

## 设计决策记录

| 决策 | 选项 | 结论 | 理由 |
|------|------|------|------|
| 截面 vs 行动 | 合并 / 分离 | **分离** | 截面是被动的生命周期钩子，行动是主动的业务操作，语义不同 |
| 包结构 | 单包 / 多包分目录 | **单包** | 单一导入路径，API 简洁，无跨包类型引用 |
| 图定义时机 | 运行时 / 编译期 | **编译期** | Graph 不可变，构建一次复用多次，避免运行时篡改 |
| 驱动方式 | 事件名 / Trigger / 目标状态 | **目标状态** | 外部设置目标状态，内部查找 Transition，职责分明 |
| 起止节点 | 用户配置 / 系统常量 | **系统常量** | `NodeStart`/`NodeEnd` 由系统定义，消除配置错误，保证统一 |
| context.Context | 不集成 / 嵌入 Context | **嵌入** | Context 嵌入 `context.Context`，所有运行时方法接受 `ctx context.Context`，与 Go 生态一致 |
| 终止节点 | 多个 / 唯一 | **唯一** | 强制所有路径汇聚到 NodeEnd，简化完成状态判定 |
| 取消机制 | 单一模式 / 强制+非强制 | **双模式** | 强制用于异常清理，非强制用于优雅退出 |
| 构建 API | 链式 Builder / Gin 风格闭包 | **Gin 风格闭包** | 闭包自然划定配置作用域，支持 Group 嵌套 |
| TransitTo 自执行行动 | 不支持 / 可选指定 | **可选 variadic** | `selfActions ...string` 零值无感知 |
| 自执行行动标识 | 索引 / 名称 | **名称** | 索引不可读且脆弱，名称自文档化且不受声明顺序影响 |
| Transition Handler | 必填 / 可选 | **可选** | 事件模式仅记录状态变更无需业务逻辑，Handler 为 nil 时跳过直接提交 |
| 节点组 | 无 / 构建期展开 | **构建期展开** | Group 仅是 Builder 语法糖，Build 后展开到 NodeDef |
| 持久化 | 内置 / 接口外置 | **接口外置** | `Store` 接口由使用方实现，不绑定存储技术 |
| 提交语义 | 全成功或全回滚 / Handler 后提交 | **Handler 后提交** | Handler 有外部副作用无法回滚 |
| 持久化一致性 | exactly-once / at-least-once | **at-least-once** | 无分布式事务，契约要求 Handler 幂等 |
| NodeEnd 自动创建 | 必须声明 / 自动创建 | **自动创建** | 用户只需关注业务节点的出口 Transition 到 NodeEnd，无需显式声明空终止节点 |
| 类型安全 | `map[string]any` / 泛型 | **泛型** | `Context[T]` 全链路强类型，消除 Metadata 类型断言，编译期捕获类型错误 |
| **并发模型** | **全程 Mutex / Split-Phase / 裸+Actor** | **裸结构体 + Actor 插件** | 状态机逻辑和并发策略是正交关注点。裸结构体内置 `writing` 检测器（同 map 的 `hashWriting`）并发直接 panic；Actor 提供真正的并发安全（排队而非拒绝）。旧 `busy` 返回 error 是民主协商，不诚实 |
| **对外类型** | **具体类型 / 接口** | **Machine[T] 接口** | 裸实例和 Actor 都实现 Machine[T]；Manager 通过接口透明管理两种实现；调用方无感知底层模式。遵循 Go hash/cipher 等标准库的未导出具体类型 + 导出接口模式 |
| **Actor 并发语义** | **拒绝（ErrBusy）/ 排队** | **排队** | 状态机天然是 Actor 模型的特例——持有私有状态、逐条处理消息。排队是语义正确的选择，context 超时作为背压 |

---

## 后续扩展方向（不在首版实现）

- **事件总线**：状态变更事件广播，支持观察者模式
- **超时机制**：节点停留超时自动触发行动或取消
- **条件分支**：基于 Context 数据自动选择分叉方向
- **可视化**：导出 Graph 为 DOT/Mermaid 格式
- **Actor 参数调优**：channel buffer size 等

---

## 附录：父子状态机评估

### 需求描述

父状态机的转移可以触发子状态机的转移；父状态机到达终点时，子状态机也随之结束。

### 评估结论：不作为框架核心功能

#### 原因 1：Go 泛型的类型壁垒

`Machine[T]` 的类型参数 `T` 在编译期锁定。父 `Machine[OrderMeta]` 和子 `Machine[ItemMeta]` 是两个不相关的具体类型。框架要在运行时管理父子关系，就必须引入类型擦除（`any` 或接口），这恰恰否定了全链路泛型设计的核心价值。

```
// 假设框架要存储子机器列表:
type Machine[T any] struct {
    children []???  // Machine[?] — 无法在泛型中表达异构类型列表
}
```

#### 原因 2：父子语义过于发散

实际业务中父子状态机的变体极多：

| 维度 | 变体 |
|------|------|
| 基数 | 1:1 / 1:N / N:M |
| 类型 | 同 `T` / 异 `T` |
| 图 | 同 Graph / 异 Graph |
| 触发方向 | 父→子 / 子→父 / 双向 |
| 子失败策略 | 忽略 / 回滚父 / 标记父异常 |
| 级联策略 | Cancel / ForceState(NodeEnd) / 不级联 |
| 生命周期 | 子随父创建 / 子动态产生 / 子先于父存在 |

任何框架级设计都必须在这些维度上做选择。选定一种意味着其余全靠 if 补丁——违背 direct implementation 原则。

#### 原因 3：现有 Handler/Hook 已足够

go-statemachine 的 `ActionHandler[T]` 和 `Hook[T]` 天然就是扩展点。父子编排所需的全部能力都可以用组合实现，无需改动框架一行代码。

### 推荐方案：Handler 组合模式

#### 架构

```
┌─────────────────────────────────────────────┐
│                 业务编排层                    │
│  parentManager: Manager[OrderMeta]           │
│  childManager:  Manager[ItemMeta]            │
│  parentToChildren: map[string][]string       │
│  (parentID → []childID)                      │
└─────┬───────────────────────────────┬────────┘
      │ TransitTo / Cancel            │ TransitTo / Cancel
      ▼                               ▼
┌──────────────┐              ┌──────────────┐
│ Machine      │              │ Machine      │
│ [OrderMeta]  │              │ [ItemMeta]   │
└──────────────┘              └──────────────┘
```

框架层保持不变。业务编排层持有两个 Manager 和一张关系映射。

#### 示例：订单→子项

```go
// orderOrchestrator 编排父子状态机，不侵入框架。
type orderOrchestrator struct {
    orders Manager[OrderMeta]
    items  Manager[ItemMeta]
    // parentID → []childID
    children map[string][]string
}

// 1. 父转移时触发子转移 —— 在父的 Transition Handler 中完成
func (o *orderOrchestrator) buildOrderGraph() *Graph[OrderMeta] {
    b := NewBuilder[OrderMeta]()

    b.Node("processing", func(n *NodeBuilder[OrderMeta]) {
        n.Transition("shipped", ActionHandlerFunc[OrderMeta](func(ctx Context[OrderMeta]) error {
            // 父转移到 shipped 时，逐个驱动子项到 shipped
            for _, childID := range o.children[ctx.MachineID] {
                child, ok := o.items.Get(childID)
                if !ok {
                    continue
                }
                if err := child.TransitTo(ctx, "shipped", ctx.Event); err != nil {
                    return err
                }
            }
            return nil
        }))
    })

    // 2. 父到终点时级联子结束 —— 在 OnMachineExit 中完成
    b.OnMachineExit(func(ctx Context[OrderMeta]) error {
        for _, childID := range o.children[ctx.MachineID] {
            child, ok := o.items.Get(childID)
            if !ok {
                continue
            }
            child.Cancel(ctx, true) // 强制取消
        }
        delete(o.children, ctx.MachineID)
        return nil
    })

    // ... 其余节点 ...
    g, _ := b.Build()
    return g
}
```

#### 持久化与恢复

父子关系映射 (`parentID → []childID`) 由业务层自行持久化。恢复流程：

```go
func (o *orderOrchestrator) Recover(ctx context.Context) error {
    // 1. 恢复两个 Manager（各自根据 WithActor 配置自动包装）
    o.orders.Recover(ctx)
    o.items.Recover(ctx)
    // 2. 从业务存储重建关系映射
    o.children = loadParentChildMapping(ctx)
    return nil
}
```

#### 为什么这比框架内置更好

| 维度 | Handler 组合 | 框架内置 |
|------|-------------|---------|
| 类型安全 | 父 `T`、子 `U` 各自独立，无类型擦除 | 需要 `any` 或接口抹掉泛型 |
| 灵活度 | 业务决定级联策略、基数、触发方向 | 框架锁死一种模式 |
| 框架复杂度 | 不变（740 行） | 预估 +300-500 行核心代码 + 新错误类型 + 新 Builder API |
| 可测试性 | 父子各自独立测试，编排层单独测试 | 耦合在框架里，mock 困难 |
| 持久化 | 父子各自 Store，关系映射独立 | 需要原子性保存父+子快照，事务问题 |
