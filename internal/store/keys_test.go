package store

import (
	"bytes"
	"strings"
	"testing"
)

func TestNewAPIKeyIsRandomAndPrefixed(t *testing.T) {
	a, err := newAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := newAPIKey()
	if a == b {
		t.Fatal("two keys are equal")
	}
	if !strings.HasPrefix(a, apiKeyPrefix) || len(a) != len(apiKeyPrefix)+32 {
		t.Fatalf("unexpected key shape %q", a)
	}
}

func TestHashKeyIsStableAndDistinct(t *testing.T) {
	if !bytes.Equal(hashKey("hk_a"), hashKey("hk_a")) {
		t.Fatal("hash not stable")
	}
	if bytes.Equal(hashKey("hk_a"), hashKey("hk_b")) {
		t.Fatal("different keys hash equal")
	}
	if len(hashKey("x")) != 32 {
		t.Fatal("not a SHA-256 digest")
	}
}
