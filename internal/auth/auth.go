package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

const (
	KeyPrefix       = "otk_"
	SessionPrefix   = "ots_"
	ScopeChat       = "chat"
	ScopeModelsRead = "models:read"
	ScopeAdmin      = "admin"

	MinPasswordLength = 8
	MaxPasswordBytes  = 72

	// dummyPasswordHash is a valid bcrypt hash used to keep login timing
	// similar when the e-mail address is unknown.
	dummyPasswordHash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy" // #nosec G101 -- fixed dummy bcrypt hash for timing-safe unknown-user logins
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

// GenerateSessionToken creates a new random login session token and returns
// the plaintext, a short display prefix and the hash stored in the DB.
func GenerateSessionToken() (plain, prefix, hash string, err error) {
	buf := make([]byte, 24)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate session token: %w", err)
	}
	plain = SessionPrefix + base64.RawURLEncoding.EncodeToString(buf)
	prefix = plain[:len(SessionPrefix)+8]
	hash = Hash(plain)
	return plain, prefix, hash, nil
}

// ValidatePassword checks the password policy: at least 8 characters and at
// most 72 bytes (the bcrypt limit).
func ValidatePassword(password string) error {
	if len(password) < MinPasswordLength {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLength)
	}
	if len(password) > MaxPasswordBytes {
		return fmt.Errorf("password must be at most %d bytes", MaxPasswordBytes)
	}
	return nil
}

// HashPassword hashes a password with bcrypt. Costs below bcrypt.MinCost fall
// back to the bcrypt default.
func HashPassword(password string, cost int) (string, error) {
	if len(password) > MaxPasswordBytes {
		return "", fmt.Errorf("password must be at most %d bytes", MaxPasswordBytes)
	}
	if cost < bcrypt.MinCost || cost > bcrypt.MaxCost {
		cost = bcrypt.DefaultCost
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), cost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hash), nil
}

func CheckPassword(hash, password string) bool {
	if hash == "" || len(password) > MaxPasswordBytes {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// BurnPasswordCheck performs a bcrypt comparison against a dummy hash so that
// logins with unknown e-mail addresses take comparable time.
func BurnPasswordCheck(password string) {
	if len(password) > MaxPasswordBytes {
		password = password[:MaxPasswordBytes]
	}
	_ = bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte(password))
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
