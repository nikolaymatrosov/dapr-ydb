package ydbstate

import (
	"testing"

	"github.com/dapr/components-contrib/state"
)

// Ensure the scaffold satisfies the Dapr state.Store contract at compile time
// (also asserted in store.go; restated here as a test-visible guarantee).
var _ state.Store = (*YDBStore)(nil)

func TestNew_ReturnsUsableStore(t *testing.T) {
	s := New()
	if s == nil {
		t.Fatal("New() returned nil")
	}
	// Bulk operations are implemented natively (bulk.go), not delegated to an
	// embedded DefaultBulkStore, so assert the store satisfies the bulk contract
	// directly rather than checking for a wired embed.
	if _, ok := any(s).(state.BulkStore); !ok {
		t.Fatal("New() store does not satisfy state.BulkStore")
	}
}

func TestFeatures_AdvertisesOnlyConformanceVerified(t *testing.T) {
	s := New()
	got := s.Features()
	// ETag, TTL, and Transactional are advertised only after passing the conformance
	// eTag/ttl/transaction scenarios; query remains unadvertised (constitution
	// Principles I & II).
	want := []state.Feature{state.FeatureETag, state.FeatureTTL, state.FeatureTransactional}
	if len(got) != len(want) {
		t.Fatalf("Features() = %v; want exactly %v", got, want)
	}
	for i, f := range want {
		if got[i] != f {
			t.Fatalf("Features() = %v; want exactly %v", got, want)
		}
	}
}

func TestClose_SafeWithoutInit(t *testing.T) {
	if err := New().Close(); err != nil {
		t.Errorf("Close() before Init = %v; want nil", err)
	}
}

func TestGetComponentMetadata_NonNil(t *testing.T) {
	if s := New(); s.GetComponentMetadata() == nil {
		t.Error("GetComponentMetadata() = nil; want non-nil map")
	}
}

// NOTE: connection/auth parsing and the authMethod → credential-option mapping
// (including the Yandex Cloud serviceAccountKey/metadata paths and useInternalCA)
// now live in internal/ydbconfig and are tested in ydbconfig/config_test.go.
