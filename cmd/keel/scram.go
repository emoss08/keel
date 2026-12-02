package main

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strconv"

	"golang.org/x/text/secure/precis"
)

// scramIterations is the PBKDF2 iteration count of the verifiers keel logins writes, Postgres's
// own default (scram_iterations).
const scramIterations = 4096

// scramVerifier returns the SCRAM-SHA-256 verifier Postgres stores for password, computed here so
// the password itself never reaches the server or its logs:
// SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>, as RFC 5802 and RFC 7677 define them.
// The password is normalized first, as Postgres and its clients do (SASLprep, here precis's
// OpaqueString), so a password with a non-ASCII space or a combining mark logs in; one the
// normalization refuses is used as written, as Postgres does.
func scramVerifier(password string) (string, error) {
	if prepared, err := precis.OpaqueString.String(password); err == nil {
		password = prepared
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("keel: logins: salt: %w", err)
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, scramIterations, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("keel: logins: derive the verifier: %w", err)
	}
	storedKey := sha256.Sum256(scramHMAC(salted, "Client Key"))
	serverKey := scramHMAC(salted, "Server Key")
	b64 := base64.StdEncoding.EncodeToString
	return "SCRAM-SHA-256$" + strconv.Itoa(scramIterations) + ":" + b64(salt) + "$" +
		b64(storedKey[:]) + ":" + b64(serverKey), nil
}

// scramHMAC is HMAC-SHA-256 of message under key.
func scramHMAC(key []byte, message string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(message))
	return mac.Sum(nil)
}
