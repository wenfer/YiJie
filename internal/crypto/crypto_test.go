package crypto

import "testing"

func TestEncryptDecryptAndStableGUID(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	ct, err := EncryptAESGCM(key, []byte("secret-payload"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := DecryptAESGCM(key, ct)
	if err != nil || string(pt) != "secret-payload" {
		t.Fatalf("decrypt failed: %v %q", err, string(pt))
	}
	badKey := make([]byte, 32)
	if _, err := DecryptAESGCM(badKey, ct); err == nil {
		t.Fatalf("expected error with wrong key")
	}

	g1 := StableGUID("item", "/movies/a.mkv")
	g2 := StableGUID("item", "/movies/a.mkv")
	if len(g1) != 32 || g1 != g2 {
		t.Fatalf("expected deterministic 32-char GUID, got %q vs %q", g1, g2)
	}

	h, err := HashPassword("myPass123")
	if err != nil || !VerifyPassword(h, "myPass123") || VerifyPassword(h, "wrong") {
		t.Fatalf("password hash/verify failed")
	}
}
