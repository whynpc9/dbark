package artifact

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"os"
)

// Purpose separates packages, private comparison evidence and public
// fingerprints. The legacy standalone capture uses the environment key.
func Secret(env, purpose, id string) ([]byte, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(os.Getenv(env))
	if err != nil || len(raw) != 32 {
		clear(raw)
		return nil, ErrInvalid
	}
	if purpose == "" && id == "" {
		return raw, nil
	}
	defer clear(raw)
	if purpose == "" || id == "" {
		return nil, ErrInvalid
	}
	return hkdf.Key(sha256.New, raw, []byte(id), "dbark/"+purpose+"/v1", 32)
}

func Encryption(env, purpose, id string) (cipher.AEAD, error) {
	key, err := Secret(env, purpose, id)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrInvalid
	}
	return cipher.NewGCMWithRandomNonce(block)
}
