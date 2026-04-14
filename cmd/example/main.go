package main

import (
	"context"
	"log"

	sm "github.com/smallAndUgly/go-statemachine"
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
			log.Println("订单创建，进入 pending")
			return nil
		}))
	})

	b.Node("pending", func(n *sm.NodeBuilder[OrderMeta]) {
		n.Transition("paid", sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
			log.Printf("执行支付: order=%s", ctx.Metadata.OrderID)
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
		n.Transition(sm.NodeEnd, sm.ActionHandlerFunc[OrderMeta](func(ctx sm.Context[OrderMeta]) error {
			log.Println("取消流程归档")
			return nil
		}))
	})

	g, err := b.Build()
	if err != nil {
		log.Fatal(err)
	}

	mgr := sm.NewManager(g)

	m, err := mgr.Create(ctx, "order-001", sm.WithMetadata(OrderMeta{OrderID: "001", Amount: 99.9}))
	if err != nil {
		log.Fatal(err)
	}

	m.TransitTo(ctx, "pending", nil)
	m.TransitTo(ctx, "paid", nil)
	m.TransitTo(ctx, "shipped", nil)
	m.TransitTo(ctx, sm.NodeEnd, nil)
	log.Println("order-001 state:", m.State())
}
