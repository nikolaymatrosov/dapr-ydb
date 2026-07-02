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
