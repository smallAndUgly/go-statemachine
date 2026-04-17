# go-statemachine 设计文档

## 概述

`go-statemachine` 是一个通用有向图状态机引擎。核心思路：**编译期定义状态图（Graph），运行时创建状态机实例（Machine），由管理器（Manager）以 key 统一管理多个实例生命周期**。

状态机实例按照预定义的有向图进行状态流转，不允许跳跃。**外部系统驱动状态转移：外部设置目标状态并可指定附带执行的自执行行动，状态机内部查找并执行对应的推进行动。** 行动分为 **推进行动**（Transition）和 **自执行行动**（SelfAction）。外部系统通过实现行动接口与状态机对接。

**节点可分组，同组节点共享截面与自执行行动。** 管理器支持持久化，崩溃后可恢复未完成的实例。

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

- **自动快照**：每次状态变更（TransitTo 成功）后自动保存快照到 Store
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
├── main.go
├── statemachine.go     // 核心类型：NodeID, Context, ActionHandler, Hook, Snapshot, 常量
├── node.go             // TransitionDef, NodeDef, GroupDef 定义
├── graph.go            // Graph 不可变有向图
├── builder.go          // Builder（Gin 风格闭包 API）
├── machine.go          // Machine 实例核心逻辑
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

### 状态机实例

