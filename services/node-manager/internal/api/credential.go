package api

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io"
)

// sealedCredential limits the lifetime of a plaintext buffer. Go and SSH
// libraries can retain copies, so clearing is only best effort.
type sealedCredential struct {
	key        [32]byte
	nonce      [12]byte
	ciphertext []byte
}

func sealCredential(plaintext []byte) (*sealedCredential, error) {
	if len(plaintext) == 0 || len(plaintext) > 12000 {
		return nil, errors.New("invalid credential length")
	}
	secret := &sealedCredential{}
	if _, err := io.ReadFull(rand.Reader, secret.key[:]); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(rand.Reader, secret.nonce[:]); err != nil {
		clear(secret.key[:])
		return nil, err
	}
	block, err := aes.NewCipher(secret.key[:])
	if err != nil {
		clear(secret.key[:])
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		clear(secret.key[:])
		return nil, err
	}
	secret.ciphertext = aead.Seal(nil, secret.nonce[:], plaintext, nil)
	return secret, nil
}

func (s *sealedCredential) open() ([]byte, error) {
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return aead.Open(nil, s.nonce[:], s.ciphertext, nil)
}

func (s *sealedCredential) clear() {
	clear(s.key[:])
	clear(s.nonce[:])
	clear(s.ciphertext)
}
