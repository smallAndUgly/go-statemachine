# go-statemachine

A lightweight, generics-based, compile-time validated, directed-graph state machine engine for Go.

[![Go Reference](https://pkg.go.dev/badge/github.com/smallAndUgly/go-statemachine.svg)](https://pkg.go.dev/github.com/smallAndUgly/go-statemachine)
[![Go Report Card](https://goreportcard.com/badge/github.com/smallAndUgly/go-statemachine)](https://goreportcard.com/report/github.com/smallAndUgly/go-statemachine)

English · [简体中文](./README.zh-CN.md)

---

## Features

- **Type-Safe Generics** — `Context[T]`, `Machine[T]`, `Store[T]` — full compile-time type safety, zero type assertions.
- **System-Defined Start/End** — `NodeStart` (`__start__`) and `NodeEnd` (`__end__`) are system constants. No configuration needed.
- **context.Context Integration** — All runtime methods accept `context.Context`. `Context[T]` embeds `context.Context` for cancellation, deadlines, and value propagation.
- **Compile-time Graph Validation** — BFS reachability check ensures every node is reachable from `NodeStart` and can reach `NodeEnd`.
- **Immutable Graph** — Built once, shared safely across all machine instances.
- **Node Groups** — Group nodes to share lifecycle hooks and self-actions. Expanded at build time — zero runtime overhead.
- **Transaction Semantics** — Pre-commit phase aborts on failure with no state change. Post-commit phase never rolls back.
- **Pluggable Persistence** — Implement `Store[T]` to persist snapshots. Manager auto-recovers on restart.
- **Manager** — Manages multiple machine instances by key with built-in concurrency safety.
- **Force Operations** — `ForceState` bypasses graph rules for admin/ops. `Cancel` supports graceful and immediate modes.

---

## Installation

```bash
go get github.com/smallAndUgly/go-statemachine
```

Requires **Go 1.23+**.

---

## Quick Start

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
            log.Println("Order created")
            return nil
        }))
    })

    b.Node("pending", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("paid", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("Processing payment: order=%s", ctx.Metadata.OrderID)
            return nil
        }))
    })

    b.Node("paid", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition(sm.NodeEnd, sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Println("Order fulfilled")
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

## Core Concepts

### Graph

An immutable directed graph built at compile time. One `Graph[T]` is shared by all `Machine[T]` instances.

- **System-defined start**: `NodeStart` (`__start__`) — must be declared with transitions
- **System-defined end**: `NodeEnd` (`__end__`) — auto-created if not declared
- All nodes must be **reachable from `NodeStart`** and **able to reach `NodeEnd`** (BFS validated)
- Connections are fixed after `Build()` — no runtime modification

### Node

A vertex in the graph representing a discrete state.

| Field | Type | Description |
|-------|------|-------------|
| `ID` | `NodeID` | Unique identifier |
| `Transitions` | `[]TransitionDef[T]` | Transition list, indexed by target node |
| `SelfActions` | `map[string]ActionHandler[T]` | Named self-actions (name → handler), includes Group-expanded actions |
| `OnEnter` | `[]Hook[T]` | Entry hooks: Group.OnEnter → Node.OnEnter |
| `OnExit` | `[]Hook[T]` | Exit hooks: Node.OnExit → Group.OnExit |

### Action

An operation unit attached to a node.

| Kind | Description |
|------|-------------|
| **Transition** | Drives the machine to a different node. **Handlers are optional** — supports 0, 1, or multiple handlers executed in order. Omitting all handlers makes it pure state recording (event mode). |
| **SelfAction** | Identified by **name**, executed on the current node without state change. Typical uses: spin, retry, data collection. |

### Group

A build-time organizational concept. Groups share hooks and self-actions across member nodes.

- **Hook wrapping**: OnEnter → `Group.OnEnter` then `Node.OnEnter`; OnExit → `Node.OnExit` then `Group.OnExit`
- **SelfAction merging**: Group self-actions merged into each member node's `SelfActions` map; name conflicts fail at `Build()`
- A node belongs to **at most one** group
- Groups are **expanded at build time** — no runtime Group struct exists

---

## Builder API

The builder uses a **Gin-style closure pattern** for ergonomic graph definition.

### System Start Node

```go
b := sm.NewBuilder[OrderMeta]()

b.Node(sm.NodeStart, func(n *sm.NodeBuilder[OrderMeta]) {
    n.Transition("pending", initHandler)
})
```

### Standalone Node

```go
b.Node("pending", func(n *sm.NodeBuilder[OrderMeta]) {
    n.Transition("approved", myHandler)
    n.Transition("rejected")              // no handler — event mode
    n.Self("audit", auditHandler)          // named self-action
    n.OnEnter(func(ctx sm.Context[OrderMeta]) error {
        log.Println("Entering pending")
        return nil
    })
    n.OnExit(func(ctx sm.Context[OrderMeta]) error {
        log.Println("Leaving pending")
        return nil
    })
})
```

### Terminal Transitions

```go
b.Node("shipped", func(n *sm.NodeBuilder[OrderMeta]) {
    n.Transition(sm.NodeEnd, completeHandler) // with handler
})

b.Node("cancelled", func(n *sm.NodeBuilder[OrderMeta]) {
    n.Transition(sm.NodeEnd)                  // no handler — event mode
})
// NodeEnd is auto-created if not explicitly declared
```

### Node Group

```go
b.Group("fulfillment", func(g *sm.GroupBuilder[OrderMeta]) {
    g.OnEnter(func(ctx sm.Context[OrderMeta]) error {
        log.Println("Entering fulfillment phase")
        return nil
    })
    g.OnExit(func(ctx sm.Context[OrderMeta]) error {
        log.Println("Leaving fulfillment phase")
        return nil
    })
    g.Self("audit", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
        log.Println("Fulfillment audit")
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

### Machine-Level Hooks

```go
b.OnMachineEnter(func(ctx sm.Context[OrderMeta]) error {
    log.Printf("Machine %s started", ctx.MachineID)
    return nil
})

b.OnMachineExit(func(ctx sm.Context[OrderMeta]) error {
    log.Printf("Machine %s ended (state=%d)", ctx.MachineID, ctx.State)
    return nil
})
```

### Build & Validate

```go
graph, err := b.Build()
```

`Build()` validates:

| # | Validation | Error |
|---|-----------|-------|
| 1 | No duplicate node IDs | `ErrGraphInvalid` |
| 2 | No node in multiple groups | `ErrNodeInMultipleGroups` |
| 3 | `NodeStart` declared | `ErrGraphInvalid` |
| 4 | `NodeEnd` has no outgoing transitions | `ErrGraphInvalid` |
| 5 | All transition targets exist | `ErrGraphInvalid` |
| 6 | All nodes reachable from `NodeStart` AND can reach `NodeEnd` (BFS) | `ErrGraphInvalid` |
| 7 | Group and node self-action names do not conflict | `ErrSelfActionConflict` |

---

## Machine API

All runtime methods accept `context.Context` as the first parameter.

### Creating Machines

```go
ctx := context.Background()

// Direct creation (no manager)
m := sm.New("order-001", graph, sm.WithMetadata(OrderMeta{OrderID: "ORD-001"}))

// Via Manager (recommended)
mgr := sm.NewManager(graph)
m, err := mgr.Create(ctx, "order-001", sm.WithMetadata(OrderMeta{OrderID: "ORD-001"}))
```

### Transitioning States

```go
// No event data
err := m.TransitTo(ctx, "paid", nil)

// With per-call event data (available via ctx.Event in all handlers/hooks)
err := m.TransitTo(ctx, "filled", &ExecutionReport{CumFilledQty: qty})

// With named self-actions executed first
err := m.TransitTo(ctx, "shipped", nil, "audit")
err := m.TransitTo(ctx, "shipped", &report, "audit", "log")
```

**Execution order within `TransitTo`**:

```
Phase 1 — Acquire & Validate (mu locked):
  1. acquireBusy(ctx) → busy=true or reentrant or ErrMachineBusy
  2. Check cancelPending → if true, cancel immediately
  3. Find transition to target node
  4. Validate self-action names
  5. buildContext, mu.Unlock()

Phase 2 — Pre-commit Execution (UNLOCKED):
  a. Execute specified self-actions (by name)
  b. Run current node’s OnExit hooks
  c. Execute transition handlers in order (if any; skip if empty)
  (abort on any failure, no state change)

Phase 3 — Commit (mu locked):
  ━━━ current node updated ━━━

Phase 4 — Post-commit (UNLOCKED, no rollback):
  a. Run target node’s OnEnter hooks
  b. If target is NodeEnd → mark Completed, run OnMachineExit

Phase 5 — Finalize (mu locked → UNLOCKED):
  snapshot + releaseBusy + onPersist
```

### Running Self-Actions

```go
// No event data
err := m.RunSelf(ctx, "audit", nil)

// With per-call event data
err := m.RunSelf(ctx, "poll", &PollResult{Status: "ok"})
```

### Passing Per-Call Data to Handlers

`ctx.Event` carries transient data for a single call — it is not persisted in snapshots.

```go
type FillReport struct{ CumFilledQty decimal.Decimal }

fillHandler := sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
    report := ctx.Event.(*FillReport)
    ctx.Metadata.FilledQty = report.CumFilledQty
    return nil
})

