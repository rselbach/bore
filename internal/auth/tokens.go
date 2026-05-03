package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"strings"
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

func RandomToken(bytes int) (string, error) {
	raw := make([]byte, bytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return strings.ToLower(base32NoPad.EncodeToString(raw)), nil
}

func RandomUserCode() (string, error) {
	raw := make([]byte, 5)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	code := strings.ToUpper(base32NoPad.EncodeToString(raw))
	if len(code) > 8 {
		code = code[:8]
	}
	return code[:4] + "-" + code[4:], nil
}

func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func NormalizeUserCode(code string) string {
	code = strings.TrimSpace(strings.ToUpper(code))
	code = strings.ReplaceAll(code, "-", "")
	if len(code) > 4 {
		return code[:4] + "-" + code[4:]
	}
	return code
}
