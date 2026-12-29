package auth

import (
	"reflect"
	"strings"
	"testing"
)

func TestGenerateKey(t *testing.T) {
	plain, prefix, hash, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, KeyPrefix) || len(plain) < 20 {
		t.Errorf("unexpected key format: %q", plain)
	}
	if !strings.HasPrefix(plain, prefix) || len(prefix) != len(KeyPrefix)+8 {
		t.Errorf("prefix %q does not match key %q", prefix, plain)
	}
	if hash != Hash(plain) {
		t.Error("returned hash does not match Hash(plain)")
	}
	if hash == plain || len(hash) != 64 {
		t.Errorf("unexpected hash: %q", hash)
	}

	plain2, _, _, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if plain == plain2 {
		t.Error("keys should be unique")
	}
}

func TestParseScopes(t *testing.T) {
	scopes, err := ParseScopes("chat, models:read, chat")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"chat", "models:read"}
	if !reflect.DeepEqual(scopes, want) {
		t.Errorf("scopes = %v, want %v", scopes, want)
	}
	if scopes, err := ParseScopes("chat, admin"); err != nil || !HasScope(scopes, ScopeAdmin) {
		t.Errorf("admin scope should be accepted: %v, %v", scopes, err)
	}
	if _, err := ParseScopes("root"); err == nil {
		t.Error("expected error for unknown scope")
	}
	if _, err := ParseScopes(" , "); err == nil {
		t.Error("expected error for empty scope list")
	}
}

func TestGenerateSessionToken(t *testing.T) {
	plain, prefix, hash, err := GenerateSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, SessionPrefix) || len(plain) < 20 {
		t.Errorf("unexpected token format: %q", plain)
	}
	if !strings.HasPrefix(plain, prefix) || len(prefix) != len(SessionPrefix)+8 {
		t.Errorf("prefix %q does not match token %q", prefix, plain)
	}
	if hash != Hash(plain) {
		t.Error("returned hash does not match Hash(plain)")
	}
	plain2, _, _, err := GenerateSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if plain == plain2 {
		t.Error("tokens should be unique")
	}
}

func TestPasswordHashing(t *testing.T) {
	if err := ValidatePassword("short"); err == nil {
		t.Error("expected error for short password")
	}
	if err := ValidatePassword(strings.Repeat("a", 73)); err == nil {
		t.Error("expected error for password longer than 72 bytes")
	}
	if err := ValidatePassword("correct horse"); err != nil {
		t.Errorf("unexpected error: %v", err)
	}

	hash, err := HashPassword("secret-password", 4)
	if err != nil {
		t.Fatal(err)
	}
	if hash == "secret-password" || !strings.HasPrefix(hash, "$2") {
		t.Errorf("unexpected hash: %q", hash)
	}
	if !CheckPassword(hash, "secret-password") {
		t.Error("correct password should verify")
	}
	if CheckPassword(hash, "wrong-password") {
		t.Error("wrong password should not verify")
	}
	if CheckPassword("", "secret-password") {
		t.Error("empty hash should not verify")
	}
	if _, err := HashPassword(strings.Repeat("a", 73), 4); err == nil {
		t.Error("expected error hashing a >72 byte password")
	}
	BurnPasswordCheck("whatever")
}

func TestHasScopeAndHelpers(t *testing.T) {
	scopes := SplitScopes("chat,models:read")
	if !HasScope(scopes, ScopeChat) || !HasScope(scopes, ScopeModelsRead) {
		t.Error("expected both scopes to be present")
	}
	if HasScope(scopes, "admin") {
		t.Error("unexpected scope match")
	}
	if got := JoinScopes(scopes); got != "chat,models:read" {
		t.Errorf("JoinScopes = %q", got)
	}
}