// At call site:
m.TransitTo(ctx, "filled", &FillReport{CumFilledQty: qty})
```

### Cancelling

```go
// Graceful — takes effect on the NEXT TransitTo call
err := m.Cancel(ctx, false)

// Force — immediately sets state to Cancelled
err := m.Cancel(ctx, true)
```

### Force State

```go
// Bypass all graph rules — no hooks or handlers executed
err := m.ForceState(ctx, "paid")
```

### Inspecting State

```go
m.ID()          // "order-001"
m.CurrentNode() // current NodeID
m.State()       // MachineRunning | MachineCompleted | MachineCancelled
m.IsCompleted() // bool
```

---

## Implementing Handlers

### ActionHandler Interface

```go
type ActionHandler[T any] interface {
    Execute(ctx Context[T]) error
}
```

**Function adapter:**

```go
handler := sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
    return processPayment(ctx.Metadata.OrderID)
})
```

**Struct implementing the interface:**

```go
type PaymentHandler struct {
    gateway PaymentGateway
}

func (h *PaymentHandler) Execute(ctx sm.Context[OrderMeta]) error {
    return h.gateway.Charge(ctx.Metadata.OrderID, ctx.Metadata.Amount)
}
```

### Context

Every handler and hook receives a `Context[T]` that embeds `context.Context`:

```go
type Context[T any] struct {
    context.Context
    MachineID   string
    CurrentNode NodeID
    State       MachineState
    Metadata    T
    Event       any // per-call transient data; not persisted
}
```

Handlers can access Go context methods directly:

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

`Manager[T]` manages multiple `Machine[T]` instances by key with built-in concurrency safety.

```go
ctx := context.Background()
mgr := sm.NewManager(graph)

