package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

const credentialEnvelopeVersion byte = 1

var credentialAssociatedData = []byte("kern-provider-credentials-v1")

type CredentialCipher struct {
	aead cipher.AEAD
}

func NewCredentialCipher(encodedKey string) (*CredentialCipher, error) {
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil {
		key, err = base64.RawStdEncoding.DecodeString(encodedKey)
	}
	if err != nil || len(key) != 32 {
		return nil, errors.New("KERN_CREDENTIAL_KEY must be a base64-encoded 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create credential cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create credential encryption: %w", err)
	}
	return &CredentialCipher{aead: aead}, nil
}

func (cipher *CredentialCipher) Encrypt(value any) ([]byte, error) {
	plaintext, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode provider credentials: %w", err)
	}
	nonce := make([]byte, cipher.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("create credential nonce: %w", err)
	}
	envelope := make([]byte, 1, 1+len(nonce)+len(plaintext)+cipher.aead.Overhead())
	envelope[0] = credentialEnvelopeVersion
	envelope = append(envelope, nonce...)
	envelope = cipher.aead.Seal(envelope, nonce, plaintext, credentialAssociatedData)
	return envelope, nil
}

func (cipher *CredentialCipher) Decrypt(envelope []byte, target any) error {
	nonceSize := cipher.aead.NonceSize()
	if len(envelope) < 1+nonceSize+cipher.aead.Overhead() || envelope[0] != credentialEnvelopeVersion {
		return errors.New("provider credentials have an invalid envelope")
	}
	nonce := envelope[1 : 1+nonceSize]
	plaintext, err := cipher.aead.Open(nil, nonce, envelope[1+nonceSize:], credentialAssociatedData)
	if err != nil {
		return errors.New("provider credentials failed authentication")
	}
	if err := json.Unmarshal(plaintext, target); err != nil {
		return errors.New("provider credentials contain invalid data")
	}
	return nil
}
