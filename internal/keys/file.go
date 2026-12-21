package keys

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

const (
	privateKeyMagic       = "trumpet-private-key 1"
	maxPrivateKeyFileSize = 4096
)

// FileModesSupported reports whether this operating system can enforce
// owner-only private key file permissions.
func FileModesSupported() bool {
	return runtime.GOOS != "windows"
}

// Save writes key to a new private key file at path. It never overwrites an
// existing file. On systems with Unix permission bits the file is created
// with mode 0600 and the write is refused if group or others can access it.
func Save(path string, key Key) error {
	return key.Save(path)
}

// Save writes the key to a new private key file at path.
func (k Key) Save(path string) error {
	data, err := marshalPrivateKey(k)
	if err != nil {
		return err
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	if FileModesSupported() {
		if err := file.Chmod(0o600); err != nil {
			file.Close()
			os.Remove(path)
			return err
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			os.Remove(path)
			return err
		}
		if info.Mode().Perm()&0o077 != 0 {
			file.Close()
			os.Remove(path)
			return fmt.Errorf("keys: private key file %q is accessible by group or others", path)
		}
	}

	if _, err := file.Write(data); err != nil {
		file.Close()
		os.Remove(path)
		return err
	}
	if err := file.Close(); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// Load reads a private key file. It rejects a seed and public key that do not
// match. On systems with Unix permission bits it also rejects a file that is
// accessible by group or others.
func Load(path string) (Key, error) {
	file, err := os.Open(path)
	if err != nil {
		return Key{}, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return Key{}, err
	}
	if !info.Mode().IsRegular() {
		return Key{}, fmt.Errorf("keys: private key file %q is not a regular file", path)
	}
	if FileModesSupported() && info.Mode().Perm()&0o077 != 0 {
		return Key{}, fmt.Errorf("keys: private key file %q is accessible by group or others", path)
	}

	data, err := io.ReadAll(io.LimitReader(file, maxPrivateKeyFileSize+1))
	if err != nil {
		return Key{}, err
	}
	if len(data) > maxPrivateKeyFileSize {
		return Key{}, fmt.Errorf("keys: private key file %q is too large", path)
	}
	return parsePrivateKey(data)
}

func marshalPrivateKey(key Key) ([]byte, error) {
	if len(key.private) != ed25519.PrivateKeySize {
		return nil, errors.New("keys: cannot save an invalid key")
	}

	var text strings.Builder
	text.WriteString(privateKeyMagic)
	text.WriteString("\nseed=")
	text.WriteString(encodeBase32(key.private.Seed()))
	text.WriteString("\npublic=")
	text.WriteString(key.PublicKeyText())
	text.WriteString("\n")
	return []byte(text.String()), nil
}

func parsePrivateKey(data []byte) (Key, error) {
	if !bytes.HasSuffix(data, []byte("\n")) {
		return Key{}, errors.New("keys: private key file does not end with a newline")
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) != 4 || lines[3] != "" {
		return Key{}, errors.New("keys: private key file must have exactly three lines")
	}
	if lines[0] != privateKeyMagic {
		return Key{}, errors.New("keys: unsupported private key file format")
	}

	seedText, ok := strings.CutPrefix(lines[1], "seed=")
	if !ok {
		return Key{}, errors.New("keys: private key file has no seed line")
	}
	publicText, ok := strings.CutPrefix(lines[2], "public=")
	if !ok {
		return Key{}, errors.New("keys: private key file has no public key line")
	}

	seed, err := decodeBase32(seedText, ed25519.SeedSize)
	if err != nil {
		return Key{}, fmt.Errorf("keys: invalid seed in private key file: %w", err)
	}
	public, err := ParsePublicKey(publicText)
	if err != nil {
		return Key{}, fmt.Errorf("keys: invalid public key in private key file: %w", err)
	}

	private := ed25519.NewKeyFromSeed(seed)
	derived, ok := private.Public().(ed25519.PublicKey)
	if !ok || !bytes.Equal(derived, public) {
		return Key{}, errors.New("keys: private key file public key does not match its seed")
	}
	return Key{private: private}, nil
}