m, err := mgr.Create(ctx, "order-001", sm.WithMetadata(OrderMeta{OrderID: "001"}))
m, ok := mgr.Get("order-001")
err := mgr.Cancel(ctx, "order-001", true)
err := mgr.ForceState(ctx, "order-001", "paid")
mgr.Range(func(key string, m *sm.Machine[OrderMeta]) bool {
    return true
})
```

When a machine reaches a terminal state (`Completed` or `Cancelled`), it is **automatically removed** from the manager and deleted from the store.

`Range` uses **snapshot semantics**: it snapshots the current manager contents under a read lock, releases the lock, and then calls `fn`.
This means:

- `fn` may safely call any `Manager` or `Machine` methods, including methods that can complete or cancel machines.
- Machines added or removed after the snapshot is taken are not visible in the current `Range` call.
- A machine passed to `fn` may already have been removed from the manager by the time `fn` runs.
- Iteration order is undefined.

---

## Persistence & Recovery

### Implementing the Store Interface

```go
type Store[T any] interface {
    Save(ctx context.Context, key string, snapshot Snapshot[T]) error
    Load(ctx context.Context, key string) (Snapshot[T], error)
    Delete(ctx context.Context, key string) error
    ListAll(ctx context.Context) (map[string]Snapshot[T], error)
}
```

### Example: In-Memory Store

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

### Wiring It Up

```go
store := &MemStore[OrderMeta]{data: make(map[string]sm.Snapshot[OrderMeta])}
mgr := sm.NewManager(graph, sm.WithStore(store))

m, _ := mgr.Create(ctx, "order-001")
m.TransitTo(ctx, "pending", nil)  // snapshot saved

