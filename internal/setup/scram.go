package setup

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
)

// newPassword returns 26 base32 characters, 128 random bits.
func newPassword() string { return rand.Text() }

// scramVerifier returns the SCRAM-SHA-256 verifier of password with a random 16-byte salt, in the format
// PostgreSQL stores as it is when CREATE ROLE … PASSWORD receives it.
func scramVerifier(password string) (string, error) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // never fails since Go 1.24
	return scramVerifierSalt(password, salt)
}

// scramVerifierSalt is scramVerifier with the salt given.
func scramVerifierSalt(password string, salt []byte) (string, error) {
	// SASLprep leaves printable ASCII as it is; any other password would need it, and this code does not apply it.
	if password == "" {
		return "", errors.New("empty password")
	}
	for i := 0; i < len(password); i++ {
		if password[i] < 0x20 || password[i] > 0x7e {
			return "", fmt.Errorf("password: byte %d is not printable ASCII", i)
		}
	}
	const iterations = 4096
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("pbkdf2: %w", err)
	}
	clientKey := hmacSHA256(salted, "Client Key")
	storedKey := sha256.Sum256(clientKey)
	serverKey := hmacSHA256(salted, "Server Key")
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations, b64(salt), b64(storedKey[:]), b64(serverKey)), nil
}

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}
