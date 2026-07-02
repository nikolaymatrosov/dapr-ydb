package ydbstate

import (
	"context"
	"fmt"

	"github.com/dapr/components-contrib/state"
	"github.com/ydb-platform/ydb-go-sdk/v3/query"
)

// Compile-time assertion that YDBStore supports Dapr state transactions.
var _ state.TransactionalStore = (*YDBStore)(nil)

// Multi applies a mixed batch of set/delete operations atomically in one YDB
// serializable transaction. Per-operation ETags are checked inside the same
// transaction; the first failure aborts and rolls back the whole batch, and an
// etag failure surfaces as *state.ETagError so the runtime classifies it.
func (s *YDBStore) Multi(ctx context.Context, req *state.TransactionalStateRequest) error {
	if req == nil || len(req.Operations) == 0 {
		return nil
	}
	err := s.driver.Query().DoTx(ctx, func(ctx context.Context, tx query.TxActor) error {
		for _, op := range req.Operations {
			switch r := op.(type) {
			case state.SetRequest:
				if err := s.applySet(ctx, tx, &r); err != nil {
					return err
				}
			case *state.SetRequest:
				if err := s.applySet(ctx, tx, r); err != nil {
					return err
				}
			case state.DeleteRequest:
				if err := s.applyDelete(ctx, tx, &r); err != nil {
					return err
				}
			case *state.DeleteRequest:
				if err := s.applyDelete(ctx, tx, r); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unsupported transactional operation %T", op)
			}
		}
		return nil
	})
	return classifyTxError(err, fmt.Sprintf("transaction (%d operations)", len(req.Operations)))
}
