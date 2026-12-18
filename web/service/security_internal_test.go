package service

import (
	"testing"
	"time"
)

// RFC 6238 test vector (SHA1, secret "12345678901234567890").
func TestTOTPVector(t *testing.T) {
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	cases := map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"}
	for ts, want := range cases {
		got, err := TOTPCodeAt(secret, time.Unix(ts, 0))
		if err != nil || got != want {
			t.Fatalf("t=%d got %s want %s err %v", ts, got, want, err)
		}
	}
	if _, ok := verifyTOTP(secret, "287 082", time.Unix(59+30, 0)); !ok {
		t.Fatal("previous step should be accepted")
	}
	if _, ok := verifyTOTP(secret, "287082", time.Unix(59+95, 0)); ok {
		t.Fatal("old code should be rejected")
	}
}
