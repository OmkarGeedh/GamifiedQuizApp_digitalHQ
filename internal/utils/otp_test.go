package utils

import (
	"testing"
)

func TestGenerateOtp(t *testing.T) {
	otp, err := GenerateOtp(6)
	if err != nil {
		t.Fatalf("unexpected error generating OTP: %v", err)
	}
	if len(otp) != 6 {
		t.Errorf("expected OTP length 6, got %d (%s)", len(otp), otp)
	}

	for _, ch := range otp {
		if ch < '0' || ch > '9' {
			t.Errorf("expected numeric digit, got %c in %s", ch, otp)
		}
	}

	_, errInvalid := GenerateOtp(0)
	if errInvalid == nil {
		t.Errorf("expected error for length 0, got nil")
	}
}

// A code that can be predicted protects nothing.
func TestGenerateOtp_IsRandom(t *testing.T) {
	const codes = 200
	seen := make(map[string]bool, codes)
	for range codes {
		otp, err := GenerateOtp(6)
		if err != nil {
			t.Fatal(err)
		}
		if len(otp) != 6 { // small numbers need leading zeros
			t.Errorf("code %q does not have 6 digits", otp)
		}
		seen[otp] = true
	}
	if len(seen) < codes-5 { // out of a million, 200 random codes hardly ever repeat
		t.Errorf("%d codes had only %d different values", codes, len(seen))
	}
}

func TestGenerateToken64(t *testing.T) {
	token, err := GenerateToken64()
	if err != nil {
		t.Fatalf("unexpected error generating token: %v", err)
	}
	if len(token) != 64 {
		t.Errorf("expected token length 64, got %d (%s)", len(token), token)
	}
}
