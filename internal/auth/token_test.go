package auth

import "testing"

func TestTokenEntropyAndHashing(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 64 || a == b {
		t.Fatal("tokens must be distinct 256-bit hex values")
	}
	if Hash(a) == a || Hash(a) == Hash(b) {
		t.Fatal("token verifier must be a distinct stable hash")
	}
}
