package privacy

import (
	"errors"
	"os"
	"path/filepath"
)

// LiteralCount exposes the number of literals a Scrubber holds to the external tests.
func LiteralCount(s *Scrubber) int { return len(s.literals) }

// CreateKeyWithoutLinks is LoadOrCreateKey on a filesystem without hard links.
func CreateKeyWithoutLinks(path string) ([]byte, error) {
	k, err := GenerateKey()
	if err != nil {
		return nil, err
	}
	tmp, err := writeTempKey(filepath.Dir(path), k)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp) }()
	return publishKey(tmp, path, k, func(string, string) error { return errors.New("links not supported") })
}
