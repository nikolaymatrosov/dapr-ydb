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
