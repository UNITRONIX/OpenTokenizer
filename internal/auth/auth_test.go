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