```go
type MachineState int

const (
    MachineRunning   MachineState = iota
    MachineCompleted
    MachineCancelled
)

type Machine[T any] struct {
    id            string
    graph         *Graph[T]
    current       NodeID
    state         MachineState
    cancelPending bool
    metadata      T
    onPersist     func(context.Context, Snapshot[T]) error // Manager 注入的持久化回调
    mu            sync.Mutex
    busy          bool       // 执行序列化标志
    ctxKey        *struct{}  // 每实例唯一，context.Value 所有权令牌键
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

```go
type Manager[T any] struct {
    graph    *Graph[T]
    machines map[string]*Machine[T]
    store    Store[T]       // 可选，nil 表示不持久化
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

// 创建实例（从 NodeStart 开始）
m, err := mgr.Create(ctx, "order-123",
    WithMetadata(OrderMeta{OrderID: "123"}),
)

// 外部驱动状态转移（所有运行时方法第一个参数为 context.Context）
m.TransitTo(ctx, "created", nil)   // __start__ → created
m.TransitTo(ctx, "paid", nil)      // created → paid
m.TransitTo(ctx, "shipped", nil)   // paid → shipped
m.TransitTo(ctx, NodeEnd, nil)     // shipped → __end__ (completed)
```

### 对外暴露接口

#### 1. 状态转移（外部驱动）

```go
// TransitTo 外部驱动状态转移到目标节点
// ctx: Go 标准上下文，支持取消和超时
// event: 单次调用瞬态数据，通过 ctx.Event 传递给所有 handler/hook；不需要时传 nil
// selfActions: 可选，指定在转移前执行的自执行行动名称
func (m *Machine[T]) TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error
```

#### 2. 自执行行动

```go
// RunSelf 触发当前节点上指定名称的自执行行动
// event: 单次调用瞬态数据，通过 ctx.Event 传递；不需要时传 nil
func (m *Machine[T]) RunSelf(ctx context.Context, name string, event any) error
```

#### 3. 取消

```go
// Cancel 取消状态机实例
// force=true: 立即设为 Cancelled，触发 OnMachineExit
// force=false: 设置 cancelPending 标记，下一次 TransitTo 时生效
func (m *Machine[T]) Cancel(ctx context.Context, force bool) error
```

#### 4. 状态校正

```go
// ForceState 强制校正到指定节点，绕过图规则，不执行 Hook/Handler
// 清除 cancelPending。targetNode 必须是图中存在的节点
func (m *Machine[T]) ForceState(ctx context.Context, targetNode NodeID) error
```

#### 5. 查询

```go
func (m *Machine[T]) ID() string
func (m *Machine[T]) CurrentNode() NodeID
func (m *Machine[T]) State() MachineState
func (m *Machine[T]) IsCompleted() bool
func (m *Machine[T]) BuildContext(ctx context.Context, event any) Context[T]
```

### Manager 接口

```go
func NewManager[T any](g *Graph[T], opts ...ManagerOption[T]) *Manager[T]

type ManagerOption[T any] func(*Manager[T])

func WithStore[T any](s Store[T]) ManagerOption[T]

type Option[T any] func(*Machine[T])

func WithMetadata[T any](m T) Option[T]

// Create 创建状态机实例，以 key 标识，从 NodeStart 开始
func (mgr *Manager[T]) Create(ctx context.Context, key string, opts ...Option[T]) (*Machine[T], error)

func (mgr *Manager[T]) Get(key string) (*Machine[T], bool)

func (mgr *Manager[T]) Cancel(ctx context.Context, key string, force bool) error

func (mgr *Manager[T]) Recover(ctx context.Context) error

func (mgr *Manager[T]) ForceState(ctx context.Context, key string, targetNode NodeID) error
```

#### 取消机制

| 模式 | 行为 |
|------|------|
| **强制取消（idle）** | 立即 state = Cancelled → OnMachineExit → onPersist（从 map 移除 + 删除快照），返回 post-commit 错误。后续 TransitTo/RunSelf 返回 ErrMachineNotRunning |
| **强制取消（busy）** | 退化为 cancelPending。in-flight 操作完成后，下次 TransitTo 生效 |
| **非强制取消** | 设置 `cancelPending` 标记并持久化。下一次 TransitTo 时触发：state = Cancelled → OnMachineExit → onPersist（从 map 移除 + 删除快照）→ 返回 post-commit 错误或 ErrCancelPending |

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

    Graph["Graph"] --> NewManager["NewManager(graph)"]
    NewManager --> Manager

    subgraph "Manager (key → Machine)"
        Manager -->|"Create(ctx, 'id-1')"| M1["Machine-1\ncur=__start__"]
        Manager -->|"Create(ctx, 'id-2')"| M2["Machine-2\ncur=__start__"]
    end

    External["外部系统"] -->|"m.TransitTo(ctx, 'Node1')"| M1
    External -->|"mgr.Get('id-1')"| Manager
    External -->|"mgr.Cancel(ctx, 'id-2', force)"| Manager
```

### 状态转移流程（TransitTo）

```mermaid
flowchart TD
    A["TransitTo(ctx, target, event, selfActions...)"] --> AB{"acquireBusy"}
    AB -->|"busy 且非重入"| E0["❌ ErrMachineBusy"]
    AB -->|ok| B{"Machine 状态\n== Running?"}
    B -->|否| E1["releaseBusy\n❌ ErrMachineNotRunning"]
    B -->|是| CP{"cancelPending?"}
    CP -->|是| CPC["state = Cancelled\nmu.Unlock"]
    CPC --> CPC2["OnMachineExit（UNLOCKED）\nsnapshot + releaseBusy + persist"]
    CPC2 --> E4["返回 post-commit 错误\n或 ErrCancelPending"]
    CP -->|否| C{"查找 Transition\n→ target"}
    C -->|找不到| E2["releaseBusy\n❌ ErrNoTransition"]
    C -->|找到| MU["buildContext\nmu.Unlock"]
    MU --> SA{"Phase 2\n指定了 selfActions?"}
    SA -->|是| SB["执行自执行行动（UNLOCKED）"]
    SB -->|失败| E3["releaseIfRoot\n❌ 返回错误，状态不变"]
    SB -->|成功| F
    SA -->|否| F["执行 OnExit 截面（UNLOCKED）"]
    F --> G{"Transition\n有 Handlers?"}
    G -->|有| GH["执行 Handlers（UNLOCKED）"]
    GH --> H
    G -->|无| H
    H["Phase 3: mu.Lock\ncurrent = target\nmu.Unlock"]
    H --> I["Phase 4: OnEnter（UNLOCKED）"]
    I --> J{"target == NodeEnd?"}
    J -->|是| K["OnMachineExit（UNLOCKED）"]
    K --> SN["Phase 5: snapshot\nreleaseBusy + persist"]
    J -->|否| SNS["Phase 5: snapshot\nreleaseBusy + persist"]
```

### 自执行行动流程（RunSelf）

```mermaid
flowchart TD
    A["RunSelf(ctx, name, event)"] --> AB{"acquireBusy"}
    AB -->|"busy 且非重入"| E0["❌ ErrMachineBusy"]
    AB -->|ok| B{"Machine 状态\n== Running?"}
    B -->|否| E1["releaseBusy\n❌ ErrMachineNotRunning"]
    B -->|是| C{"SelfActions[name]\n存在?"}
    C -->|否| E2["releaseBusy\n❌ ErrSelfActionNotFound"]
    C -->|是| MU["buildContext\nmu.Unlock"]
    MU --> E["执行 Handler.Execute（UNLOCKED）"]
    E --> R["releaseIfRoot\n返回"]
```

---

## 错误设计

```go
var (
    ErrMachineNotRunning       = errors.New("statemachine: machine is not running")
    ErrMachineBusy             = errors.New("statemachine: machine is busy executing another operation")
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

---

## 并发模型

### Split-Phase Locking with Context-Based Ownership

`Machine` 采用两层并发控制，结构性消除跨 Machine 死锁。

| 层面 | 机制 | 持有时长 | 作用 |
|------|------|----------|------|
| **状态保护** | `mu sync.Mutex` | 微秒级，仅覆盖字段读写 | 保护 current/state/metadata 的原子访问 |
| **执行序列化** | `busy bool`（mu 保护） | 一次操作的全生命周期 | 防止同一 Machine 并发执行 handler/hook |

**核心不变式：mu 不跨越任何用户代码执行。** 所有 handler 和 hook 均在 mu.Unlock 之后运行。

### Context-Based Ownership（可重入机制）

每个 Machine 实例持有唯一的 `ctxKey *struct{}`，作为 `context.Value` 的键。

- **首次获取**：`busy=true`，将 ownership token 注入 context → `context.WithValue(ctx, m.ctxKey, struct{}{})`
- **同调用链重入**：检测到 `ctx.Value(m.ctxKey) != nil` → 允许，不设 busy（非 root）
- **外部并发**：`busy==true` 且 context 中无 token → 返回 `ErrMachineBusy`

不同 Machine 的 ctxKey 是不同的指针值，在 context 链中互不干扰。嵌套跨多台 Machine 时，所有 ownership token 共存于同一 context 链中。

### TransitTo 五阶段执行

```
Phase 1 — Acquire & Validate（mu locked）
  mu.Lock()
    acquireBusy(ctx)
    validate: state, cancelPending, transition, selfActions
    smCtx = buildContext()
  mu.Unlock()

Phase 2 — Pre-commit Execution（UNLOCKED）
  selfActions → OnExit hooks → Transition Handlers
  失败 → releaseIfRoot → return err（状态不变）

Phase 3 — Commit（mu locked）
  mu.Lock()
    current = target
    if NodeEnd: state = Completed
  mu.Unlock()

Phase 4 — Post-commit Execution（UNLOCKED）
  OnEnter hooks → OnMachineExit（if completed）

Phase 5 — Finalize（mu locked → persist UNLOCKED）
  mu.Lock()
    snap = snapshot()
    if root: releaseBusy()
  mu.Unlock()
  onPersist(snap)
```

### 死锁消除证明

```
machineA.RunSelf(ctx, "replaceOrder")
  Phase 1: A.mu.Lock → busy=true, ctx2={A.ctxKey} → A.mu.Unlock
  Phase 2 (UNLOCKED, A 无任何同步原语被持有):
    handler:
      machineB.TransitTo(ctx2, "rejected")
        Phase 1: B.mu.Lock → busy=true, ctx3={A.ctxKey, B.ctxKey} → B.mu.Unlock
        Phase 2: handlers...
        Phase 3: B.mu.Lock → commit → B.mu.Unlock
        Phase 4 (UNLOCKED):
          OnEnter:
            machineA.RunSelf(ctx3, "settleFill")
              Phase 1: A.mu.Lock → ctx3 有 A.ctxKey → 可重入 ✓ → A.mu.Unlock
              Phase 2: handler 执行
              Phase 3: 非 root → 不释放 busy
            return ✓
        Phase 5: B finalize; B.busy=false
      return ✓
  Phase 3: root → A.mu.Lock → A.busy=false → A.mu.Unlock
```

### 并发拒绝证明

```
Goroutine 1: machineA.RunSelf(ctx1, "replaceOrder")
  Phase 1: acquireBusy(ctx1) → busy=true ✓

Goroutine 2: machineA.TransitTo(ctx2, "abandoned")
  Phase 1: acquireBusy(ctx2) → busy==true, ctx2 无 A.ctxKey → ErrMachineBusy ✓
```

### Cancel 与 busy 的交互

| 场景 | 行为 |
|------|------|
| `Cancel(force=true)` 且 idle | 立即 state=Cancelled → OnMachineExit → persist |
| `Cancel(force=true)` 且 busy | 退化为 cancelPending，in-flight 操作的下次 TransitTo 生效 |
| `Cancel(force=false)` | 设置 cancelPending，下次 TransitTo 生效 |
| `ForceState` 且 busy | 返回 `ErrMachineBusy` |

### 其他保证

- `Manager` 使用 `sync.RWMutex`，读操作（Get）并发安全，写操作（Create/Cancel/Recover）互斥
- `Graph` 不可变（Group 已展开），无需加锁
- `Store` 的并发安全由实现方保证

---

## 事务与可靠性

### 提交语义

TransitTo 是多步操作，需要明确提交点——即「状态转移在哪一步算成功」。

**规则：Handler 执行成功即提交。** Handler 可能产生不可回滚的外部副作用（扣款、发短信、调第三方 API），所以提交点只能在 Handler 之后。

完整执行序列与失败行为：

```
Phase 1（mu locked）:
  acquireBusy    → busy==true 且非重入：返回 ErrMachineBusy
  state check    → 非 Running：返回 ErrMachineNotRunning
  cancelPending? → 是：state=Cancelled → mu.Unlock → OnMachineExit → persist → 返回 ErrCancelPending
  find transition → 未找到：返回 ErrNoTransition
  validate selfActions → 不存在：返回 ErrSelfActionNotFound
  buildContext
mu.Unlock()

Phase 2（UNLOCKED）:
  selfActions...  → 失败：releaseIfRoot，返回 error（状态不变）
  OnExit 截面列表 → 失败：releaseIfRoot，返回 error（状态不变）
  Handler         → 失败：releaseIfRoot，返回 error（状态不变）

Phase 3（mu locked）: ━━━ 提交点 ━━━
  current = target
  if NodeEnd: state = Completed
mu.Unlock()

Phase 4（UNLOCKED）:
  OnEnter 截面列表 → 失败：返回 error（附带 ErrOnEnterFailed，转移已提交）
  OnMachineExit   → 仅终止节点触发，失败返回 error（附带 ErrOnMachineExitFailed）

Phase 5（mu locked → UNLOCKED）:
  snapshot()
  if root: releaseBusy()
  onPersist → 失败：返回 error（附带 ErrStoreFailure，转移已提交）
```

**实现方式：**

```go
func (m *Machine[T]) TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
    // ── Phase 1: Acquire & Validate (mu locked) ──
    m.mu.Lock()
    enrichedCtx, isRoot, ok := m.acquireBusy(ctx)
    if !ok {
        m.mu.Unlock()
        return ErrMachineBusy
    }
    if m.state != MachineRunning {
        if isRoot { m.releaseBusy() }
        m.mu.Unlock()
        return ErrMachineNotRunning
    }
    if m.cancelPending {
        m.state = MachineCancelled
        m.cancelPending = false
        smCtx := m.buildContext(enrichedCtx, event)
        m.mu.Unlock()
        // OnMachineExit (UNLOCKED)
        ...
        // Finalize: snapshot + releaseBusy + persist
        ...
        return ErrCancelPending
    }
    node := m.graph.node(m.current)
    // find transition, validate selfActions...
    smCtx := m.buildContext(enrichedCtx, event)
    m.mu.Unlock()

    // ── Phase 2: Pre-commit Execution (UNLOCKED) ──
    // selfActions → OnExit → Handlers

    // ── Phase 3: Commit (mu locked) ──
    m.mu.Lock()
    m.current = target
    if target == NodeEnd { m.state = MachineCompleted }
    m.mu.Unlock()

    // ── Phase 4: Post-commit (UNLOCKED) ──
    // OnEnter → OnMachineExit (if completed)

    // ── Phase 5: Finalize ──
    m.mu.Lock()
    snap := m.snapshot()
    if isRoot { m.releaseBusy() }
    m.mu.Unlock()
    m.onPersist(ctx, snap)

    return postErr
}
```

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
| 单 Machine 内 | **严格串行** | `busy` 执行序列化 + `mu` split-phase |
| 跨 Machine | **无排序** | 实例间完全隔离 |
| 外部调用顺序 | **调用方负责** | 框架不缓存/排队/重排请求 |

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

```go
func (mgr *Manager[T]) Create(ctx context.Context, key string, opts ...Option[T]) (*Machine[T], error) {
    mgr.mu.Lock()
    defer mgr.mu.Unlock()

    if _, exists := mgr.machines[key]; exists {
        return nil, ErrMachineExists
    }

    m := New(key, mgr.graph, opts...)

    if hook := mgr.graph.OnMachineEnter(); hook != nil {
        if err := hook(m.BuildContext(ctx, nil)); err != nil {
            return nil, err
        }
    }

    startNode := mgr.graph.node(NodeStart)
    for _, hook := range startNode.OnEnter {
        if err := hook(m.BuildContext(ctx, nil)); err != nil {
            return nil, err
        }
    }

    m.SetOnPersist(mgr.persistCallback(key))

    if mgr.store != nil {
        if err := mgr.store.Save(ctx, key, m.Snapshot()); err != nil {
            return nil, err
        }
    }

    mgr.machines[key] = m
    return m, nil
}
```

### 取消实现

Cancel 同样使用 split-phase：mu 仅保护字段读写，OnMachineExit 在 mu.Unlock 后执行。

force=true 且 busy 时退化为 cancelPending，避免阻塞或中断 in-flight 操作。

```go
func (m *Machine[T]) Cancel(ctx context.Context, force bool) error {
    m.mu.Lock()
    if m.state != MachineRunning {
        m.mu.Unlock()
        return ErrMachineNotRunning
    }

    if !force {
        m.cancelPending = true
        snap := m.snapshot()
        m.mu.Unlock()
        // persist (UNLOCKED)
        ...
        return nil
    }

    // force=true, but busy — degrade to cancelPending
    if m.busy {
        m.cancelPending = true
        snap := m.snapshot()
        m.mu.Unlock()
        // persist (UNLOCKED)
        ...
        return nil
    }

    // force=true, idle — immediate cancellation
    m.state = MachineCancelled
    smCtx := m.buildContext(ctx, nil)
    m.mu.Unlock()

    // OnMachineExit (UNLOCKED)
    ...
    // snapshot + persist (UNLOCKED)
    ...
    return postErr
}
```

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
        m := FromSnapshot(mgr.graph, snap)
        m.SetOnPersist(mgr.persistCallback(key))
        mgr.machines[key] = m
    }

    return nil
}
```

