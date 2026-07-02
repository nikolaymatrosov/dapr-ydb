# dapr-ydb Hardening & Evolution Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Fix the six defects found in the 2026-07-02 repo review, then evolve the state store to TTL + transactions + native bulk, and add a release pipeline — each capability gated on the Dapr conformance/integration suites before it is advertised.

**Architecture:** The repo stays a single plugin binary (`cmd/daprd-ydb`) serving `state.ydb` (`internal/ydbstate`) and `bindings.ydb` (`internal/ydbbinding`) over one UDS socket, with shared connection/auth in `internal/ydbconfig`. Phases 2–4 extend `ydbstate` only; the constitution rule holds throughout: `Features()`/`Operations()`/`capabilities:` advertise a behavior only after the conformance or integration suite verifies it.

**Tech Stack:** Go 1.26, `dapr-sandbox/components-go-sdk v0.3.0`, `dapr/components-contrib v1.18.0`, `ydb-go-sdk/v3 v3.140.2` (native query service + `database/sql` layer), Docker (local YDB via `deploy/docker-compose.yml`), GitHub Actions.

---

## Review findings this plan fixes

| # | Finding | Where | Fixed by |
|---|---------|-------|----------|
| 1 | `UPSERT INTO t (key, value, etag)` leaves `expires_at` of an existing row untouched (YDB UPSERT semantics), so a later no-TTL overwrite would keep a stale expiry | `internal/ydbstate/queries.go:37` | Task 8 (TTL) |
| 2 | Positional params decode JSON numbers as `float64`: int64 values > 2^53 silently corrupt; `4.0` binds as `Int64` | `internal/ydbbinding/params.go:42-56` | Task 1 |
| 3 | `ttlInSeconds` on `Set` is silently ignored (persists forever) | `internal/ydbstate/operations.go:50` | Task 2 (guard), Task 8 (real TTL) |
| 4 | Unbounded `query` results are fully materialized in memory — one big `SELECT` can OOM the plugin and take the co-resident state store down | `internal/ydbbinding/result.go:23` | Task 5 |
| 5 | `tableName` is interpolated into backtick-quoted YQL without validation — a backtick in the manifest value escapes the quoting | `internal/ydbstate/metadata.go:31`, `queries.go` | Task 3 |
| 6 | The conformance suite (the authoritative gate for advertised capabilities) is only compile-checked in CI, never executed | `.github/workflows/ci.yml:33` | Task 7 |

Minor from the review: unbounded `Close()` (Task 6), `queryMode` ignored on `query` (Task 4).

## Verified API facts (checked against the module cache, do not re-derive)

- `stateutils.ParseTTL(map[string]string) (*int, error)` — `github.com/dapr/components-contrib/state/utils/ttl.go`; key `"ttlInSeconds"`; rejects non-integers and values `< -1`. Already imported in `operations.go` as `stateutils`.
- `state.FeatureTTL Feature = "TTL"`, `state.FeatureTransactional Feature = "TRANSACTIONAL"` — `state/feature.go`.
- `state.GetRespMetaKeyTTLExpireTime string = "ttlExpireTime"` — `state/responses.go`.
- `state.TransactionalStore` = `Multi(ctx, *state.TransactionalStateRequest) error`; `TransactionalStateRequest{Operations []TransactionalStateOperation, Metadata map[string]string}`; the runtime passes `state.SetRequest` / `state.DeleteRequest` **values** as operations.
- `state.BulkGetResponse{Key string, Data []byte, ETag *string, Metadata map[string]string, Error string, ContentType *string}`.
- Conformance operation keys (`tests/conformance/state/state.go`): `"etag"`, `"ttl"`, `"transaction"`, `"first-write"`, `"query"`. The `"ttl"` scenarios require: bad `ttlInSeconds` → `Set` errors; `FeatureTTL` advertised; a 2s TTL key becomes unreadable within ~3s. With `"transaction"` also enabled, `Get` on a TTL'd key must return RFC3339 `ttlExpireTime` metadata.
- `ydb.ParamsBuilder().Param("$x").BeginOptional().Timestamp(v).EndOptional()` takes `v *time.Time`, nil → NULL. `.BeginList().Add().Text(s)…EndList()` builds `List<Utf8>`.
- `query.Executor` (satisfied by both `driver.Query()` and `query.TxActor`) has `Exec`, `Query`, `QueryRow`, `QueryResultSet`. Result sets iterate via `rs.NextRow(ctx)` until `errors.Is(err, io.EOF)`.
- `database/sql` layer query modes: `ydb.DataQueryMode`, `ydb.ScanQueryMode`, `ydb.SchemeQueryMode`, `ydb.ScriptingQueryMode`, applied with `ydb.WithQueryMode(ctx, mode)`.

## Conventions (apply to every task)

- Verification commands: `make test` (unit, no YDB), `make lint`, `make binding-integration` and `go test -tags=integration ./internal/ydbstate/...` (need `make ydb-up`), `make conformance` (needs YDB).
- Error style: field-named, `ydbstate:`/`ydbbinding:` prefixes, never panic on the request path.
- Comments explain *why* (constraints, contract references), not *what*.
- Keep `metadata.yaml` / `bindings.metadata.yaml` / README in sync with behavior in the same commit (constitution Principle V).
- Commit per task, Conventional Commits, **no Co-Authored-By trailer**.

---

# Phase 1 — Hardening (Tasks 1–7)

Each task is independently landable. No behavior redesign.

### Task 1: Preserve int64 precision in positional binding params

**Files:**
- Modify: `internal/ydbbinding/params.go` (replace `positionalParams`, drop the now-unused `math` import)
- Test: `internal/ydbbinding/params_test.go`
- Modify: `README.md` (parameter-inference wording, ~line 102)

- [ ] **Step 1: Write the failing tests** — append to `internal/ydbbinding/params_test.go`:

```go
// Large int64 values beyond float64's 2^53 mantissa must survive decoding intact.
func TestBuildParams_PositionalLargeInt64(t *testing.T) {
	args, err := buildParams(`[9007199254740993]`) // 2^53 + 1
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if v, ok := args[0].(int64); !ok || v != 9007199254740993 {
		t.Errorf("args[0] = %T(%v); want int64(9007199254740993)", args[0], args[0])
	}
}

// Inference is by JSON literal, not value: a decimal or exponent literal is
// Double even when its value is integral, so `4.0` no longer becomes Int64.
func TestBuildParams_PositionalDecimalLiteralIsDouble(t *testing.T) {
	args, err := buildParams(`[4.0, 1e3]`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if v, ok := args[0].(float64); !ok || v != 4.0 {
		t.Errorf("args[0] = %T(%v); want float64(4)", args[0], args[0])
	}
	if v, ok := args[1].(float64); !ok || v != 1000.0 {
		t.Errorf("args[1] = %T(%v); want float64(1000)", args[1], args[1])
	}
}

// An integer literal that overflows Int64 errors instead of silently losing
// precision; the message points at the named+typed escape hatch.
func TestBuildParams_PositionalInt64OverflowErrors(t *testing.T) {
	_, err := buildParams(`[18446744073709551615]`) // uint64 max
	if err == nil {
		t.Fatal("expected error for integer overflowing Int64")
	}
	if !strings.Contains(err.Error(), "Uint64") {
		t.Errorf("error %q should point at the named+typed Uint64 escape hatch", err)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/ydbbinding/ -run TestBuildParams_Positional -v`
