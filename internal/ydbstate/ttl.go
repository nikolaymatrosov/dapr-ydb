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
