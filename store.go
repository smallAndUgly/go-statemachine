package statemachine

import "context"

// Store is the persistence interface implemented by external storage backends.
// All methods receive context.Context for cancellation and timeout support.
type Store[T any] interface {
	Save(ctx context.Context, key string, snapshot Snapshot[T]) error
	Load(ctx context.Context, key string) (Snapshot[T], error)
	Delete(ctx context.Context, key string) error
	ListAll(ctx context.Context) (map[string]Snapshot[T], error)
}