Expected: `TestBuildParams_PositionalLargeInt64` FAILS (got `int64(9007199254740992)` — precision already lost in float64); `PositionalDecimalLiteralIsDouble` FAILS on `4.0` (comes back `int64`); `PositionalInt64OverflowErrors` FAILS (no error returned).

- [ ] **Step 3: Replace `positionalParams` in `internal/ydbbinding/params.go`** (and remove `"math"` from the imports — it becomes unused):

```go
// positionalParams decodes a JSON array into positional arguments. Types are
// inferred from the JSON literal (FR-006a): an integer literal becomes Int64, a
// decimal/exponent literal Double, a string Utf8, a bool Bool, null a NULL.
// Numbers are decoded via json.Number so int64 values beyond float64's 2^53
// mantissa are preserved exactly; an integer literal that overflows Int64 is
// rejected (use a named+typed parameter, e.g. Uint64, instead).
func positionalParams(raw string) ([]any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var vals []any
	if err := dec.Decode(&vals); err != nil {
		return nil, fmt.Errorf("ydbbinding: parse positional %q: %w", metaParams, err)
	}
	args := make([]any, len(vals))
	for i, v := range vals {
		n, ok := v.(json.Number)
		if !ok {
			args[i] = v
			continue
		}
		if !strings.ContainsAny(n.String(), ".eE") { // integer literal
			i64, err := n.Int64()
			if err != nil {
				return nil, fmt.Errorf("ydbbinding: positional parameter %d: integer %s does not fit Int64 (use a named+typed parameter, e.g. Uint64): %w", i, n.String(), err)
			}
			args[i] = i64
			continue
		}
		f, err := n.Float64()
		if err != nil {
			return nil, fmt.Errorf("ydbbinding: positional parameter %d: invalid number %s: %w", i, n.String(), err)
		}
		args[i] = f
	}
	return args, nil
}
```

- [ ] **Step 4: Run the package tests**

Run: `go test ./internal/ydbbinding/ -v`
Expected: PASS, including the pre-existing `TestBuildParams_PositionalInference` (`42`→int64, `3.14`→float64 are unchanged by the new rule).

- [ ] **Step 5: Update README.md** — in the "Parameters" bullet (~line 102), replace

> types are inferred (integral number → `Int64`, fractional → `Double`, string → `Utf8`, bool → `Bool`)

with

> types are inferred from the JSON literal (integer literal → `Int64`, full 64-bit range preserved and overflow rejected; decimal/exponent literal → `Double`; string → `Utf8`; bool → `Bool`)

- [ ] **Step 6: Lint and commit**

```bash
make lint && make test
git add internal/ydbbinding/params.go internal/ydbbinding/params_test.go README.md
git commit -m "fix(binding): preserve int64 precision in positional params"
```

### Task 2: Reject unsupported ttlInSeconds on Set (temporary guard)

Honesty guard for constitution Principle I: don't accept metadata we don't honor. Task 8 (TTL) **removes** this guard and its test — it is still worth landing so the store is never silently lossy in between.

**Files:**
- Modify: `internal/ydbstate/operations.go` (top of `set`)
- Test: `internal/ydbstate/operations_test.go` (append)

- [ ] **Step 1: Write the failing test** — append to `internal/ydbstate/operations_test.go` (ensure imports include `context`, `strings`, `testing`, and `"github.com/dapr/components-contrib/state"`):

```go
// Until TTL is implemented and advertised, a Set carrying ttlInSeconds must be
// rejected up front rather than silently persisting forever (Principle I).
// The guard fires before any database access, so no driver is needed.
func TestSet_RejectsUnsupportedTTL(t *testing.T) {
	s := New()
	err := s.Set(context.Background(), &state.SetRequest{
		Key:      "k",
		Value:    "v",
		Metadata: map[string]string{"ttlInSeconds": "60"},
	})
	if err == nil || !strings.Contains(err.Error(), "ttlInSeconds") {
		t.Fatalf("err = %v; want error naming ttlInSeconds", err)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/ydbstate/ -run TestSet_RejectsUnsupportedTTL -v`
Expected: FAIL — currently panics with a nil-pointer dereference (no driver) or returns a non-TTL error; either way, not the required field-named error.

- [ ] **Step 3: Add the guard as the FIRST statements of `set` in `internal/ydbstate/operations.go`:**

```go
	// TTL is not implemented yet — reject rather than silently persisting forever
	// (constitution Principle I). The TTL feature replaces this guard with real
	// expiry handling.
	if ttl, err := stateutils.ParseTTL(req.Metadata); err != nil {
		return fmt.Errorf("ydbstate: set %q: %w", req.Key, err)
	} else if ttl != nil {
		return fmt.Errorf("ydbstate: set %q: metadata 'ttlInSeconds' is not supported yet by this store", req.Key)
	}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/ydbstate/ -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/ydbstate/operations.go internal/ydbstate/operations_test.go
git commit -m "fix(state): reject unsupported ttlInSeconds instead of ignoring it"
```

### Task 3: Validate tableName as a safe YQL identifier

**Files:**
- Modify: `internal/ydbstate/metadata.go`
- Test: `internal/ydbstate/metadata_test.go` (append)

- [ ] **Step 1: Write the failing test** — append to `internal/ydbstate/metadata_test.go`:

```go
// queries.go interpolates tableName inside backtick-quoted YQL (identifiers are
// not bindable), so the manifest value must stay inert: metacharacters —
// especially backticks — are rejected at Init.
func TestParseMetadata_TableNameValidation(t *testing.T) {
	for _, bad := range []string{"t`; DROP TABLE x; --", "we`ird", "sp ace", "semi;colon", "-leading-dash"} {
		_, err := parseAndValidateMetadata(newMeta(map[string]string{
			"connectionString": "grpc://localhost:2136/local",
			"tableName":        bad,
		}))
		if err == nil {
			t.Errorf("tableName %q accepted; want rejection", bad)
			continue
		}
		if !strings.Contains(err.Error(), "tableName") {
			t.Errorf("error %q must name the field 'tableName'", err)
		}
	}
	for _, good := range []string{"dapr_state", "my-table.v2", "dir/subdir/state"} {
		if _, err := parseAndValidateMetadata(newMeta(map[string]string{
			"connectionString": "grpc://localhost:2136/local",
			"tableName":        good,
		})); err != nil {
			t.Errorf("tableName %q rejected: %v", good, err)
		}
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/ydbstate/ -run TestParseMetadata_TableNameValidation -v`
Expected: FAIL — every `bad` value is currently accepted.

- [ ] **Step 3: Add validation to `internal/ydbstate/metadata.go`** — add `"fmt"` and `"regexp"` to imports, then:

```go
// tableNamePattern accepts plain identifiers plus the path-like names YDB allows
// (directories via '/', dashes, dots). It exists to keep the manifest-supplied
// name inert inside the backtick-quoted YQL identifier that queries.go builds,
// so backticks and other metacharacters are rejected outright.
var tableNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)
```

and at the end of `parseAndValidateMetadata`, before `return m, nil`:

```go
	if !tableNamePattern.MatchString(m.TableName) {
		return storeMetadata{}, fmt.Errorf("invalid metadata field 'tableName': %q (allowed: letters, digits, '_', '.', '-', '/'; must not start with '-' or '/')", m.TableName)
	}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/ydbstate/ -v`
Expected: PASS (the default `dapr_state` and the conformance `dapr_conformance` both match the pattern).

- [ ] **Step 5: Commit**

```bash
git add internal/ydbstate/metadata.go internal/ydbstate/metadata_test.go
git commit -m "fix(state): validate tableName as a safe YQL identifier"
```

