# go-statemachine

一个轻量级、基于泛型、编译期验证、有向图状态机引擎，为 Go 设计。

[![Go Reference](https://pkg.go.dev/badge/github.com/smallAndUgly/go-statemachine.svg)](https://pkg.go.dev/github.com/smallAndUgly/go-statemachine)
[![Go Report Card](https://goreportcard.com/badge/github.com/smallAndUgly/go-statemachine)](https://goreportcard.com/report/github.com/smallAndUgly/go-statemachine)

[English](./README.md) · 简体中文

---

## 特性

- **泛型全链路类型安全** — `Context[T]`、`Machine[T]`、`Store[T]` 编译期类型安全，零类型断言。
- **系统定义的起点/终点** — `NodeStart`（`__start__`）和 `NodeEnd`（`__end__`）为系统常量，无需配置。
- **context.Context 集成** — 所有运行时方法以 `context.Context` 作为第一个参数。`Context[T]` 内嵌 `context.Context`，支持取消、超时和值传递。
- **编译期图验证** — BFS 可达性检查确保每个节点从 `NodeStart` 可达且能到达 `NodeEnd`。
- **不可变图** — 构建后不可修改，所有机器实例安全共享。
- **节点分组** — 将节点编入组以共享生命周期钩子和自操作。构建期展开，运行时零开销。
- **事务语义** — 预提交阶段失败即中止，不改变状态。后提交阶段不回滚。
- **可插拔持久化** — 实现 `Store[T]` 接口即可持久化快照。Manager 在重启时自动恢复。
- **双并发模型** — 裸 `machine[T]`，并发写入时 panic（类似 Go map）。可选 `NewActor()` 封装体通过 goroutine + channel 序列化写操作，读操作通过 `atomic.Value` 无锁。两者均实现 `Machine[T]` 接口。
- **Manager** — 通过 key 管理多个机器实例。默认裸模式；`WithActor()` 选项将所有实例封装为并发安全的 Actor。
- **强制操作** — `ForceState` 绕过图规则用于运维场景。`Cancel` 支持优雅和立即两种模式。

---

## 安装

```bash
go get github.com/smallAndUgly/go-statemachine
```

需要 **Go 1.23+**。

---

## 快速开始

```go
package main

import (
    "context"
    sm "github.com/smallAndUgly/go-statemachine"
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
            log.Println("订单已创建")
            return nil
        }))
    })

    b.Node("pending", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("paid", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("处理支付: order=%s", ctx.Metadata.OrderID)
            return nil
        }))
    })

    b.Node("paid", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition(sm.NodeEnd, sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Println("订单已完成")
            return nil
        }))
    })

    graph, err := b.Build()
    if err != nil {
        log.Fatal(err)
    }

    mgr := sm.NewManager(graph)
    m, _ := mgr.Create(ctx, "order-001", sm.WithMetadata(OrderMeta{
        OrderID: "ORD-12345",
        Amount:  99.90,
    }))

    m.TransitTo(ctx, "pending", nil)
    m.TransitTo(ctx, "paid", nil)
    m.TransitTo(ctx, sm.NodeEnd, nil)

    log.Println(m.IsCompleted()) // true
}
```

---

## 核心概念

### 图（Graph）

编译期构建的不可变有向图。一个 `Graph[T]` 被所有 `Machine[T]` 实例共享。

- **系统起点**：`NodeStart`（`__start__`）— 必须声明并配置 Transition
- **系统终点**：`NodeEnd`（`__end__`）— 未声明时自动创建
- 所有节点必须**从 `NodeStart` 可达**且**能到达 `NodeEnd`**（BFS 验证）
- 连接在 `Build()` 后固定，不可运行时修改

### 节点（Node）

图中的顶点，代表一个离散状态。

| 字段 | 类型 | 描述 |
|------|------|------|
| `ID` | `NodeID` | 唯一标识 |
| `Transitions` | `[]TransitionDef[T]` | 推进行动列表，按目标节点索引 |
| `SelfActions` | `map[string]ActionHandler[T]` | 命名自操作（name → handler），含 Group 展开后的自操作 |
| `OnEnter` | `[]Hook[T]` | 入口钩子：Group.OnEnter → Node.OnEnter |
| `OnExit` | `[]Hook[T]` | 出口钩子：Node.OnExit → Group.OnExit |

### 操作（Action）

附加在节点上的操作单元。

| 类型 | 描述 |
|------|------|
| **Transition** | 驱动机器到另一个节点。**Handler 可选，支持多个** — 支持 0、1 或多个 Handler，按顺序执行。不指定时为纯状态记录（事件模式）。 |
| **SelfAction** | 通过**名称**标识，在当前节点上执行，不改变状态。典型场景：自旋、重试、数据采集。 |

### 组（Group）

构建期的组织概念。组在成员节点间共享钩子和自操作。

- **钩子包装**：OnEnter → `Group.OnEnter` 然后 `Node.OnEnter`；OnExit → `Node.OnExit` 然后 `Group.OnExit`
- **自操作合并**：组自操作合并到每个成员节点的 `SelfActions` map 中，名称冲突则 `Build()` 报错
- 一个节点最多属于**一个**组
- 组在**构建期展开**，运行时没有 Group 结构体

---

## Builder API

Builder 使用 **Gin 风格闭包模式**定义图结构。

### 系统起始节点

```go
b := sm.NewBuilder[OrderMeta]()

b.Node(sm.NodeStart, func(n *sm.NodeBuilder[OrderMeta]) {
    n.Transition("pending", initHandler)
})
```

### 普通节点

```go
b.Node("pending", func(n *sm.NodeBuilder[OrderMeta]) {
    n.Transition("approved", myHandler)
    n.Transition("rejected")              // 无 handler — 事件模式
    n.Self("audit", auditHandler)          // 命名自操作
    n.OnEnter(func(ctx sm.Context[OrderMeta]) error {
        log.Println("进入 pending")
        return nil
    })
    n.OnExit(func(ctx sm.Context[OrderMeta]) error {
        log.Println("离开 pending")
        return nil
    })
})
```

### 终止转换

```go
b.Node("shipped", func(n *sm.NodeBuilder[OrderMeta]) {
    n.Transition(sm.NodeEnd, completeHandler) // 有 Handler
})

b.Node("cancelled", func(n *sm.NodeBuilder[OrderMeta]) {
    n.Transition(sm.NodeEnd)                  // 无 Handler — 事件模式
})
// 未显式声明时 NodeEnd 自动创建
```

### 节点分组

```go
b.Group("fulfillment", func(g *sm.GroupBuilder[OrderMeta]) {
    g.OnEnter(func(ctx sm.Context[OrderMeta]) error {
        log.Println("进入履约阶段")
        return nil
    })
    g.OnExit(func(ctx sm.Context[OrderMeta]) error {
        log.Println("离开履约阶段")
        return nil
    })
    g.Self("audit", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
        log.Println("履约审计")
        return nil
    }))

    g.Node("paid", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("shipped", shipHandler)
    })
    g.Node("shipped", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition(sm.NodeEnd, deliverHandler)
    })
})
```

### 机器级钩子

```go
b.OnMachineEnter(func(ctx sm.Context[OrderMeta]) error {
    log.Printf("机器 %s 启动", ctx.MachineID)
    return nil
})

b.OnMachineExit(func(ctx sm.Context[OrderMeta]) error {
    log.Printf("机器 %s 结束 (state=%d)", ctx.MachineID, ctx.State)
    return nil
})
```

### 构建与验证

```go
graph, err := b.Build()
```

`Build()` 执行以下验证：

| # | 验证项 | 错误 |
|---|--------|------|
| 1 | 节点 ID 不重复 | `ErrGraphInvalid` |
| 2 | 节点不属于多个组 | `ErrNodeInMultipleGroups` |
| 3 | `NodeStart` 已声明 | `ErrGraphInvalid` |
| 4 | `NodeEnd` 无出边 | `ErrGraphInvalid` |
| 5 | 所有 Transition 目标存在 | `ErrGraphInvalid` |
| 6 | 所有节点从 `NodeStart` 可达且能到达 `NodeEnd`（BFS） | `ErrGraphInvalid` |
| 7 | Group 与 Node 的自操作名称不得冲突 | `ErrSelfActionConflict` |

---

## Machine API

所有运行时方法以 `context.Context` 作为第一个参数。

### 创建机器

```go
ctx := context.Background()

// 裸模式（默认）—— 非并发安全，并发写入音 panic
m := sm.New("order-001", graph, sm.WithMetadata(OrderMeta{OrderID: "ORD-001"}))
defer m.Close() // 裸模式是 no-op

// 通过 Manager 创建（裸模式，默认）
mgr := sm.NewManager(graph)
m, err := mgr.Create(ctx, "order-001", sm.WithMetadata(OrderMeta{OrderID: "ORD-001"}))

// 通过 Manager 创建 Actor 模式（并发安全）
mgr := sm.NewManager(graph, sm.WithActor[OrderMeta]())
m, err := mgr.Create(ctx, "order-001")
defer m.Close() // 停止事件循环 goroutine

// Actor 模式 + 深拷贝（当 T 包含指针类型时）
mgr := sm.NewManager(graph, sm.WithActor(sm.WithClone(func(m OrderMeta) OrderMeta {
    // 深拷贝指针字段
    return m
})))

// 独立 Actor（封装裸模式机器）
raw := sm.New("order-001", graph)
a := sm.NewActor(raw)
defer a.Close()
```

### 转换状态

```go
// 无事件数据
err := m.TransitTo(ctx, "paid", nil)

// 携带单次调用事件数据（在所有 handler/hook 中通过 ctx.Event 访问）
err := m.TransitTo(ctx, "filled", &ExecutionReport{CumFilledQty: qty})

// 先执行命名自操作再转换
err := m.TransitTo(ctx, "shipped", nil, "audit")
err := m.TransitTo(ctx, "shipped", &report, "audit", "log")
```

**`TransitTo` 内部执行顺序**：

```
enterWrite() — 若有写入正在进行则 panic（类似 Go map）
  1. 检查状态（必须是 Running）
  2. 检查 cancelPending → 为 true 则立即取消
  3. 查找到目标节点的 Transition
  4. 验证自操作名称
  5. buildContext
exitWrite()

预提交（无锁，任何失败即中止，不改变状态）：
  a. 按名称执行指定的自操作
  b. 运行当前节点的 OnExit 钉子
  c. 依次执行 Transition Handler（若有；无则跳过）

enterWrite()
━━━ 当前节点已更新 ━━━
exitWrite()

后提交（无锁，不回滚）：
  a. 运行目标节点的 OnEnter 钉子
  b. 若目标为 NodeEnd → 标记 Completed，运行 OnMachineExit

onPersist（在 TransitTo 返回前调用）
```

### 执行自操作

```go
// 无事件数据
err := m.RunSelf(ctx, "audit", nil)

// 携带事件数据
err := m.RunSelf(ctx, "poll", &PollResult{Status: "ok"})
```

`RunSelf` 成功返回前会持久化当前快照。

### Actor 插件串行区

`ActorDo` 和 `ActorDoByKey` 是只属于 actor 插件层的 helper，用来在单 machine 的串行区内做 read-decide-act。它们不会修改核心 `Machine[T]` 接口，也不会对裸机做任何降级处理。

```go
type OrderMeta struct {
    Retryable bool
}

err := sm.ActorDoByKey(ctx, mgr, "order-001", func(o sm.ActorOwner[OrderMeta]) error {
    switch {
    case o.CurrentNode() == "shipped":
        return nil // 幂等返回
    case o.Metadata().Retryable:
        return o.RunSelf("retry", nil)
    default:
        return o.TransitTo("shipped", nil, "audit")
    }
})
```

`ActorDo` 和 `ActorDoByKey` 顶层回调成功返回时不会自动持久化。
内置写方法（`TransitTo`、`RunSelf`、`Cancel`、`ForceState`）成功后已经会自动持久化。
只有在回调里直接修改 live state、而没有经过这些方法时，才需要显式调用 `o.Persist()`。

```go
type OrderMeta struct {
    RetryCount *int
}

err := sm.ActorDo(ctx, actor, func(o sm.ActorOwner[OrderMeta]) error {
    *o.Metadata().RetryCount += 1
    return o.Persist()
})
```

`o.Persist()` 会立刻刷新当前快照；如果没有配置持久化回调或 Store，直接返回 `ErrPersistenceDisabled`。
`ActorDo` 只接受 actor-backed machine；如果传入裸机，直接返回 `ErrActorRequired`。`ActorDoByKey` 会先通过 `Manager.Get` 取 machine，再执行同样的 actor-only 规则。

### 向 Handler 传递单次调用数据

`ctx.Event` 携带单次调用的瞬态数据 — 不持久化到快照。

```go
type FillReport struct{ CumFilledQty decimal.Decimal }

fillHandler := sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
    report := ctx.Event.(*FillReport)
    ctx.Metadata.FilledQty = report.CumFilledQty
    return nil
})

// 调用侧：
m.TransitTo(ctx, "filled", &FillReport{CumFilledQty: qty})
```

### 取消

```go
// 优雅取消 — 在下次 TransitTo 时生效
err := m.Cancel(ctx, false)

// 强制取消 — 立即设置为 Cancelled 状态
err := m.Cancel(ctx, true)
```

### 强制跳转

```go
// 绕过所有图规则 — 不执行钩子或 Handler
err := m.ForceState(ctx, "paid")
```

### 查询状态

```go
m.ID()          // "order-001"
m.CurrentNode() // 当前 NodeID
m.State()       // MachineRunning | MachineCompleted | MachineCancelled
m.IsCompleted() // bool
```

---

## 并发模式

`go-statemachine` 提供两种模式，均实现 `Machine[T]` 接口：

| 模式 | 类型 | 并发安全 | 适用场景 |
|------|------|-------------|----------|
| **裸模式** | `machine[T]` | 不安全—并发写入音 panic | 单 goroutine 或外部序列化访问 |
| **Actor 模式** | `actor[T]` 封装 `machine[T]` | 安全—写入通过 goroutine + channel 序列化 | 多 goroutine 共享访问 |

### 裸模式（默认）

```go
m := sm.New("order-001", graph)
// 在单个 goroutine 中使用，或外部序列化访问。
// 并发写入类似 map 并发写入一样 panic。
m.TransitTo(ctx, "paid", nil)
defer m.Close() // 裸模式是 no-op
```

### Actor 模式

```go
// 通过 Manager 选项（推荐，适合共享机器）：
mgr := sm.NewManager(graph, sm.WithActor[OrderMeta]())
m, _ := mgr.Create(ctx, "order-001")
defer m.Close() // 停止事件循环 goroutine

// 独立封装（包装任意裸模式机器）：
raw := sm.New("order-001", graph)
a := sm.NewActor(raw)
defer a.Close()

a.TransitTo(ctx, "paid", nil) // 如分多个 goroutine 安全可用
```

读操作（`CurrentNode`、`State`、`IsCompleted`、`Snapshot`）在 Actor 模式下始终通过 `atomic.Value` 无锁读取。

### Metadata 深拷贝（WithClone）

当 `T` 包含指针类型（如 `*big.Int`、`decimal.Decimal`）时，`Snapshot().Metadata` 默认与 Actor 内部状态共享可变内存。如果外部 goroutine 在 Actor 处理写操作时读取快照，将导致数据竞争。

`WithClone` 通过在每次快照时深拷贝 metadata 解决此问题：

```go
type OrderMeta struct {
    Amount *big.Int
}

cloneFn := func(m OrderMeta) OrderMeta {
    return OrderMeta{Amount: new(big.Int).Set(m.Amount)}
}

// 独立 Actor
raw := sm.New("order-001", graph, sm.WithMetadata(meta))
a := sm.NewActor(raw, sm.WithClone(cloneFn))

// 通过 Manager — clone 在 Recover() 后自动注入
mgr := sm.NewManager(graph,
    sm.WithStore(store),
    sm.WithActor(sm.WithClone(cloneFn)),
)
```

`WithClone` 是 `ActorOption[T]` — 仅在 Actor 模式下生效。裸模式不受影响。纯值类型 `T`（无指针）不需要 `WithClone`。

---

## 实现 Handler

### ActionHandler 接口

```go
type ActionHandler[T any] interface {
    Execute(ctx Context[T]) error
}
```

**函数适配器：**

```go
handler := sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
    return processPayment(ctx.Metadata.OrderID)
})
```

**结构体实现接口：**

```go
type PaymentHandler struct {
    gateway PaymentGateway
}

func (h *PaymentHandler) Execute(ctx sm.Context[OrderMeta]) error {
    return h.gateway.Charge(ctx.Metadata.OrderID, ctx.Metadata.Amount)
}
```

### Context

每个 Handler 和钩子都会收到一个内嵌 `context.Context` 的 `Context[T]`：

```go
type Context[T any] struct {
    context.Context
    MachineID   string
    CurrentNode NodeID
    State       MachineState
    Metadata    T
    Event       any // 单次调用的瞬态数据；不持久化
}
```

Handler 可以直接使用 Go context 的方法：

```go
handler := sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
    select {
    case <-ctx.Done():
        return ctx.Err()
    default:
        return doWork(ctx.Metadata.OrderID)
    }
})
```

---

## Manager

`Manager[T]` 通过 key 管理多个 `Machine[T]` 实例，内置并发安全。

```go
ctx := context.Background()
mgr := sm.NewManager(graph)

m, err := mgr.Create(ctx, "order-001", sm.WithMetadata(OrderMeta{OrderID: "001"}))
m, ok := mgr.Get("order-001")
err := mgr.Cancel(ctx, "order-001", true)
err := mgr.ForceState(ctx, "order-001", "paid")
mgr.Range(func(key string, m sm.Machine[OrderMeta]) bool {
    return true
})
```

当机器到达终态（`Completed` 或 `Cancelled`）时，会**自动从 Manager 中移除**并从 Store 中删除。

`Range` 采用**快照语义**：先在读锁内复制当前 Manager 内容，释放锁后再调用 `fn`。
这意味着：

- `fn` 内可以安全调用任意 `Manager` 或 `Machine` 方法，包括可能让机器完成或取消的方法。
- 快照之后新增或移除的机器，对本次 `Range` 不可见。
- 传给 `fn` 的某台机器，在 `fn` 真正执行时，可能已经不在 Manager 中。
- 遍历顺序不保证稳定。

---

## 持久化与恢复

### 实现 Store 接口

```go
type Store[T any] interface {
    Save(ctx context.Context, key string, snapshot Snapshot[T]) error
    Load(ctx context.Context, key string) (Snapshot[T], error)
    Delete(ctx context.Context, key string) error
    ListAll(ctx context.Context) (map[string]Snapshot[T], error)
}
```

### 示例：内存 Store

```go
type MemStore[T any] struct {
    mu   sync.RWMutex
    data map[string]sm.Snapshot[T]
}

func (s *MemStore[T]) Save(ctx context.Context, key string, snap sm.Snapshot[T]) error {
    s.mu.Lock()
    defer s.mu.Unlock()
    s.data[key] = snap
    return nil
}

func (s *MemStore[T]) Load(ctx context.Context, key string) (sm.Snapshot[T], error) {
    s.mu.RLock()
    defer s.mu.RUnlock()
    snap, ok := s.data[key]
    if !ok {
        return sm.Snapshot[T]{}, fmt.Errorf("not found: %s", key)
    }
    return snap, nil
}

func (s *MemStore[T]) Delete(ctx context.Context, key string) error {
    s.mu.Lock()
    defer s.mu.Unlock()
    delete(s.data, key)
    return nil
}

func (s *MemStore[T]) ListAll(ctx context.Context) (map[string]sm.Snapshot[T], error) {
    s.mu.RLock()
    defer s.mu.RUnlock()
    result := make(map[string]sm.Snapshot[T], len(s.data))
    for k, v := range s.data {
        result[k] = v
    }
    return result, nil
}
```

### 集成使用

```go
store := &MemStore[OrderMeta]{data: make(map[string]sm.Snapshot[OrderMeta])}
mgr := sm.NewManager(graph, sm.WithStore(store))

m, _ := mgr.Create(ctx, "order-001")
m.TransitTo(ctx, "pending", nil)  // 快照已保存
m.RunSelf(ctx, "audit", nil)      // 快照已保存

// 重启后
mgr2 := sm.NewManager(graph, sm.WithStore(store))
err := mgr2.Recover(ctx)
```

内置写方法会自动持久化。`ActorDo` 或 `ActorDoByKey` 里如果直接修改了 live state，则需要显式调用 `o.Persist()` 来刷新当前快照。

### 快照格式

```go
type Snapshot[T any] struct {
    MachineID     string       `json:"machine_id"`
    CurrentNode   NodeID       `json:"current_node"`
    State         MachineState `json:"state"`
    CancelPending bool         `json:"cancel_pending"`
    Metadata      T            `json:"metadata"`
}
```

---

## 错误处理

所有错误都是**哨兵错误**，可用 `errors.Is` 检查：

### 构建期错误

| 错误 | 描述 |
|------|------|
| `ErrGraphInvalid` | 图结构验证失败 |
| `ErrNodeInMultipleGroups` | 节点被添加到多个组 |

### 运行时错误

| 错误 | 描述 |
|------|------|
| `ErrMachineNotRunning` | 对已完成或已取消的机器执行操作 |
| `ErrNoTransition` | 当前节点到目标节点没有 Transition |
| `ErrSelfActionNotFound` | 当前节点上未找到指定名称的自操作 |
| `ErrCancelPending` | `TransitTo` 检测到挂起的取消并完成了取消操作 |
| `ErrNodeNotFound` | `ForceState` 目标节点在图中不存在 |

### 后提交哨兵错误

| 错误 | 描述 |
|------|------|
| `ErrOnEnterFailed` | 状态已提交后 OnEnter 钩子失败 |
| `ErrOnMachineExitFailed` | 机器标记为终态后 OnMachineExit 钩子失败 |
| `ErrPersistenceDisabled` | 未启用持久化时调用了 `ActorOwner.Persist()` |
| `ErrStoreFailure` | 状态已提交后持久化回调失败 |

### 构建期错误（补充）

| 错误 | 描述 |
|------|------|
| `ErrSelfActionConflict` | Group 和 Node 定义了同名的自操作 |

### Manager 错误

| 错误 | 描述 |
|------|------|
| `ErrMachineExists` | 使用已存在的 key 调用 `Create` |
| `ErrMachineNotFound` | 使用未知 key 调用 `Cancel` 或 `ForceState` |

---

## 完整示例：订单工作流

```go
package main

import (
    "context"
    sm "github.com/smallAndUgly/go-statemachine"
    "log"
)

type OrderMeta struct {
    OrderID string
    Amount  float64
}

func main() {
    ctx := context.Background()
    b := sm.NewBuilder[OrderMeta]()

    b.OnMachineEnter(func(ctx sm.Context[OrderMeta]) error {
        log.Printf("[%s] 机器启动", ctx.MachineID)
        return nil
    })
    b.OnMachineExit(func(ctx sm.Context[OrderMeta]) error {
        log.Printf("[%s] 机器结束, state=%d", ctx.MachineID, ctx.State)
        return nil
    })

    b.Node(sm.NodeStart, func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("pending", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] 订单已创建", ctx.MachineID)
            return nil
        }))
    })

    b.Node("pending", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("paid", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] 支付: order=%s, amount=%.2f", ctx.MachineID, ctx.Metadata.OrderID, ctx.Metadata.Amount)
            return nil
        }))
        n.Transition("cancelled", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] 订单取消", ctx.MachineID)
            return nil
        }))
    })

    b.Group("fulfillment", func(g *sm.GroupBuilder[OrderMeta]) {
        g.OnEnter(func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] 进入履约阶段", ctx.MachineID)
            return nil
        })
        g.Self("audit", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] 审计日志", ctx.MachineID)
            return nil
        }))
        g.Node("paid", func(n *sm.NodeBuilder[OrderMeta]) {
            n.Transition("shipped", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
                log.Printf("[%s] 已发货", ctx.MachineID)
                return nil
            }))
        })
        g.Node("shipped", func(n *sm.NodeBuilder[OrderMeta]) {
            n.Transition(sm.NodeEnd, sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
                log.Printf("[%s] 已签收", ctx.MachineID)
                return nil
            }))
        })
    })

    b.Node("cancelled", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition(sm.NodeEnd) // 无 Handler — 事件模式
    })

    graph, _ := b.Build()
    mgr := sm.NewManager(graph)

    // 正常流程
    m, _ := mgr.Create(ctx, "order-001", sm.WithMetadata(OrderMeta{OrderID: "ORD-001", Amount: 99.90}))
    m.TransitTo(ctx, "pending", nil)
    m.TransitTo(ctx, "paid", nil)
    m.TransitTo(ctx, "shipped", nil, "audit") // 发货前执行命名自操作
    m.TransitTo(ctx, sm.NodeEnd, nil)
    log.Printf("order-001 completed=%v", m.IsCompleted())

    // 强制取消
    m2, _ := mgr.Create(ctx, "order-002")
    m2.Cancel(ctx, true)

    // 优雅取消
    m3, _ := mgr.Create(ctx, "order-003")
    m3.TransitTo(ctx, "pending", nil)
    m3.Cancel(ctx, false)
    err := m3.TransitTo(ctx, "paid", nil) // 触发取消
    log.Printf("order-003 cancel: %v", err) // ErrCancelPending
}
```

---

## 架构

```
┌────────────────────────────────────────────────────────────┐
│                       Manager[T]                           │
│  ┌──────────────────┐  ┌──────────────────┐               │
│  │   actor[T] #1    │  │   machine[T] #2  │  ...          │
│  │ (WithActor 选项) │  │ （裸模式，默认）   │               │
│  │ ┌──────────────┐ │  └──────────┬───────┘               │
│  │ │  machine[T]  │ │             │                        │
│  │ └──────┬───────┘ │             │                        │
│  └────────┼─────────┘             │                        │
│           └───────────────────────┘                        │
│       均实现 Machine[T] 接口                                   │
│                     ┌─────────────┐                        │
│                     │  Graph[T]   │ （共享、不可变）            │
│                     └─────────────┘                        │
│         ┌──────────────────────────────────┐               │
│         │      Store[T]（可选）             │               │
│         │  Save / Load / Delete / ListAll  │               │
│         └──────────────────────────────────┘               │
└────────────────────────────────────────────────────────────┘
```

---

## 设计决策

| 决策 | 理由 |
|------|------|
| 全链路泛型（`[T any]`） | 编译期类型安全。Metadata 零类型断言。 |
| 系统定义 `NodeStart`/`NodeEnd` | 消除配置错误。一致的入口/出口。 |
| 所有运行时方法带 `context.Context` | 符合 Go 惯例。支持取消、超时和值传递。 |
| 扁平单包 | 无循环依赖，导入路径简洁。 |
| Gin 风格闭包 | 符合人体工学的 Builder API。有作用域的节点/组配置。 |
| 构建期 BFS 验证 | 在创建任何机器之前捕获孤立节点和死胡同。 |
| 预/后提交分离 | 明确契约：预提交可安全重试，后提交可能需要补偿。 |
| 裸结构体 + Actor 插件 | 裸 `machine[T]` 并发写入时 panic（类似 Go map）。`actor[T]` 通过 goroutine + channel 封装实现并发安全访问。两者均实现 `Machine[T]`。热路径无 mutex。 |
| Actor 作用域的 `WithClone` | 深拷贝仅在 Actor 边界（存在并发读的地方）生效。裸模式不受影响。clone 存活在 `wrap` 闭包中，`Recover()` 自动注入。 |
| 公开 `Graph.Node()` 深拷贝 | 外部调用者无法修改共享图。 |
| Manager 终态自动清理 | 终态机器从 map 移除并从 Store 删除。 |

---

## API 参考

### 常量

| 常量 | 值 | 描述 |
|------|------|------|
| `NodeStart` | `"__start__"` | 系统定义的起始节点 |
| `NodeEnd` | `"__end__"` | 系统定义的终止节点 |

### 类型

| 类型 | 描述 |
|------|------|
| `NodeID` | `string` — 唯一节点标识 |
| `ActionKind` | _已移除_ — `Transition` 和 `SelfAction` 已结构化分离 |
| `MachineState` | `int` — `MachineRunning`、`MachineCompleted`、`MachineCancelled` |
| `Context[T]` | 执行上下文；内嵌 `context.Context`，类型化 `Metadata T`，单次调用瞬态数据 `Event any` |
| `ActionHandler[T]` | 接口：`Execute(Context[T]) error` |
| `ActionHandlerFunc[T]` | `func(Context[T]) error` — 将函数适配为 `ActionHandler[T]` |
| `Hook[T]` | `func(Context[T]) error` — 生命周期回调 |
| `TransitionDef[T]` | 推进行动定义：`Target NodeID`，可选 `Handlers []ActionHandler[T]` |
| `Snapshot[T]` | 可 JSON 序列化的机器状态，用于持久化 |
| `ActorOption[T]` | `func(*actor[T])` — 在创建时配置 Actor |

### Builder

| 方法 | 描述 |
|------|------|
| `NewBuilder[T]()` | 创建新的图构建器 |
| `b.Node(id, configure)` | 添加节点 |
| `b.Group(name, configure)` | 添加节点分组 |
| `b.OnMachineEnter(hook)` | 设置机器级入口钩子 |
| `b.OnMachineExit(hook)` | 设置机器级出口钩子 |
| `b.Build()` | 验证并构建不可变 `*Graph[T]` |

### Machine

| 方法 | 描述 |
|------|------|
| `New[T](id, graph, opts...)` | 从 `NodeStart` 创建机器 |
| `FromSnapshot[T](graph, snap)` | 从快照恢复机器 |
| `m.TransitTo(ctx, target, event, selfActions...)` | 驱动转换 |
| `m.RunSelf(ctx, name, event)` | 执行命名自操作，并在成功后持久化 |
| `m.Cancel(ctx, force)` | 取消机器 |
| `m.ForceState(ctx, node)` | 跳转到任意节点，绕过所有图规则 |
| `m.BuildContext(ctx, event)` | 构建执行上下文 |
| `m.Close()` | 释放资源；裸模式为 no-op，Actor 模式停止事件循环 goroutine |
| `NewActor[T](m, opts...)` | 将裸 `Machine[T]` 封装为并发安全的 Actor |
| `WithClone[T](fn)` | Actor 选项：在快照中深拷贝 metadata（`T` 包含指针时必须） |
| `WithOnPersist[T](fn)` | 独立选项：设置持久化回调 |
| `ActorDo[T](ctx, m, fn)` | 在 actor-backed machine 的串行区内执行回调；需要手动刷快照时调用 `o.Persist()` |
| `ActorDoByKey[T](ctx, mgr, key, fn)` | 先按 key 取 machine，再执行同样的 actor-only 串行区回调 |
| `ActorOwner[T].Persist()` | 显式刷新当前 actor 快照；未启用持久化时返回 `ErrPersistenceDisabled` |

### Manager

| 方法 | 描述 |
|------|------|
| `NewManager[T](graph, opts...)` | 创建 Manager |
| `WithStore[T](store)` | Manager 选项：启用持久化 |
| `WithActor[T](opts...)` | Manager 选项：将所有机器封装为 Actor（并发安全） |
| `mgr.Create(ctx, key, opts...)` | 创建并注册新机器 |
| `mgr.Get(key)` | 按 key 获取机器 |
| `mgr.Range(fn)` | 遍历当前机器快照；`fn` 返回 `false` 可提前停止 |
| `mgr.Cancel(ctx, key, force)` | 按 key 取消机器 |
| `mgr.ForceState(ctx, key, node)` | 强制机器到指定状态 |
| `mgr.Recover(ctx)` | 从 Store 恢复所有未完成的机器 |

---

## 许可证

Apache License 2.0
