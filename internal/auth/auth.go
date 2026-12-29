package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	KeyPrefix       = "otk_"
	ScopeChat       = "chat"
	ScopeModelsRead = "models:read"
	ScopeAdmin      = "admin"
)

var validScopes = map[string]bool{
	ScopeChat:       true,
	ScopeModelsRead: true,
	ScopeAdmin:      true,
}

// ValidScopeNames returns the scopes accepted by the API, in a stable order.
func ValidScopeNames() []string {
	return []string{ScopeChat, ScopeModelsRead, ScopeAdmin}
}

// GenerateKey creates a new random API key and returns the plaintext (shown
// once to the operator), a short display prefix and the hash stored in the DB.
func GenerateKey() (plain, prefix, hash string, err error) {
	buf := make([]byte, 24)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate api key: %w", err)
	}
	plain = KeyPrefix + base64.RawURLEncoding.EncodeToString(buf)
	prefix = plain[:len(KeyPrefix)+8]
	hash = Hash(plain)
	return plain, prefix, hash, nil
}

func Hash(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// ParseScopes parses a comma-separated scope list such as "chat,models:read".
func ParseScopes(raw string) ([]string, error) {
	var scopes []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		if !validScopes[s] {
			return nil, fmt.Errorf("unknown scope %q (valid scopes: %s)", s, strings.Join(ValidScopeNames(), ", "))
		}
		if !seen[s] {
			seen[s] = true
			scopes = append(scopes, s)
		}
	}
	if len(scopes) == 0 {
		return nil, fmt.Errorf("at least one scope is required (valid scopes: %s)", strings.Join(ValidScopeNames(), ", "))
	}
	return scopes, nil
}

func HasScope(scopes []string, scope string) bool {
	for _, s := range scopes {
		if s == scope {
			return true
		}
	}
	return false
}

func JoinScopes(scopes []string) string {
	return strings.Join(scopes, ",")
}

func SplitScopes(raw string) []string {
	var scopes []string
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s != "" {
			scopes = append(scopes, s)
		}
	}
	return scopes
}
