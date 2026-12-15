package api

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

type failedEntropyReader struct{}

func (failedEntropyReader) Read([]byte) (int, error) { return 0, errors.New("entropy unavailable") }

func TestSealedCredentialFailsClosedWhenEntropyUnavailable(t *testing.T) {
	original := rand.Reader
	defer func() { rand.Reader = original }()
	for _, reader := range []io.Reader{
		failedEntropyReader{},
		io.MultiReader(bytes.NewReader(make([]byte, 32)), failedEntropyReader{}),
	} {
		rand.Reader = reader
		if _, err := sealCredential([]byte("secret")); err == nil {
			t.Fatal("credential was accepted without entropy")
		}
	}
}