### Task 4: Honor queryMode on the query operation (data/scan/scripting)

`query` currently ignores `queryMode` silently; `scan` mode (server-side streaming, meant for large analytical reads) is only meaningful for `query`, `scheme` (DDL) only for `exec`.

**Files:**
- Modify: `internal/ydbbinding/binding.go` (`withQueryMode` signature + both call sites)
- Test (create): `internal/ydbbinding/binding_test.go`
- Test: `tests/integration/binding_test.go` (new subtest)
- Modify: `bindings.metadata.yaml` (~line 73), `README.md` (~line 98)

- [ ] **Step 1: Write the failing unit test** — create `internal/ydbbinding/binding_test.go`:

```go
package ydbbinding

import (
	"context"
	"testing"
)

// queryMode validity is per-operation: scan streams rows (query only), scheme is
// DDL (exec only), scripting works for both, and unknown modes are rejected
// before any database call.
func TestWithQueryMode_PerOperation(t *testing.T) {
	ctx := context.Background()
	if _, err := withQueryMode(ctx, queryOperation, "scan"); err != nil {
		t.Errorf("query+scan: unexpected error: %v", err)
	}
	if _, err := withQueryMode(ctx, execOperation, "scan"); err == nil {
		t.Error("exec+scan must be rejected")
	}
	if _, err := withQueryMode(ctx, execOperation, "scheme"); err != nil {
		t.Errorf("exec+scheme: unexpected error: %v", err)
	}
	if _, err := withQueryMode(ctx, queryOperation, "scheme"); err == nil {
		t.Error("query+scheme must be rejected")
	}
	for _, mode := range []string{"", "data"} {
		if got, err := withQueryMode(ctx, queryOperation, mode); err != nil || got != ctx {
			t.Errorf("default mode %q must return the context unchanged (got %v, err %v)", mode, got, err)
		}
	}
	if _, err := withQueryMode(ctx, queryOperation, "scripting"); err != nil {
		t.Errorf("query+scripting: unexpected error: %v", err)
	}
	if _, err := withQueryMode(ctx, queryOperation, "warp"); err == nil {
		t.Error("unknown mode must be rejected")
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/ydbbinding/ -run TestWithQueryMode -v`
Expected: FAIL to compile — `withQueryMode` takes `(ctx, mode)` today, not `(ctx, op, mode)`.

- [ ] **Step 3: Replace `withQueryMode` in `internal/ydbbinding/binding.go` and update both call sites:**

```go
// withQueryMode returns a context carrying the requested YDB query mode. An empty
// value keeps the default (data) mode. `query` additionally accepts scan (server-
// side streaming for large analytical reads); `exec` additionally accepts scheme
// (DDL). scripting is valid for both. Invalid combinations are rejected before
// any database call (FR-011).
func withQueryMode(ctx context.Context, op bindings.OperationKind, mode string) (context.Context, error) {
	switch strings.TrimSpace(mode) {
	case "", "data":
		return ctx, nil
	case "scan":
		if op != queryOperation {
			return nil, fmt.Errorf("ydbbinding: %s %q is only valid for the query operation", metaQueryMode, mode)
		}
		return ydb.WithQueryMode(ctx, ydb.ScanQueryMode), nil
	case "scheme":
		if op != execOperation {
			return nil, fmt.Errorf("ydbbinding: %s %q is only valid for the exec operation", metaQueryMode, mode)
		}
		return ydb.WithQueryMode(ctx, ydb.SchemeQueryMode), nil
	case "scripting":
		return ydb.WithQueryMode(ctx, ydb.ScriptingQueryMode), nil
	default:
		return nil, fmt.Errorf("ydbbinding: invalid %s %q (expected one of: data, scan, scheme, scripting)", metaQueryMode, mode)
	}
}
```

In `exec` (~line 157) change the call to:

```go
	execCtx, err := withQueryMode(ctx, execOperation, req.Metadata[metaQueryMode])
```

In `query`, after `buildParams` succeeds and before `b.db.QueryContext`, add mode handling and use the returned context:

```go
	queryCtx, err := withQueryMode(ctx, queryOperation, req.Metadata[metaQueryMode])
	if err != nil {
		return nil, err
	}

	start := time.Now()
	rows, err := b.db.QueryContext(queryCtx, stmt, args...)
```

- [ ] **Step 4: Run unit tests**

Run: `go test ./internal/ydbbinding/ -v`
Expected: PASS.

- [ ] **Step 5: Add the integration subtest** — in `tests/integration/binding_test.go`, inside `TestBinding_EndToEnd` after the `"query named typed"` subtest:

```go
	// scan mode streams large reads server-side; results must match data mode.
	t.Run("query scan mode", func(t *testing.T) {
		resp, err := invoke(t, b, "query", map[string]string{
			"sql":       fmt.Sprintf("SELECT id, name FROM %s WHERE id > ?", testTable),
			"params":    `[0]`,
			"queryMode": "scan",
		})
		if err != nil {
			t.Fatalf("scan query failed: %v", err)
		}
		if rows := decodeRows(t, resp.Data); len(rows) != 2 {
			t.Fatalf("scan query rows = %d; want 2", len(rows))
		}
	})
```

- [ ] **Step 6: Run the integration suite**

Run: `make binding-integration`
Expected: PASS (needs Docker; starts YDB via compose).

- [ ] **Step 7: Update the docs** — `bindings.metadata.yaml` trailing comment (line 73) becomes:

```yaml
#   queryMode (optional) — query: data (default) | scan | scripting;
#                          exec:  data (default) | scheme (DDL) | scripting.
```

README "Request metadata fields" line (~98) becomes:

> **Request metadata fields**: `sql` (required, the YQL statement), `params` (optional, see below), `queryMode` (optional — `query`: `data` (default) / `scan` / `scripting`; `exec`: `data` (default) / `scheme` / `scripting`).

- [ ] **Step 8: Commit**

```bash
make lint && make test
git add internal/ydbbinding/binding.go internal/ydbbinding/binding_test.go tests/integration/binding_test.go bindings.metadata.yaml README.md
git commit -m "feat(binding): honor queryMode on query (data/scan/scripting)"
```

### Task 5: Optional queryRowLimit guard for query results

Component-manifest field (not request metadata), parsed by the binding itself — mirrors how the state store owns `tableName`. Default `0` = unlimited (parity with the contrib postgres binding); when set, an over-limit result fails the request instead of exhausting plugin memory (protects the co-resident state store, FR-011).

**Files:**
- Modify: `internal/ydbbinding/binding.go` (struct field, Init parsing, `query` call site)
- Modify: `internal/ydbbinding/result.go` (`rowsToJSON` limit parameter)
- Test: `internal/ydbbinding/binding_test.go` (append), `tests/integration/binding_test.go`
- Modify: `bindings.metadata.yaml`, `README.md`

- [ ] **Step 1: Write the failing unit test** — append to `internal/ydbbinding/binding_test.go` (add imports `strings`, `"github.com/dapr/components-contrib/bindings"`, `"github.com/dapr/components-contrib/metadata"`):