// After restart
mgr2 := sm.NewManager(graph, sm.WithStore(store))
err := mgr2.Recover(ctx)
```

### Snapshot Format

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

## Error Handling

All errors are **sentinel errors** checkable with `errors.Is`:

### Build-time Errors

| Error | Description |
|-------|-------------|
| `ErrGraphInvalid` | Graph structure validation failed |
| `ErrNodeInMultipleGroups` | A node was added to more than one group |

### Runtime Errors

| Error | Description |
|-------|-------------|
| `ErrMachineNotRunning` | Operation attempted on a completed or cancelled machine |
| `ErrMachineBusy` | Another operation is in-flight on this machine (concurrent external call) |
| `ErrNoTransition` | No transition from current node to specified target |
| `ErrSelfActionNotFound` | Self-action with specified name not found on current node |
| `ErrCancelPending` | `TransitTo` detected a pending cancel and finalized cancellation |
| `ErrNodeNotFound` | `ForceState` target node does not exist in the graph |

### Post-Commit Sentinel Errors

| Error | Description |
|-------|-------------|
| `ErrOnEnterFailed` | OnEnter hook failed after state was committed |
| `ErrOnMachineExitFailed` | OnMachineExit hook failed after machine marked terminal |
| `ErrStoreFailure` | Persistence callback failed after state committed |

### Build-time Errors (additional)

| Error | Description |
|-------|-------------|
| `ErrSelfActionConflict` | Group and node define a self-action with the same name |

### Manager Errors

| Error | Description |
|-------|-------------|
| `ErrMachineExists` | `Create` called with an already-existing key |
| `ErrMachineNotFound` | `Cancel` or `ForceState` called with unknown key |

---

## Complete Example: Order Workflow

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
        log.Printf("[%s] Machine started", ctx.MachineID)
        return nil
    })
    b.OnMachineExit(func(ctx sm.Context[OrderMeta]) error {
        log.Printf("[%s] Machine ended, state=%d", ctx.MachineID, ctx.State)
        return nil
    })

    b.Node(sm.NodeStart, func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("pending", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] Order created", ctx.MachineID)
            return nil
        }))
    })

    b.Node("pending", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition("paid", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] Payment: order=%s, amount=%.2f", ctx.MachineID, ctx.Metadata.OrderID, ctx.Metadata.Amount)
            return nil
        }))
        n.Transition("cancelled", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] Order cancelled", ctx.MachineID)
            return nil
        }))
    })

    b.Group("fulfillment", func(g *sm.GroupBuilder[OrderMeta]) {
        g.OnEnter(func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] Entering fulfillment", ctx.MachineID)
            return nil
        })
        g.Self("audit", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
            log.Printf("[%s] Audit log", ctx.MachineID)
            return nil
        }))
        g.Node("paid", func(n *sm.NodeBuilder[OrderMeta]) {
            n.Transition("shipped", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
                log.Printf("[%s] Shipment dispatched", ctx.MachineID)
                return nil
            }))
        })
        g.Node("shipped", func(n *sm.NodeBuilder[OrderMeta]) {
            n.Transition(sm.NodeEnd, sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
                log.Printf("[%s] Delivery confirmed", ctx.MachineID)
                return nil
            }))
        })
    })

    b.Node("cancelled", func(n *sm.NodeBuilder[OrderMeta]) {
        n.Transition(sm.NodeEnd) // no handler — event mode
    })

    graph, _ := b.Build()
    mgr := sm.NewManager(graph)

    // Happy path
    m, _ := mgr.Create(ctx, "order-001", sm.WithMetadata(OrderMeta{OrderID: "ORD-001", Amount: 99.90}))
    m.TransitTo(ctx, "pending", nil)
    m.TransitTo(ctx, "paid", nil)
    m.TransitTo(ctx, "shipped", nil, "audit") // run named self-action before shipping
    m.TransitTo(ctx, sm.NodeEnd, nil)
    log.Printf("order-001 completed=%v", m.IsCompleted())

    // Force cancel
    m2, _ := mgr.Create(ctx, "order-002")
    m2.Cancel(ctx, true)

    // Graceful cancel
    m3, _ := mgr.Create(ctx, "order-003")
    m3.TransitTo(ctx, "pending", nil)
    m3.Cancel(ctx, false)
    err := m3.TransitTo(ctx, "paid", nil) // triggers cancellation
    log.Printf("order-003 cancel: %v", err) // ErrCancelPending
}
```

---

## Architecture

```
┌────────────────────────────────────────────────────────┐
│                      Manager[T]                        │
│  ┌──────────────┐  ┌──────────────┐  ┌──────────────┐ │
│  │ Machine[T] #1 │  │ Machine[T] #2 │  │ Machine[T] #N │ │
│  │  key="ord-1"  │  │  key="ord-2"  │  │  key="ord-N"  │ │
│  └──────┬───────┘  └──────┬───────┘  └──────┬───────┘ │
│         └──────────────────┼──────────────────┘         │
│                     ┌──────┴──────┐                     │
│                     │  Graph[T]   │ (shared, immutable) │
│                     └─────────────┘                     │
│         ┌──────────────────────────────────┐            │
│         │      Store[T] (optional)         │            │
│         │  Save / Load / Delete / ListAll  │            │
│         │  (all accept context.Context)    │            │
│         └──────────────────────────────────┘            │
└────────────────────────────────────────────────────────┘
```

