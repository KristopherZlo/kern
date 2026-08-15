package main

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestCredentialCipherRoundTrip(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	cipher, err := NewCredentialCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	original := struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
	}{AccessToken: "access-secret", RefreshToken: "refresh-secret"}
	encrypted, err := cipher.Encrypt(original)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte(original.AccessToken)) || bytes.Contains(encrypted, []byte(original.RefreshToken)) {
		t.Fatal("encrypted credentials contain a token")
	}
	var decrypted struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
	}
	if err := cipher.Decrypt(encrypted, &decrypted); err != nil {
		t.Fatal(err)
	}
	if decrypted != original {
		t.Fatalf("decrypted credentials are %#v", decrypted)
	}
	encrypted[len(encrypted)-1] ^= 1
	if err := cipher.Decrypt(encrypted, &decrypted); err == nil {
		t.Fatal("changed credentials passed authentication")
	}
}

func TestCredentialCipherRejectsShortKey(t *testing.T) {
	if _, err := NewCredentialCipher(base64.StdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Fatal("short encryption key was accepted")
	}
}