```go
// queryRowLimit is validated before any connection is opened, so a bad value
// fails Init fast with a field-named error and no YDB is needed for this test.
func TestInit_InvalidQueryRowLimit(t *testing.T) {
	for _, bad := range []string{"not-a-number", "-1", "1.5"} {
		b := New()
		err := b.Init(context.Background(), bindings.Metadata{Base: metadata.Base{Properties: map[string]string{
			"connectionString": "grpc://localhost:2136/local",
			"queryRowLimit":    bad,
		}}})
		if err == nil || !strings.Contains(err.Error(), "queryRowLimit") {
			t.Errorf("queryRowLimit=%q: err = %v; want error naming queryRowLimit", bad, err)
		}
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/ydbbinding/ -run TestInit_InvalidQueryRowLimit -v`
Expected: FAIL — the field is currently unknown/ignored, so Init proceeds to dial YDB (error, but not one naming `queryRowLimit`).

- [ ] **Step 3: Implement.** In `internal/ydbbinding/binding.go`:

Add to the metadata-field constants:

```go
	// metaQueryRowLimit is a COMPONENT manifest field (not request metadata): the
	// maximum row count a query may return; 0 = unlimited.
	metaQueryRowLimit = "queryRowLimit"
```

Add `rowLimit int` to the `YDBBinding` struct. In `Init`, right after `b.cfg = cfg` and **before** `ydbconfig.Open` (fail fast, no connection):

```go
	b.rowLimit = 0
	if v := strings.TrimSpace(meta.Properties[metaQueryRowLimit]); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid metadata field 'queryRowLimit': %q (expected a non-negative integer; 0 = unlimited)", v)
		}
		b.rowLimit = n
	}
```

Add `"strconv"` to the imports. In `query`, pass the limit: `data, err := rowsToJSON(rows, b.rowLimit)`.

In `internal/ydbbinding/result.go`, change the signature and add the guard inside the row loop:

```go
func rowsToJSON(rows *sql.Rows, limit int) ([]byte, error) {
```

and as the first statement inside `for rows.Next() {`:

```go
		if limit > 0 && len(collected) >= limit {
			return nil, fmt.Errorf("result exceeds queryRowLimit=%d rows; narrow the query or raise the limit", limit)
		}
```

Update the `rowsToJSON` doc comment's first paragraph to mention: "When limit > 0, exceeding it aborts with an error rather than materializing an unbounded result in plugin memory."

- [ ] **Step 4: Run unit tests**

Run: `go test ./internal/ydbbinding/ -v`
Expected: PASS.

- [ ] **Step 5: Integration test.** In `tests/integration/binding_test.go`, first make the helper accept overrides — replace `newBinding` with:

```go
func newBinding(t *testing.T, extra ...map[string]string) *ydbbinding.YDBBinding {
	t.Helper()
	connStr := os.Getenv("YDB_CONNECTION_STRING")
	if connStr == "" {
		connStr = "grpc://localhost:2136/local"
	}
	props := map[string]string{
		"connectionString": connStr,
		"authMethod":       "anonymous",
	}
	for _, m := range extra {
		for k, v := range m {
			props[k] = v
		}
	}
	b := ydbbinding.New()
	if err := b.Init(context.Background(), bindings.Metadata{Base: metadata.Base{Properties: props}}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	return b
}
```

(existing `newBinding(t)` call sites keep working). Add `"strings"` to the imports and this subtest inside `TestBinding_EndToEnd`, after `"query scan mode"`:

```go
	// A configured row limit fails an over-limit query instead of OOMing the
	// plugin (which would take the co-resident state store down with it).
	t.Run("query row limit enforced", func(t *testing.T) {
		limited := newBinding(t, map[string]string{"queryRowLimit": "1"})
		defer func() { _ = limited.Close() }()
		if _, err := invoke(t, limited, "query", map[string]string{
			"sql": fmt.Sprintf("SELECT id FROM %s", testTable),
		}); err == nil || !strings.Contains(err.Error(), "queryRowLimit") {
			t.Fatalf("err = %v; want row-limit error (table has 2 rows, limit 1)", err)
		}
	})
```

Run: `make binding-integration` — Expected: PASS.

- [ ] **Step 6: Document.** Append to the `metadata:` list in `bindings.metadata.yaml`:

```yaml
  - name: queryRowLimit
    required: false
    description: "Maximum number of rows a query operation may return; 0 (default) means unlimited. Exceeding the limit fails the request instead of exhausting plugin memory."
    default: "0"
    example: "10000"
    type: number
```

README: add to the binding section, after the parameters block:

> Set `queryRowLimit` in the component manifest to bound `query` result sizes; an over-limit result fails the request (`0`, the default, means unlimited).

- [ ] **Step 7: Commit**

```bash
make lint && make test
git add internal/ydbbinding/binding.go internal/ydbbinding/binding_test.go internal/ydbbinding/result.go tests/integration/binding_test.go bindings.metadata.yaml README.md
git commit -m "feat(binding): optional queryRowLimit guard for query results"
```

### Task 6: Bound driver shutdown in Close

Both components call `driver.Close(context.Background())` — a wedged connection would hang component teardown forever.

**Files:**
- Modify: `internal/ydbstate/store.go` (`Close`, add `"time"` import)
- Modify: `internal/ydbbinding/binding.go` (`Close`)

No new test: the change is only observable with a wedged connection, which neither suite can simulate cheaply. Verification is the full existing matrix staying green (note: `TestIntegration_OperationsAfterCloseReturnError` relies on `Close` NOT nilling `s.driver` — do not "clean up" that).

- [ ] **Step 1: In `internal/ydbstate/store.go`** add near the top of the file:

```go
// closeTimeout bounds driver shutdown so a wedged connection cannot hang
// component teardown (the SDK calls Close during graceful shutdown).
const closeTimeout = 5 * time.Second
```

and change `Close` to:

```go
func (s *YDBStore) Close() error {
	if s.driver == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	return s.driver.Close(ctx)
}
```

- [ ] **Step 2: In `internal/ydbbinding/binding.go`** change `Close` to:

```go
// Close releases the database/sql handle and the underlying YDB driver, bounded
// so a wedged connection cannot hang teardown. It is safe to call when Init
// never opened a connection.
func (b *YDBBinding) Close() error {
	if b.db != nil {
		_ = b.db.Close()
		b.db = nil
	}
	if b.driver != nil {
		ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		err := b.driver.Close(ctx)
		b.driver = nil
		return err
	}
	return nil
}
```

and add the same `closeTimeout` constant to this package (near the operation-kind constants):

```go
// closeTimeout bounds driver shutdown so a wedged connection cannot hang
// component teardown.
const closeTimeout = 5 * time.Second
```

- [ ] **Step 3: Verify and commit**

```bash
make lint && make test
go test -tags=integration ./internal/ydbstate/... ./tests/integration/...   # needs make ydb-up
git add internal/ydbstate/store.go internal/ydbbinding/binding.go
git commit -m "fix: bound driver shutdown in Close with a timeout"
```

### Task 7: Actually run the conformance suite in CI

The conformance suite is "the authoritative gate for the advertised ETag capability" but CI only `go vet`s it. The integration job already has a live YDB.

**Files:**
- Modify: `.github/workflows/ci.yml`

- [ ] **Step 1: Add a step to the `integration` job**, after "Integration tests" and before "Stop YDB":

```yaml
      # The conformance suite is the authoritative gate for every capability
      # advertised in Features(); it must actually execute, not just compile.
      - name: State conformance suite
        run: go test -tags=conformance -v ./tests/conformance/...
```

Leave the compile-only `go vet -tags=conformance` step in the `unit` job — it gives fast feedback when the integration job is queued or Docker flakes.

- [ ] **Step 2: Verify locally** (same commands CI will run)

```bash
make conformance
```

Expected: PASS (all etag + basic CRUD scenarios).

- [ ] **Step 3: Commit**

