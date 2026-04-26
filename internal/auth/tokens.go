package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

const (
	TokenPrefix = "bor_dev_"
	HashPrefix  = "sha256:"
	tokenBytes  = 32
)

func GenerateToken() (string, error) {
	return GenerateTokenFrom(rand.Reader)
}

func GenerateTokenFrom(r io.Reader) (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}

	return TokenPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return HashPrefix + hex.EncodeToString(sum[:])
}

func VerifyTokenHash(token, hash string) bool {
	hash = strings.TrimSpace(hash)
	if !strings.HasPrefix(hash, HashPrefix) {
		return false
	}

	actual := HashToken(token)
	return subtle.ConstantTimeCompare([]byte(actual), []byte(hash)) == 1
}
