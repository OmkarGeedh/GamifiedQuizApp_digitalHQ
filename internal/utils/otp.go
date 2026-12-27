package utils

import (
	"crypto/rand"
	"fmt"
	"math/big"
)

// GenerateOtp returns a random code with the given number of digits.
func GenerateOtp(length int) (string, error) {
	if length <= 0 {
		return "", fmt.Errorf("length must be greater than 0")
	}
	limit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(length)), nil)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return "", fmt.Errorf("failed to generate random OTP: %w", err)
	}
	return fmt.Sprintf("%0*d", length, n), nil
}