```bash
git add .github/workflows/ci.yml
git commit -m "ci: execute the state conformance suite in the integration job"
```

---

# Phase 2 — State TTL (Task 8)

The schema was built for this: `expires_at Timestamp` + native `TTL = Interval("PT0S") ON expires_at` already exist (`queries.go:59`), and every read already filters `expiryFilter`. What's missing is the write path — and it must fix review finding #1: **YDB `UPSERT` leaves unlisted columns of an existing row untouched**, so `expires_at` must be written on EVERY set (NULL when no TTL), or a no-TTL overwrite would inherit a stale expiry and silently vanish later.

Conformance contract for the `"ttl"` operation key (verified in contrib v1.18.0): bad `ttlInSeconds` → `Set` errors; `FeatureTTL` must be advertised; a 2s-TTL key becomes unreadable within ~3s. `Get` on a TTL'd key should return `ttlExpireTime` (RFC3339) response metadata — required by the transaction-mode scenarios (Phase 3) and correct to do now.

### Task 8: Implement ttlInSeconds → expires_at, gated on conformance

**Files:**
- Create: `internal/ydbstate/ttl.go`
- Test (create): `internal/ydbstate/ttl_test.go`
- Modify: `internal/ydbstate/queries.go` (`upsertQuery`, `getQuery`, `expiryFilter` comment)
- Modify: `internal/ydbstate/operations.go` (`set`, `get`; remove Task 2 guard; add `"time"` import)
- Modify: `internal/ydbstate/operations_test.go` (remove `TestSet_RejectsUnsupportedTTL`)
- Modify: `internal/ydbstate/store.go` (`Features`)
- Modify: `internal/ydbstate/integration_test.go` (2 new tests, comment fix)
- Modify: `tests/conformance/conformance_test.go` (`operations`)
- Modify: `metadata.yaml` (capabilities), `README.md`

- [ ] **Step 1: Write the failing unit test** — create `internal/ydbstate/ttl_test.go`:

```go
package ydbstate

import (
	"testing"
	"time"
)

func TestExpiryFromRequest(t *testing.T) {
	now := func() time.Time { return time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC) }

	if exp, err := expiryFromRequest(nil, now); err != nil || exp != nil {
		t.Errorf("no metadata: exp=%v err=%v; want nil, nil", exp, err)
	}
	// -1 is the Dapr contract value for "explicitly no expiry"; 0 is treated the same.
	for _, v := range []string{"-1", "0"} {
		if exp, err := expiryFromRequest(map[string]string{"ttlInSeconds": v}, now); err != nil || exp != nil {
			t.Errorf("ttlInSeconds=%s: exp=%v err=%v; want nil, nil", v, exp, err)
		}
	}
	exp, err := expiryFromRequest(map[string]string{"ttlInSeconds": "60"}, now)
	if err != nil || exp == nil || !exp.Equal(now().Add(60*time.Second)) {
		t.Errorf("60s: exp=%v err=%v; want %v", exp, err, now().Add(60*time.Second))
	}
	// The conformance suite requires Set to reject malformed TTLs.
	for _, bad := range []string{"banana", "1.5", "-2"} {
		if _, err := expiryFromRequest(map[string]string{"ttlInSeconds": bad}, now); err == nil {
			t.Errorf("ttlInSeconds=%q: want error", bad)
		}
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/ydbstate/ -run TestExpiryFromRequest -v`
Expected: FAIL to compile — `expiryFromRequest` undefined.

- [ ] **Step 3: Create `internal/ydbstate/ttl.go`:**

```go
package ydbstate

import (
	"time"

	stateutils "github.com/dapr/components-contrib/state/utils"
)

// expiryFromRequest maps Dapr's ttlInSeconds request metadata to an absolute
// expiry instant: nil means persist indefinitely (absent metadata, or the
// contract values -1/0 for "no expiry"), otherwise now+TTL. A malformed or
// out-of-range value is an error naming the field — the conformance suite
// requires Set to reject bad TTLs. now is injected for testability.
func expiryFromRequest(md map[string]string, now func() time.Time) (*time.Time, error) {
	ttl, err := stateutils.ParseTTL(md)
	if err != nil {
		return nil, err
	}
	if ttl == nil || *ttl <= 0 {
		return nil, nil
	}
	t := now().UTC().Add(time.Duration(*ttl) * time.Second)
	return &t, nil
}
```

Run: `go test ./internal/ydbstate/ -run TestExpiryFromRequest -v` — Expected: PASS.

- [ ] **Step 4: Update the queries** in `internal/ydbstate/queries.go`:

```go
// getQuery selects the value, etag, and expiry for a key, skipping logically-
// expired rows. expires_at is returned so Get can surface the ttlExpireTime
// response metadata (Dapr TTL contract).
func getQuery(table string) string {
	return fmt.Sprintf(
		"DECLARE $key AS Utf8;\n"+
			"SELECT value, etag, expires_at FROM `%s` WHERE key = $key AND %s;",
		table, expiryFilter,
	)
}
```

```go
// upsertQuery creates or overwrites a row with a fresh value, etag, and expiry.
// expires_at is ALWAYS written: YDB UPSERT leaves unlisted columns of an existing
// row untouched, so omitting it would let a previous TTL survive an overwrite —
// a Set without TTL must persist the value indefinitely (NULL expiry).
func upsertQuery(table string) string {
	return fmt.Sprintf(
		"DECLARE $key AS Utf8;\n"+
			"DECLARE $value AS String;\n"+
			"DECLARE $etag AS Utf8;\n"+
			"DECLARE $expires_at AS Optional<Timestamp>;\n"+
			"UPSERT INTO `%s` (key, value, etag, expires_at) VALUES ($key, $value, $etag, $expires_at);",
		table,
	)
}
```

Also update the `expiryFilter` comment (line 13): replace "Rows this feature writes always have a NULL expires_at, but the filter is correct and future-proof." with "Set writes expires_at (NULL when no TTL); the filter hides expired rows in the window before the native TTL purge reclaims them."

- [ ] **Step 5: Update `internal/ydbstate/operations.go`** — add `"time"` to imports; **delete the Task 2 guard** from `set`; compute and bind the expiry:

```go
// set performs an unconditional upsert when no etag is supplied, or an optimistic
// compare-and-set when one is. Every successful write assigns a fresh opaque etag
// and an absolute expiry derived from ttlInSeconds (NULL = persist indefinitely).
func (s *YDBStore) set(ctx context.Context, req *state.SetRequest) error {
	value, err := marshalValue(req.Value)
	if err != nil {
		return fmt.Errorf("ydbstate: set %q: marshal value: %w", req.Key, err)
	}
	expiresAt, err := expiryFromRequest(req.Metadata, time.Now)
	if err != nil {
		return fmt.Errorf("ydbstate: set %q: %w", req.Key, err)
	}

	writeParams := ydb.ParamsBuilder().
		Param("$key").Text(req.Key).
		Param("$value").Bytes(value).
		Param("$etag").Text(newETag()).
		Param("$expires_at").BeginOptional().Timestamp(expiresAt).EndOptional().
		Build()
	write := func(ctx context.Context, e query.Executor) error {
		return e.Exec(ctx, upsertQuery(s.md.TableName), query.WithParameters(writeParams))
	}

	if !req.HasETag() {
		if err := write(ctx, s.driver.Query()); err != nil {
			return fmt.Errorf("ydbstate: set %q: %w", req.Key, err)
		}
		return nil
	}
	return s.compareAndWrite(ctx, req.Key, *req.ETag, write)
}
```

And `get` — scan the third column and surface the expiry metadata:

