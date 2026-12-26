package ydbstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dapr/components-contrib/state"
	stateutils "github.com/dapr/components-contrib/state/utils"
	ydb "github.com/ydb-platform/ydb-go-sdk/v3"
	"github.com/ydb-platform/ydb-go-sdk/v3/query"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// marshalValue converts a Dapr value to the raw bytes persisted in the value
// column. A []byte is stored verbatim (never parsed); any other type is JSON-
// encoded, matching the Dapr state contract. The stored payload is opaque and is
// never interpreted on read (constitution Principle III).
func marshalValue(v any) ([]byte, error) {
	return stateutils.Marshal(v, json.Marshal)
}

// get returns the value and current etag for a key, or an empty response (no
// error) when the key is absent or logically expired (FR-003, FR-006, FR-009).
// For a key with a TTL it also surfaces the ttlExpireTime response metadata.
func (s *YDBStore) get(ctx context.Context, req *state.GetRequest) (*state.GetResponse, error) {
	params := ydb.ParamsBuilder().Param("$key").Text(req.Key).Build()

	row, err := s.driver.Query().QueryRow(ctx, getQuery(s.md.TableName),
		query.WithParameters(params))
	if errors.Is(err, query.ErrNoRows) {
		return &state.GetResponse{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ydbstate: get %q: %w", req.Key, err)
	}

	var (
		value     []byte
		etag      string
		expiresAt *time.Time
	)
	if err := row.Scan(&value, &etag, &expiresAt); err != nil {
		return nil, fmt.Errorf("ydbstate: get %q: scan: %w", req.Key, err)
	}
	resp := &state.GetResponse{Data: value, ETag: &etag}
	if expiresAt != nil {
		resp.Metadata = map[string]string{
			state.GetRespMetaKeyTTLExpireTime: expiresAt.UTC().Format(time.RFC3339),
		}
	}
	return resp, nil
}

// checkETag rejects with ETagMismatch when the key is absent, expired, or holds
// a different token — a malformed caller etag is a mismatch too, matching contrib
// Postgres v2 and the conformance suite (research D3/D4). It runs on the given
// executor so that inside a transaction the check and the write are atomic.
func (s *YDBStore) checkETag(ctx context.Context, e query.Executor, key, want string) error {
	params := ydb.ParamsBuilder().Param("$key").Text(key).Build()
	row, err := e.QueryRow(ctx, etagQuery(s.md.TableName), query.WithParameters(params))
	if errors.Is(err, query.ErrNoRows) {
		return state.NewETagError(state.ETagMismatch, nil)
	}
	if err != nil {
		return err
	}
	var current string
	if err := row.Scan(&current); err != nil {
		return err
	}
	if current != want {
		return state.NewETagError(state.ETagMismatch, nil)
	}
	return nil
}

// applySet performs one set against the given executor, including the etag
// comparison when the request carries one. Each (re)invocation generates a fresh
// etag, so DoTx retries stay correct.
func (s *YDBStore) applySet(ctx context.Context, e query.Executor, req *state.SetRequest) error {
	value, err := marshalValue(req.Value)
	if err != nil {
		return fmt.Errorf("set %q: marshal value: %w", req.Key, err)
	}
	expiresAt, err := expiryFromRequest(req.Metadata, time.Now)
	if err != nil {
		return fmt.Errorf("set %q: %w", req.Key, err)
	}
	if req.HasETag() {
		if err := s.checkETag(ctx, e, req.Key, *req.ETag); err != nil {
			return err
		}
	}
	params := ydb.ParamsBuilder().
		Param("$key").Text(req.Key).
		Param("$value").Bytes(value).
		Param("$etag").Text(newETag()).
		Param("$expires_at").BeginOptional().Timestamp(expiresAt).EndOptional().
		Build()
	if err := e.Exec(ctx, upsertQuery(s.md.TableName), query.WithParameters(params)); err != nil {
		return fmt.Errorf("set %q: %w", req.Key, err)
	}
	return nil
}

// applyDelete performs one delete against the given executor (idempotent without
// an etag, compare-and-delete with one).
func (s *YDBStore) applyDelete(ctx context.Context, e query.Executor, req *state.DeleteRequest) error {
	if req.HasETag() {
		if err := s.checkETag(ctx, e, req.Key, *req.ETag); err != nil {
			return err
		}
	}
	params := ydb.ParamsBuilder().Param("$key").Text(req.Key).Build()
	if err := e.Exec(ctx, deleteQuery(s.md.TableName), query.WithParameters(params)); err != nil {
		return fmt.Errorf("delete %q: %w", req.Key, err)
	}
	return nil
}

// etagMismatchError is a *state.ETagError that also carries the gRPC status daprd
// expects from a pluggable store. The components SDK returns store errors to gRPC
// as is, so without the status daprd sees codes.Unknown and answers HTTP 500
// instead of 409.
type etagMismatchError struct{ *state.ETagError }

func (e etagMismatchError) Unwrap() error { return e.ETagError }

// GRPCStatus is picked up by the gRPC server, also when the error is wrapped or joined.
func (e etagMismatchError) GRPCStatus() *status.Status {
	st := status.New(codes.FailedPrecondition, e.Error())
	detailed, err := st.WithDetails(&errdetails.BadRequest{
		FieldViolations: []*errdetails.BadRequest_FieldViolation{{
			Field:       "etag",
			Description: "the key does not exist or its etag has changed",
		}},
	})
	if err != nil {
		return st
	}
	return detailed
}

// classifyTxError surfaces ETag mismatches (the only ETag failure checkETag reports)
// so that both an in-process caller and daprd recognize them, and wraps anything
// else with the store prefix and operation context.
func classifyTxError(err error, opDesc string) error {
	if err == nil {
		return nil
	}
	var etagErr *state.ETagError
	if errors.As(err, &etagErr) {
		return etagMismatchError{etagErr}
	}
	return fmt.Errorf("ydbstate: %s: %w", opDesc, err)
}

func (s *YDBStore) set(ctx context.Context, req *state.SetRequest) error {
	if !req.HasETag() {
		if err := s.applySet(ctx, s.driver.Query(), req); err != nil {
			return fmt.Errorf("ydbstate: %w", err)
		}
		return nil
	}
	// CAS: the etag check and the write must see the same row version, so both
	// run in one serializable transaction (research D3/D4).
	err := s.driver.Query().DoTx(ctx, func(ctx context.Context, tx query.TxActor) error {
		return s.applySet(ctx, tx, req)
	})
	return classifyTxError(err, fmt.Sprintf("conditional write %q", req.Key))
}

func (s *YDBStore) del(ctx context.Context, req *state.DeleteRequest) error {
	if !req.HasETag() {
		if err := s.applyDelete(ctx, s.driver.Query(), req); err != nil {
			return fmt.Errorf("ydbstate: %w", err)
		}
		return nil
	}
	err := s.driver.Query().DoTx(ctx, func(ctx context.Context, tx query.TxActor) error {
		return s.applyDelete(ctx, tx, req)
	})
	return classifyTxError(err, fmt.Sprintf("conditional write %q", req.Key))
}
