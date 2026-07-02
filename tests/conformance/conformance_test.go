//go:build conformance

// Package conformance wires the Dapr state conformance suite to the YDB store.
// It is gated behind the `conformance` build tag and run via `make conformance`,
// which brings up a local YDB instance first.
//
// The store implements Get/Set/Delete (incl. native bulk operations), optimistic-
// concurrency ETag, TTL, and transactional Multi. The basic CRUD scenarios always
// run; the "etag", "ttl", and "transaction" operations enable the scenarios that
// gate those advertised capabilities. As the query feature lands, add its
// operation key to `operations`.
package conformance

import (
	"context"
	"os"
	"testing"

	"github.com/dapr/components-contrib/metadata"
	"github.com/dapr/components-contrib/state"
	conf "github.com/dapr/components-contrib/tests/conformance/state"

	"github.com/nikolaymatrosov/dapr-ydb/internal/ydbstate"
)

func TestYDBStateConformance(t *testing.T) {
	connStr := os.Getenv("YDB_CONNECTION_STRING")
	if connStr == "" {
		connStr = "grpc://localhost:2136/local"
	}
	props := map[string]string{
		"connectionString": connStr,
		"authMethod":       "anonymous",
	}

	store := ydbstate.New()
	if err := store.Init(context.Background(), state.Metadata{Base: metadata.Base{Properties: props}}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	// Basic CRUD scenarios run unconditionally; "etag" enables the optimistic-
	// concurrency scenarios, "ttl" the expiry scenarios, and "transaction" the
	// atomic-batch (Multi) scenarios that gate advertising state.FeatureETag /
	// state.FeatureTTL / state.FeatureTransactional.
	operations := []string{"etag", "ttl", "transaction"}
	cfg, err := conf.NewTestConfig("ydb", operations, map[string]interface{}{})
	if err != nil {
		t.Fatalf("NewTestConfig: %v", err)
	}
	conf.ConformanceTests(t, props, store, cfg)
}
