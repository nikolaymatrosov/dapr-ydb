package ydbstate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/dapr/components-contrib/state"
	ydb "github.com/ydb-platform/ydb-go-sdk/v3"
	"github.com/ydb-platform/ydb-go-sdk/v3/query"
)

// Compile-time assertion that the native bulk implementation satisfies the
// contract previously fulfilled by the DefaultBulkStore embed.
var _ state.BulkStore = (*YDBStore)(nil)

// BulkGet fetches all requested keys in one statement (a single `key IN $keys`
// read) instead of N parallel single-key Gets. Missing or expired keys come back
// with empty Data and no per-key error, matching the Dapr bulk contract (absence
// is not an error), and results are returned in request order.
func (s *YDBStore) BulkGet(ctx context.Context, reqs []state.GetRequest, _ state.BulkGetOpts) ([]state.BulkGetResponse, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	list := ydb.ParamsBuilder().Param("$keys").BeginList()
	for i := range reqs {
		list = list.Add().Text(reqs[i].Key)
	}
	params := list.EndList().Build()

	rs, err := s.driver.Query().QueryResultSet(ctx, bulkGetQuery(s.md.TableName), query.WithParameters(params))
	if err != nil {
		return nil, fmt.Errorf("ydbstate: bulk get: %w", err)
	}
	defer func() { _ = rs.Close(ctx) }()

	found := make(map[string]state.BulkGetResponse, len(reqs))
	for {
		row, err := rs.NextRow(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("ydbstate: bulk get: %w", err)
		}
		var (
			key       string
			value     []byte
			etag      string
			expiresAt *time.Time
		)
		if err := row.Scan(&key, &value, &etag, &expiresAt); err != nil {
			return nil, fmt.Errorf("ydbstate: bulk get: scan: %w", err)
		}
		r := state.BulkGetResponse{Key: key, Data: value, ETag: &etag}
		if expiresAt != nil {
			r.Metadata = map[string]string{state.GetRespMetaKeyTTLExpireTime: expiresAt.UTC().Format(time.RFC3339)}
		}
		found[key] = r
	}

	// Preserve request order; report requested-but-absent keys as empty hits.
	out := make([]state.BulkGetResponse, 0, len(reqs))
	for i := range reqs {
		if hit, ok := found[reqs[i].Key]; ok {
			out = append(out, hit)
		} else {
			out = append(out, state.BulkGetResponse{Key: reqs[i].Key})
		}
	}
	return out, nil
}

// BulkSet applies each write per key with partial-success semantics, honoring
// BulkStoreOpts.Parallelism. This is deliberate, not a fallback: the Dapr bulk
// contract (asserted by the conformance eTag scenario) requires a mixed-eTag
// batch to be a PARTIAL success — the keys with a matching eTag commit while a
// mismatching key is rejected — surfacing a joined per-key state.BulkStoreError.
// An all-or-nothing multi-key write is a different operation, exposed via Multi
// (FeatureTransactional); making BulkSet atomic would violate the bulk contract.
// Each key reuses the single-key Set path, so per-key optimistic concurrency
// (eTag compare-and-set in its own serializable transaction) is preserved.
func (s *YDBStore) BulkSet(ctx context.Context, reqs []state.SetRequest, opts state.BulkStoreOpts) error {
	return state.DoBulkSetDelete(ctx, reqs, s.set, opts)
}

// BulkDelete removes each key per request with the same partial-success contract
// as BulkSet: idempotent without an eTag, compare-and-delete with one, and a
// per-key mismatch fails only that key (joined state.BulkStoreError) rather than
// aborting the whole batch.
func (s *YDBStore) BulkDelete(ctx context.Context, reqs []state.DeleteRequest, opts state.BulkStoreOpts) error {
	return state.DoBulkSetDelete(ctx, reqs, s.del, opts)
}