### 状态校正（ForceState）

busy 时直接拒绝，防止与 in-flight 操作冲突。

```go
func (m *Machine[T]) ForceState(ctx context.Context, targetNode NodeID) error {
    m.mu.Lock()
    if m.busy {
        m.mu.Unlock()
        return ErrMachineBusy
    }
    if m.graph.node(targetNode) == nil {
        m.mu.Unlock()
        return ErrNodeNotFound
    }
    m.current = targetNode
    m.cancelPending = false
    if targetNode == NodeEnd {
        m.state = MachineCompleted
    } else {
        m.state = MachineRunning
    }
    snap := m.snapshot()
    m.mu.Unlock()
    // persist (UNLOCKED)
    ...
}
```

**ForceState 与 TransitTo 的职责分离：**

| | TransitTo | ForceState |
|---|---|---|
| **调用方** | 业务系统 | 对账/运维系统 |
| **遵守图规则** | 是 | 否 |
| **执行 Hook/Handler** | 是 | 否 |
| **busy 时行为** | 重入允许 / 外部返回 ErrMachineBusy | 返回 ErrMachineBusy |
| **持久化** | 是 | 是 |

### 设计约束汇总

| 约束 | 框架保证 | 使用方职责 |
|------|----------|-----------|
| 原子性 | Handler 前失败回滚，Handler 后提交 | — |
| 一致性 | 状态转移严格按图执行，不可跳跃 | — |
| 持久化一致性 | at-least-once，快照在提交后写入 | Handler 幂等 |
| 有序性 | 单实例 busy 序列化 | 外部调用顺序 |
| 幂等性 | TransitTo 同目标第二次自然失败 | RunSelf/Handler 幂等 |
| 状态校正 | ForceState 绕过图规则直接修正 | 对账逻辑判断何时调用 |

