package remote

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"jad/backend-go/internal/privatefile"
)

// tokenBytes is the entropy of a generated token: 32 random bytes, which base64url writes as 43
// characters, so the token passes the MinTokenBytes rule of the key and the server.
const tokenBytes = 32

// GenerateToken returns a new bearer token: 32 bytes from crypto/rand in unpadded base64url.
func GenerateToken() (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate a token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// ErrKeyExists is returned by WriteKeyFile when the file exists and force is false.
var ErrKeyExists = errors.New("the key file already exists")

// WriteKeyFile writes the remote key for binding to path, mode 0600 in a folder created 0700, by
// an atomic replace. Exactly one of token and tokenEnv is set: the token itself (trimmed, at least
// MinTokenBytes printable characters without spaces) or the JAD_REMOTE_* variable that holds it.
// The content is checked as a session load reads it before anything is written. An existing file
// is replaced only when force is set. No error text contains the token.
func WriteKeyFile(path, binding, token, tokenEnv string, force bool) error {
	encoded, err := encodeKey(binding, token, tokenEnv)
	if err != nil {
		return err
	}
	if err := privatefile.Write(path, encoded, force); err != nil {
		if errors.Is(err, privatefile.ErrExists) {
			return fmt.Errorf("%w: %s", ErrKeyExists, path)
		}
		return fmt.Errorf("write the key file: %w", err)
	}
	return nil
}

// CheckKeyFields reports why a key for binding that keeps its token in tokenEnv (or in the file,
// when tokenEnv is empty) would be refused by WriteKeyFile. A caller that must do something
// before it writes (the server's table row) checks first, so the write itself can only fail on
// the disk.
func CheckKeyFields(binding, tokenEnv string) error {
	token := ""
	if tokenEnv == "" {
		token = strings.Repeat("x", MinTokenBytes)
	}
	_, err := encodeKey(binding, token, tokenEnv)
	return err
}

// encodeKey is the file content for the fields, checked as a session load checks it.
func encodeKey(binding, token, tokenEnv string) ([]byte, error) {
	token = strings.TrimSpace(token)
	if token != "" && !validToken(token) {
		return nil, fmt.Errorf("the token must be at least %d printable characters without spaces", MinTokenBytes)
	}
	file := keyFile{SchemaVersion: 1, Kind: "remote_key", Binding: binding, Token: token, TokenEnv: tokenEnv}
	encoded, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return nil, err
	}
	if _, err := parseKey("key", encoded); err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), "key key: "))
	}
	return append(encoded, '\n'), nil
}