```go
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
```

Delete `TestSet_RejectsUnsupportedTTL` from `operations_test.go` (bad-TTL rejection is now covered by `TestExpiryFromRequest` and the conformance "set ttl with bad value" scenario).

- [ ] **Step 6: Advertise the feature** in `internal/ydbstate/store.go`:

```go
// Features advertises the capabilities this component implements, all verified by
// the Dapr conformance suite before being listed here (constitution Principles
// I & II): ETag optimistic concurrency and TTL (ttlInSeconds -> native YDB row
// expiry with read-time filtering). Transactions and query are not implemented
// and therefore never advertised.
func (s *YDBStore) Features() []state.Feature {
	return []state.Feature{state.FeatureETag, state.FeatureTTL}
}
```

- [ ] **Step 7: Enable the conformance scenarios** in `tests/conformance/conformance_test.go`:

```go
	// Basic CRUD scenarios run unconditionally; "etag" enables the optimistic-
	// concurrency scenarios and "ttl" the expiry scenarios that gate advertising
	// state.FeatureETag / state.FeatureTTL.
	operations := []string{"etag", "ttl"}
```

- [ ] **Step 8: Sync `metadata.yaml`** — capabilities become:

```yaml
# Advertised capabilities — MUST match YDBStore.Features() (constitution Principles I & II).
# 'crud' = Get/Set/Delete; 'etag' = optimistic concurrency; 'ttl' = ttlInSeconds
# expiry (all conformance-verified).
# transactional / query / actorStateStore are not yet implemented and intentionally absent.
capabilities:
  - crud
  - etag
  - ttl
```

- [ ] **Step 9: Integration regression tests** — append to `internal/ydbstate/integration_test.go`:

```go
func TestIntegration_TTLRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	key := uniqueKey(t, "ttl-rt")
	t.Cleanup(func() { _ = s.Delete(ctx, &state.DeleteRequest{Key: key}) })

	if err := s.Set(ctx, &state.SetRequest{Key: key, Value: []byte("v"),
		Metadata: map[string]string{"ttlInSeconds": "1"}}); err != nil {
		t.Fatalf("Set with TTL: %v", err)
	}
	got, err := s.Get(ctx, &state.GetRequest{Key: key})
	if err != nil || string(got.Data) != "v" {
		t.Fatalf("Get before expiry: data=%q err=%v", got.Data, err)
	}
	if _, ok := got.Metadata[state.GetRespMetaKeyTTLExpireTime]; !ok {
		t.Errorf("Get metadata missing %s: %v", state.GetRespMetaKeyTTLExpireTime, got.Metadata)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, err = s.Get(ctx, &state.GetRequest{Key: key})
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if len(got.Data) == 0 {
			return // expired and filtered — success
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Error("key still readable 5s after a 1s TTL")
}

// Regression for the YDB UPSERT column trap: an overwrite WITHOUT a TTL must
// clear a previous expiry (UPSERT keeps unlisted columns, so the upsert query
// writes expires_at explicitly on every set).
func TestIntegration_SetWithoutTTLClearsPreviousExpiry(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	key := uniqueKey(t, "ttl-clear")
	t.Cleanup(func() { _ = s.Delete(ctx, &state.DeleteRequest{Key: key}) })

	if err := s.Set(ctx, &state.SetRequest{Key: key, Value: []byte("v1"),
		Metadata: map[string]string{"ttlInSeconds": "2"}}); err != nil {
		t.Fatalf("Set with TTL: %v", err)
	}
	if err := s.Set(ctx, &state.SetRequest{Key: key, Value: []byte("v2")}); err != nil {
		t.Fatalf("Set without TTL: %v", err)
	}
	got, err := s.Get(ctx, &state.GetRequest{Key: key})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if _, hasExp := got.Metadata[state.GetRespMetaKeyTTLExpireTime]; hasExp {
		t.Errorf("ttlExpireTime still present after no-TTL overwrite: %v", got.Metadata)
	}
	time.Sleep(2500 * time.Millisecond) // past the original TTL
	got, err = s.Get(ctx, &state.GetRequest{Key: key})
	if err != nil || string(got.Data) != "v2" {
		t.Errorf("value expired despite no-TTL overwrite: data=%q err=%v", got.Data, err)
	}
}
```

Also update the stale `seedWithExpiry` comment (line 205): replace "the public Set API never writes expiry — this feature only reads/filters it" with "inserts a row with an explicit expires_at directly, bypassing Set, so the read filter is exercised independently of the TTL write path".

- [ ] **Step 10: Run the full gate (the order matters — advertise only after green):**

```bash
make lint && make test
make ydb-up
go test -tags=integration -v ./internal/ydbstate/...
make conformance          # ttl + etag scenarios — the authoritative gate
```

Expected: all PASS. If any conformance ttl scenario fails, fix before committing — `Features()` must not land ahead of the gate.

- [ ] **Step 11: Update README.md** — status paragraph: change "TTL, transactions, and query are not yet implemented" to "transactions and query are not yet implemented"; capability list "currently **`ETag`** only" → "currently **`ETag`** and **`TTL`**". State-operations table `Set` row: append "A `ttlInSeconds` request metadata sets row expiry (native YDB TTL purge + read-time filtering); `-1`/absent persists indefinitely, and an overwrite without TTL clears any previous expiry. `Get` returns `ttlExpireTime` metadata for keys with a TTL."

- [ ] **Step 12: Commit**

```bash
git add internal/ydbstate/ tests/conformance/conformance_test.go metadata.yaml README.md
git commit -m "feat(state): TTL via ttlInSeconds -> native expires_at, conformance-gated"
```

---

# Phase 3 — Transactions (Task 9)

`state.TransactionalStore.Multi` in one YDB serializable transaction. This unlocks the Dapr transactional building block (and is the prerequisite for `actorStateStore`). Depends on Phase 2 (the conformance `"transaction"`+`"ttl"` combination asserts `ttlExpireTime` metadata).

### Task 9: Multi via one serializable transaction

**Files:**
- Create: `internal/ydbstate/transaction.go`
- Modify: `internal/ydbstate/operations.go` (refactor `set`/`del`/`compareAndWrite` into executor-parameterized helpers)
- Modify: `internal/ydbstate/store.go` (`Features`), `tests/conformance/conformance_test.go` (`operations`), `metadata.yaml`, `README.md`
- Test: `internal/ydbstate/integration_test.go`

- [ ] **Step 1: Refactor `internal/ydbstate/operations.go`.** Replace `set`, `del`, and `compareAndWrite` entirely with executor-parameterized helpers (the executor is either `s.driver.Query()` or an open transaction, so the same code serves standalone ops, CAS, and Multi):

```go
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

// classifyTxError surfaces ETag errors unwrapped so the runtime classifies them
// correctly (conformance asserts the concrete *state.ETagError type), and wraps
// anything else with the store prefix and operation context.
func classifyTxError(err error, opDesc string) error {
	if err == nil {
		return nil
	}
	var etagErr *state.ETagError
	if errors.As(err, &etagErr) {
		return etagErr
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
```

(`marshalValue` and `get` stay as-is; `compareAndWrite` is deleted.)

- [ ] **Step 2: Verify no regression before adding Multi**

```bash
make test && make ydb-up
go test -tags=integration -v ./internal/ydbstate/...
make conformance
```

Expected: all PASS — the refactor is behavior-preserving.

- [ ] **Step 3: Create `internal/ydbstate/transaction.go`:**

```go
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
```

