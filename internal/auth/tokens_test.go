package auth

import (
	"crypto/rand"
	"strings"
	"testing"
)

func TestGenerateToken(t *testing.T) {
	token, err := GenerateTokenFrom(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateTokenFrom returned error: %v", err)
	}

	if !strings.HasPrefix(token, TokenPrefix) {
		t.Fatalf("token prefix = %q, want %q", token[:len(TokenPrefix)], TokenPrefix)
	}
}

func TestVerifyTokenHash(t *testing.T) {
	token := "bor_dev_test-token"
	hash := HashToken(token)

	if !VerifyTokenHash(token, hash) {
		t.Fatal("VerifyTokenHash returned false for matching token/hash")
	}

	if VerifyTokenHash(token+"x", hash) {
		t.Fatal("VerifyTokenHash returned true for non-matching token/hash")
	}

	if VerifyTokenHash(token, strings.TrimPrefix(hash, HashPrefix)) {
		t.Fatal("VerifyTokenHash returned true for hash without prefix")
	}
}