---

## Design Decisions

| Decision | Rationale |
|----------|-----------|
| Full generics (`[T any]`) | Compile-time type safety. Zero type assertions on Metadata. |
| System-defined `NodeStart`/`NodeEnd` | Eliminates configuration errors. Consistent entry/exit. |
| `context.Context` on all runtime methods | Aligns with Go conventions. Supports cancellation, deadlines, and values. |
| Flat single-package | No circular dependencies, simple import path. |
| Gin-style closures | Ergonomic builder API. Scoped node/group configuration. |
| Build-time BFS validation | Catches orphan nodes and dead ends before any machine is created. |
| Pre/post-commit split | Clear contract: pre-commit safe to retry, post-commit may need compensation. |
| Split-Phase Locking | `mu` only held for field reads/writes; `busy` + context-based ownership serializes execution trees. Structurally eliminates cross-machine deadlocks. |
| Deep-copy public `Graph.Node()` | External callers cannot mutate the shared graph. |
| Manager auto-cleanup on terminal | Terminal machines removed from map and deleted from store. |

---

## API Reference

### Constants

| Constant | Value | Description |
|----------|-------|-------------|
| `NodeStart` | `"__start__"` | System-defined start node |
| `NodeEnd` | `"__end__"` | System-defined end node |

### Types

| Type | Description |
|------|-------------|
| `NodeID` | `string` — unique node identifier |
| `ActionKind` | _Removed_ — `Transition` and `SelfAction` are structurally separated |
| `MachineState` | `int` — `MachineRunning`, `MachineCompleted`, `MachineCancelled` |
| `Context[T]` | Execution context; embeds `context.Context`, typed `Metadata T`, per-call `Event any` |
| `ActionHandler[T]` | Interface: `Execute(Context[T]) error` |
| `ActionHandlerFunc[T]` | `func(Context[T]) error` — adapts a function to `ActionHandler[T]` |
| `Hook[T]` | `func(Context[T]) error` — lifecycle callback |
| `TransitionDef[T]` | Transition definition: `Target NodeID`, optional `Handlers []ActionHandler[T]` |
| `Snapshot[T]` | JSON-serializable machine state for persistence |

### Builder

| Method | Description |
|--------|-------------|
| `NewBuilder[T]()` | Create a new graph builder |
| `b.Node(id, configure)` | Add a node |
| `b.Group(name, configure)` | Add a node group |
| `b.OnMachineEnter(hook)` | Set machine-level entry hook |
| `b.OnMachineExit(hook)` | Set machine-level exit hook |
| `b.Build()` | Validate and build immutable `*Graph[T]` |

### Machine

| Method | Description |
|--------|-------------|
| `New[T](id, graph, opts...)` | Create a machine at `NodeStart` |
| `FromSnapshot[T](graph, snap)` | Restore a machine from snapshot |
| `m.TransitTo(ctx, target, event, selfActions...)` | Drive transition |
| `m.RunSelf(ctx, name, event)` | Execute a named self-action |
| `m.Cancel(ctx, force)` | Cancel the machine |
| `m.ForceState(ctx, node)` | Jump to any node (returns `ErrMachineBusy` if busy) |
| `m.BuildContext(ctx, event)` | Build execution context |
| `m.SetOnPersist(fn)` | Set persistence callback |

### Manager

| Method | Description |
|--------|-------------|
| `NewManager[T](graph, opts...)` | Create a manager |
| `WithStore[T](store)` | Manager option: enable persistence |
| `mgr.Create(ctx, key, opts...)` | Create and register a new machine |
| `mgr.Get(key)` | Retrieve a machine by key |
| `mgr.Range(fn)` | Iterate over a snapshot of current machines; callback may stop early by returning `false` |
| `mgr.Cancel(ctx, key, force)` | Cancel a machine by key |
| `mgr.ForceState(ctx, key, node)` | Force a machine to a specific state |
| `mgr.Recover(ctx)` | Restore all incomplete machines from store |

---

## License

Apache License 2.0