---

## 使用示例

### 订单状态机

```go
package main

import (
    "context"
    sm "go-statemachine"
    "log"
)

// 业务元数据：强类型，编译期安全
type OrderMeta struct {
    OrderID string
    Amount  float64
}

func main() {
    ctx := context.Background()
    b := sm.NewBuilder[OrderMeta]()

    // 系统起始节点：定义进入第一个业务状态的 Transition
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
    mgr := sm.NewManager(g)

    m, _ := mgr.Create(ctx, "order-001",
        sm.WithMetadata(OrderMeta{OrderID: "001", Amount: 99.90}),
    )
    m.TransitTo(ctx, "pending", nil)
    m.TransitTo(ctx, "paid", nil)
    m.RunSelf(ctx, "audit", nil)                    // 执行命名自执行行动
    m.TransitTo(ctx, "shipped", nil, "audit")       // 附带自执行行动名称
    m.TransitTo(ctx, sm.NodeEnd, nil)
    log.Println("order-001 state:", m.State()) // MachineCompleted
}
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
| 并发模型 | 全程 Mutex / Split-Phase | **Split-Phase** | mu 仅保护字段读写，busy + ctxKey 序列化执行树；结构性消除跨 Machine 死锁 |

---

## 后续扩展方向（不在首版实现）

- **事件总线**：状态变更事件广播，支持观察者模式
- **超时机制**：节点停留超时自动触发行动或取消
- **条件分支**：基于 Context 数据自动选择分叉方向
- **可视化**：导出 Graph 为 DOT/Mermaid 格式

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
    // 1. 恢复两个 Manager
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
