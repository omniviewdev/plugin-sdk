package privacy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// errCorruptKey reports a key file that does not hold a hex-encoded key.
var errCorruptKey = errors.New("corrupt key")

// KeySize is the size of the local pseudonym key in bytes.
const KeySize = 32

// RefLen is the length of a ref in hex characters (64 bits).
const RefLen = 16

// Permissions of the key file and its directory.
const (
	keyDirMode  = 0o700
	keyFileMode = 0o600
)

// Pseudonymizer turns local identifiers (connection ids, namespaces, resource
// names) into stable refs: the first 16 hex characters of
// HMAC-SHA256(key, value). Refs let one user's local traces and logs be joined
// without the raw name, and they are data class "local": the hub strips them
// before upload, because a ref computed from a guessable name could be
// brute-forced by anyone holding the key, and the key never leaves the machine.
//
// A Pseudonymizer is safe for concurrent use.
type Pseudonymizer struct {
	key []byte
}

// NewPseudonymizer returns a Pseudonymizer for a 32-byte key.
func NewPseudonymizer(key []byte) (*Pseudonymizer, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("privacy: pseudonym key must be %d bytes, got %d", KeySize, len(key))
	}
	k := make([]byte, KeySize)
	copy(k, key)
	return &Pseudonymizer{key: k}, nil
}

// Ref returns HMAC-SHA256(key, value) truncated to 16 hex characters, as the
// contract specifies for omniview.connection.ref. The empty string maps to "".
func (p *Pseudonymizer) Ref(value string) string {
	if value == "" {
		return ""
	}
	m := hmac.New(sha256.New, p.key)
	m.Write([]byte(value))
	return hex.EncodeToString(m.Sum(nil))[:RefLen]
}

// RefKind is Ref with domain separation: the same raw string used as a
// namespace and as a connection id gets different refs.
func (p *Pseudonymizer) RefKind(kind, value string) string {
	if value == "" {
		return ""
	}
	return p.Ref(kind + "\x00" + value)
}

// GenerateKey returns a new random 32-byte key.
func GenerateKey() ([]byte, error) {
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	return k, nil
}

// LoadOrCreateKey reads the hex-encoded key at path, or creates one (mode 0600,
// written to a temp file and renamed so a crash never leaves a half key). If two
// processes race, the first rename wins and both return the winner's key.
func LoadOrCreateKey(path string) ([]byte, error) {
	k, err := readKeyWait(path)
	if err == nil {
		return k, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(path), keyDirMode); err != nil {
		return nil, err
	}
	if k, err = GenerateKey(); err != nil {
		return nil, err
	}
	tmp, err := writeTempKey(filepath.Dir(path), k)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp) }()
	return publishKey(tmp, path, k, os.Link)
}

// publishKey makes the key file tmp (holding k) visible at path without ever
// replacing a key that a concurrent creator published first, and returns the
// key that is at path afterwards.
func publishKey(tmp, path string, k []byte, link func(oldname, newname string) error) ([]byte, error) {
	// Link-or-fail semantics: link fails if path exists, so a concurrent
	// creator's key is never overwritten.
	err := link(tmp, path)
	switch {
	case err == nil:
		return k, nil
	case errors.Is(err, fs.ErrExist):
		return readKeyWait(path)
	}
	// Filesystems without hard links. A rename would replace a key that a
	// concurrent creator already returned, so create the file exclusively
	// instead and write the key in place.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, keyFileMode)
	if errors.Is(err, fs.ErrExist) {
		return readKeyWait(path)
	}
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString(hex.EncodeToString(k) + "\n")
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return k, nil
}

// Waiting for a concurrent creator that writes the key in place.
const (
	keyWaitTries = 20
	keyWaitStep  = 25 * time.Millisecond
)

// readKeyWait reads the key at path, giving a concurrent creator that is still
// writing it in place a moment to finish.
func readKeyWait(path string) ([]byte, error) {
	for i := 0; ; i++ {
		k, err := readKey(path)
		if err == nil || !errors.Is(err, errCorruptKey) || i == keyWaitTries {
			return k, err
		}
		time.Sleep(keyWaitStep)
	}
}

// writeTempKey writes k, hex-encoded, to a new mode-0600 temp file in dir and
// returns its name. The file is synced and closed.
func writeTempKey(dir string, k []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, ".pseudonym-*.tmp")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	fail := func(err error) (string, error) {
		_ = tmp.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err = tmp.Chmod(keyFileMode); err != nil {
		return fail(err)
	}
	if _, err = tmp.WriteString(hex.EncodeToString(k) + "\n"); err != nil {
		return fail(err)
	}
	if err = tmp.Sync(); err != nil {
		return fail(err)
	}
	if err = tmp.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func readKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	k, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(k) != KeySize {
		return nil, fmt.Errorf("privacy: pseudonym key at %s: %w", path, errCorruptKey)
	}
	return k, nil
}