- [ ] **Step 4: Integration tests** — append to `internal/ydbstate/integration_test.go`:

```go
func TestIntegration_MultiAppliesAtomically(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	k1, k2 := uniqueKey(t, "m1"), uniqueKey(t, "m2")
	t.Cleanup(func() {
		_ = s.Delete(ctx, &state.DeleteRequest{Key: k1})
		_ = s.Delete(ctx, &state.DeleteRequest{Key: k2})
	})

	if err := s.Set(ctx, &state.SetRequest{Key: k2, Value: []byte("old")}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := s.Multi(ctx, &state.TransactionalStateRequest{Operations: []state.TransactionalStateOperation{
		state.SetRequest{Key: k1, Value: []byte("new")},
		state.DeleteRequest{Key: k2},
	}})
	if err != nil {
		t.Fatalf("Multi: %v", err)
	}
	if got, _ := s.Get(ctx, &state.GetRequest{Key: k1}); string(got.Data) != "new" {
		t.Errorf("k1 = %q; want new", got.Data)
	}
	if got, _ := s.Get(ctx, &state.GetRequest{Key: k2}); len(got.Data) != 0 {
		t.Errorf("k2 = %q; want deleted", got.Data)
	}
}

func TestIntegration_MultiRollsBackOnETagMismatch(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	k1, k2 := uniqueKey(t, "rb1"), uniqueKey(t, "rb2")
	t.Cleanup(func() {
		_ = s.Delete(ctx, &state.DeleteRequest{Key: k1})
		_ = s.Delete(ctx, &state.DeleteRequest{Key: k2})
	})

	stale := "00000000-0000-0000-0000-000000000000"
	if err := s.Set(ctx, &state.SetRequest{Key: k2, Value: []byte("keep")}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := s.Multi(ctx, &state.TransactionalStateRequest{Operations: []state.TransactionalStateOperation{
		state.SetRequest{Key: k1, Value: []byte("half")},            // would succeed alone
		state.SetRequest{Key: k2, Value: []byte("x"), ETag: &stale}, // stale etag: fails
	}})
	var etagErr *state.ETagError
	if !errors.As(err, &etagErr) || etagErr.Kind() != state.ETagMismatch {
		t.Fatalf("Multi err = %v; want ETagMismatch", err)
	}
	if got, _ := s.Get(ctx, &state.GetRequest{Key: k1}); len(got.Data) != 0 {
		t.Errorf("k1 = %q; want absent (rolled back with the failed batch)", got.Data)
	}
	if got, _ := s.Get(ctx, &state.GetRequest{Key: k2}); string(got.Data) != "keep" {
		t.Errorf("k2 = %q; want untouched", got.Data)
	}
}
```

