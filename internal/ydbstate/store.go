// Package ydbstate implements a Dapr pluggable state store backed by YDB
// (Yandex Database). It satisfies github.com/dapr/components-contrib/state.Store.
//
// The component loads in Dapr, parses and validates its manifest configuration,
// opens a YDB connection, and ensures the state table exists. It implements real
// Get/Set/Delete against the documented KV schema with optimistic-concurrency
// (ETag) semantics. Per constitution Principle I, Features() advertises only
// capabilities that have been conformance-verified.
package ydbstate

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/dapr/components-contrib/state"
	ydb "github.com/ydb-platform/ydb-go-sdk/v3"

	"github.com/nikolaymatrosov/dapr-ydb/internal/ydbconfig"
)

// closeTimeout bounds driver shutdown so a wedged connection cannot hang
// component teardown (the SDK calls Close during graceful shutdown).
const closeTimeout = 5 * time.Second

// YDBStore is the pluggable Dapr state store backed by YDB.
type YDBStore struct {
	logger *slog.Logger
	md     storeMetadata
	driver *ydb.Driver
}

// Compile-time assertion that YDBStore satisfies the Dapr state.Store contract.
var _ state.Store = (*YDBStore)(nil)

// New constructs a YDBStore. Bulk operations are implemented natively (see
// bulk.go) rather than via an embedded DefaultBulkStore: BulkGet is a single
// `key IN $keys` read, while BulkSet/BulkDelete keep the Dapr bulk contract's
// per-key partial-success semantics (a mixed-eTag batch commits the matches and
// rejects the mismatches — atomic multi-key writes are Multi, not bulk).
func New() *YDBStore {
	return &YDBStore{
		logger: slog.New(slog.NewTextHandler(os.Stderr, nil)).With("component", "state.ydb"),
	}
}

// Init parses and validates the manifest metadata, then opens the YDB connection.
// It returns a field-named error on bad configuration and never panics
// (constitution Principle V). The host sidecar is unaffected by a failed Init.
func (s *YDBStore) Init(ctx context.Context, meta state.Metadata) error {
	m, err := parseAndValidateMetadata(meta)
	if err != nil {
		return err
	}
	s.md = m

	driver, err := ydbconfig.Open(ctx, m.Config)
	if err != nil {
		return err
	}
	s.driver = driver

	if err := s.ensureTable(ctx); err != nil {
		// Release the just-opened driver so a failed Init leaves no resources.
		_ = s.driver.Close(ctx)
		s.driver = nil
		return err
	}

	s.logger.Info("YDB state store initialized", "database", driver.Name(), "table", m.TableName)
	return nil
}

// Features advertises the capabilities this component implements, all verified by
// the Dapr conformance suite before being listed here (constitution Principles
// I & II): ETag optimistic concurrency, TTL (ttlInSeconds -> native YDB row
// expiry with read-time filtering), and transactional Multi (a mixed set/delete
// batch applied atomically in one serializable transaction). Query is not
// implemented and therefore never advertised.
func (s *YDBStore) Features() []state.Feature {
	return []state.Feature{state.FeatureETag, state.FeatureTTL, state.FeatureTransactional}
}

// GetComponentMetadata returns the component's metadata schema map (required by
// the contrib state.Store interface at this version). The scaffold exposes none.
func (s *YDBStore) GetComponentMetadata() map[string]string {
	return map[string]string{}
}

// Get returns the stored value and current etag for a key, or an empty response
// when the key is absent or logically expired.
func (s *YDBStore) Get(ctx context.Context, req *state.GetRequest) (*state.GetResponse, error) {
	return s.get(ctx, req)
}

// Set stores a value under a key (unconditional upsert, or optimistic compare-and-set
// when the request carries an etag).
func (s *YDBStore) Set(ctx context.Context, req *state.SetRequest) error {
	return s.set(ctx, req)
}

// Delete removes a key (idempotent, or optimistic compare-and-delete when the
// request carries an etag).
func (s *YDBStore) Delete(ctx context.Context, req *state.DeleteRequest) error {
	return s.del(ctx, req)
}

// Close releases the YDB driver so the component can be restarted cleanly
// (spec FR-013). It is safe to call when Init never opened a connection.
func (s *YDBStore) Close() error {
	if s.driver == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	return s.driver.Close(ctx)
}