- [ ] **Step 5: Advertise + gate.** `store.go` `Features()` adds `state.FeatureTransactional` (update the doc comment: "transactions" moves from the not-implemented list to the verified list). `tests/conformance/conformance_test.go`: `operations := []string{"etag", "ttl", "transaction"}` (this also activates the transactional `ttlExpireTime` scenario — Phase 2's `Get` metadata satisfies it). `metadata.yaml` capabilities: add `- transactional` and prune the comment.

- [ ] **Step 6: Run the full gate**

```bash
make lint && make test
go test -tags=integration -v ./internal/ydbstate/...
make conformance
```

Expected: all PASS, including the new `transaction` scenario group.

- [ ] **Step 7: README** — status paragraph: "query is not yet implemented"; add a `Multi` row to the state-operations table: "All operations in the batch (set/delete, with optional per-operation ETags and TTLs) apply atomically in one YDB serializable transaction."

- [ ] **Step 8: Commit**

```bash
git add internal/ydbstate/ tests/conformance/conformance_test.go metadata.yaml README.md
git commit -m "feat(state): transactional Multi in one serializable transaction, conformance-gated"
```

---

# Phase 4 — Native bulk operations (Task 10)

Depends on Task 9's `applySet`/`applyDelete`/`classifyTxError`. Replaces the `DefaultBulkStore` per-key loop: `BulkSet`/`BulkDelete` run in ONE transaction (one commit, atomic — strictly stronger than the default), `BulkGet` in ONE statement via `key IN $keys`.

### Task 10: Native BulkGet/BulkSet/BulkDelete

**Files:**
- Create: `internal/ydbstate/bulk.go`
- Modify: `internal/ydbstate/store.go` (remove the `state.BulkStore` embed and `state.NewDefaultBulkStore(s)`)
- Modify: `internal/ydbstate/queries.go` (`bulkGetQuery`)
- Test: `internal/ydbstate/integration_test.go`

- [ ] **Step 1: Add the query** to `internal/ydbstate/queries.go`:

```go
// bulkGetQuery returns key, value, etag, and expiry for every live requested key
// in a single statement; absent and expired keys simply produce no row.
func bulkGetQuery(table string) string {
	return fmt.Sprintf(
		"DECLARE $keys AS List<Utf8>;\n"+
			"SELECT key, value, etag, expires_at FROM `%s` WHERE key IN $keys AND %s;",
		table, expiryFilter,
	)
}
```

- [ ] **Step 2: Create `internal/ydbstate/bulk.go`:**

```go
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

// BulkGet fetches all requested keys in one statement. Missing or expired keys
// come back with empty Data and no per-key error, matching the Dapr bulk
// contract (absence is not an error).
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

// BulkSet applies all writes inside one transaction: one commit instead of one
// per key, and the batch is atomic — strictly stronger than the default
// per-key loop the runtime otherwise falls back to.
func (s *YDBStore) BulkSet(ctx context.Context, reqs []state.SetRequest, _ state.BulkStoreOpts) error {
	if len(reqs) == 0 {
		return nil
	}
	err := s.driver.Query().DoTx(ctx, func(ctx context.Context, tx query.TxActor) error {
		for i := range reqs {
			if err := s.applySet(ctx, tx, &reqs[i]); err != nil {
				return err
			}
		}
		return nil
	})
	return classifyTxError(err, fmt.Sprintf("bulk set (%d keys)", len(reqs)))
}

// BulkDelete removes all keys inside one transaction (idempotent per key;
// per-key etags are honored and abort the whole batch on mismatch).
func (s *YDBStore) BulkDelete(ctx context.Context, reqs []state.DeleteRequest, _ state.BulkStoreOpts) error {
	if len(reqs) == 0 {
		return nil
	}
	err := s.driver.Query().DoTx(ctx, func(ctx context.Context, tx query.TxActor) error {
		for i := range reqs {
			if err := s.applyDelete(ctx, tx, &reqs[i]); err != nil {
				return err
			}
		}
		return nil
	})
	return classifyTxError(err, fmt.Sprintf("bulk delete (%d keys)", len(reqs)))
}
```

- [ ] **Step 3: Remove the default bulk store** from `internal/ydbstate/store.go`: delete the embedded `state.BulkStore` field (and its comment) from `YDBStore`, and the `s.BulkStore = state.NewDefaultBulkStore(s)` line in `New` (update `New`'s doc comment: bulk operations are now native).

- [ ] **Step 4: Integration test** — append to `internal/ydbstate/integration_test.go`:

```go
func TestIntegration_BulkRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	k1, k2, absent := uniqueKey(t, "b1"), uniqueKey(t, "b2"), uniqueKey(t, "b3")
	t.Cleanup(func() {
		_ = s.BulkDelete(ctx, []state.DeleteRequest{{Key: k1}, {Key: k2}}, state.BulkStoreOpts{})
	})

	if err := s.BulkSet(ctx, []state.SetRequest{
		{Key: k1, Value: []byte("v1")},
		{Key: k2, Value: []byte("v2"), Metadata: map[string]string{"ttlInSeconds": "300"}},
	}, state.BulkStoreOpts{}); err != nil {
		t.Fatalf("BulkSet: %v", err)
	}

	got, err := s.BulkGet(ctx, []state.GetRequest{{Key: k1}, {Key: absent}, {Key: k2}}, state.BulkGetOpts{})
	if err != nil {
		t.Fatalf("BulkGet: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("BulkGet returned %d responses; want 3 (request order preserved)", len(got))
	}
	if got[0].Key != k1 || string(got[0].Data) != "v1" || got[0].ETag == nil {
		t.Errorf("got[0] = %+v; want k1/v1 with etag", got[0])
	}
	if got[1].Key != absent || len(got[1].Data) != 0 || got[1].Error != "" {
		t.Errorf("got[1] = %+v; want empty non-error hit for the absent key", got[1])
	}
	if string(got[2].Data) != "v2" {
		t.Errorf("got[2].Data = %q; want v2", got[2].Data)
	}
	if _, ok := got[2].Metadata[state.GetRespMetaKeyTTLExpireTime]; !ok {
		t.Errorf("got[2] missing ttlExpireTime metadata: %v", got[2].Metadata)
	}

	if err := s.BulkDelete(ctx, []state.DeleteRequest{{Key: k1}, {Key: k2}, {Key: absent}}, state.BulkStoreOpts{}); err != nil {
		t.Fatalf("BulkDelete (incl. absent key) must be idempotent: %v", err)
	}
	got, _ = s.BulkGet(ctx, []state.GetRequest{{Key: k1}, {Key: k2}}, state.BulkGetOpts{})
	for _, r := range got {
		if len(r.Data) != 0 {
			t.Errorf("key %s survived BulkDelete: %q", r.Key, r.Data)
		}
	}
}
```

- [ ] **Step 5: Run the full gate** (bulk scenarios are part of the basic conformance CRUD group, so this is covered):

```bash
make lint && make test
go test -tags=integration -v ./internal/ydbstate/...
make conformance
```

Expected: all PASS.

- [ ] **Step 6: README** — bulk row in the operations table: "Native: `BulkGet` is one `IN`-statement; `BulkSet`/`BulkDelete` run atomically in one transaction."

- [ ] **Step 7: Commit**

```bash
git add internal/ydbstate/ README.md
git commit -m "feat(state): native bulk operations (single-statement get, transactional set/delete)"
```

---

# Phase 5 — Release pipeline (Task 11)

There's a Dockerfile but no way for anyone to run this without building it. Tag-triggered releases: multi-arch image to GHCR + binaries on the GitHub release.

### Task 11: Tag-triggered release workflow

**Files:**
- Create: `.github/workflows/release.yml`
- Modify: `README.md` (install/run section)

- [ ] **Step 1: Create `.github/workflows/release.yml`:**

```yaml
name: Release

on:
  push:
    tags: ['v*']

permissions:
  contents: write   # create the GitHub release
  packages: write   # push to GHCR

jobs:
  release:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4

      - uses: docker/setup-qemu-action@v3
      - uses: docker/setup-buildx-action@v3

      - uses: docker/login-action@v3
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}

      - uses: docker/metadata-action@v5
        id: meta
        with:
          images: ghcr.io/${{ github.repository }}
          tags: |
            type=semver,pattern={{version}}
            type=semver,pattern={{major}}.{{minor}}

      - uses: docker/build-push-action@v6
        with:
          context: .
          file: deploy/Dockerfile
          platforms: linux/amd64,linux/arm64
          push: true
          tags: ${{ steps.meta.outputs.tags }}
          labels: ${{ steps.meta.outputs.labels }}

      - uses: actions/setup-go@v5
        with:
          go-version: '1.26'

      - name: Build release binaries
        run: |
          mkdir -p dist
          for os in linux darwin; do
            for arch in amd64 arm64; do
              CGO_ENABLED=0 GOOS=$os GOARCH=$arch \
                go build -trimpath -ldflags='-s -w' \
                -o "dist/daprd-ydb_${os}_${arch}" ./cmd/daprd-ydb
            done
          done

      - uses: softprops/action-gh-release@v2
        with:
          files: dist/*
          generate_release_notes: true
```

- [ ] **Step 2: Verify what can be verified locally** — the workflow can't run locally, but its two build commands can:

```bash
docker build -f deploy/Dockerfile -t dapr-ydb-release-check .
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o /tmp/daprd-ydb-arm64 ./cmd/daprd-ydb
```

Expected: both succeed.

- [ ] **Step 3: README** — add under "Build":

> **Prebuilt:** every tagged release publishes `ghcr.io/nikolaymatrosov/dapr-ydb` (linux/amd64 + arm64) and standalone binaries on the [releases page](https://github.com/nikolaymatrosov/dapr-ydb/releases).

- [ ] **Step 4: Commit, then cut the first tag once CI is green**

```bash
git add .github/workflows/release.yml README.md
git commit -m "ci: tag-triggered release (GHCR multi-arch image + binaries)"
# after merge/green CI:
git tag v0.1.0 && git push origin v0.1.0
```

---

# Phase 6 — Roadmap seeds (not tasks; each needs its own speckit cycle)

These are deliberately NOT specified here — per the repo's convention each becomes `specs/00N-<slug>/` via `/speckit.specify` → `/speckit.plan` when picked up. Recorded so the direction survives:

1. **`pubsub.ydb` on YDB Topics** — the natural third component: the plugin binary already multiplexes component types on one socket (`dapr.Register` takes `WithPubSub` too), and YDB Topics is a real pub/sub substrate. Biggest lift, biggest payoff: a full YDB backend suite for Dapr.
2. **`actorStateStore`** — after Phase 3 the prerequisites (`etag` + `transactional`) are met; needs the Dapr actor key-format handling verified plus a soak, then the `actorStateStore: true` capability in `metadata.yaml`.
3. **`first-write` concurrency** — enable the conformance `"first-write"` operation key; requires honoring `Options.Concurrency = FirstWrite` on `Set` (insert-only semantics when no etag).
4. **Binding parameter-type coverage** — `typedValue` in `internal/ydbbinding/params.go` is a straightforward extension point: `Uuid`, `Interval`, `Decimal`, `Int8/16`, `Uint8/16`, `Date32/Datetime64/Timestamp64` (the SDK's params builder supports all of these; mirror the existing case style).
5. **State query API** (`state.Querier`, conformance `"query"` key) — map the Dapr query JSON to YQL over a secondary index; decide indexing strategy first.
6. **Upstreaming/visibility** — once TTL + transactions have soaked: propose to the [Dapr pluggable-components registry](https://docs.dapr.io/developing-applications/develop-components/pluggable-components/) / components-contrib for discoverability.
7. **`GetComponentMetadata`** — serve the real schema from `metadata.yaml`/`bindings.metadata.yaml` instead of an empty map (contrib has helpers for the metadata bundle).

---

## Dependency graph

```text
Task 1..7 (Phase 1)  — independent of each other, land in any order
Task 8  (TTL)        — removes Task 2's guard; wants Task 7 (CI gate) in place
Task 9  (Multi)      — depends on Task 8 (ttlExpireTime scenario, expiry params in applySet)
Task 10 (bulk)       — depends on Task 9 (applySet/applyDelete/classifyTxError)
Task 11 (release)    — independent; best after Task 7 so tags ship gated code
```
