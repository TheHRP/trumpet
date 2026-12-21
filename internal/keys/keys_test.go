package keys_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	operatorSeedHex = "a9e8dfd6b3bd3baa6e3e1aa46df0d9aae1c64e65748da57be3644985d7cb198f"
	operatorPublic  = "3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q"
)

func testEncoding() *base32.Encoding {
	return base32.StdEncoding.WithPadding(base32.NoPadding)
}

func encodeBase32(data []byte) string {
	return strings.ToLower(testEncoding().EncodeToString(data))
}

func decodeBase32(t *testing.T, text string) []byte {
	t.Helper()
	data, err := testEncoding().DecodeString(strings.ToUpper(text))
	if err != nil {
		t.Fatalf("decode base32: %v", err)
	}
	return data
}

func mustKeyFromHex(t *testing.T, seedHex string) keys.Key {
	t.Helper()
	seed, err := hex.DecodeString(seedHex)
	if err != nil {
		t.Fatalf("decode seed: %v", err)
	}
	key, err := keys.NewFromSeed(seed)
	if err != nil {
		t.Fatalf("NewFromSeed: %v", err)
	}
	return key
}

func TestSaveLoadRoundTrip(t *testing.T) {
	key, err := keys.Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	path := filepath.Join(t.TempDir(), "k")

	if err := keys.Save(path, key); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := key.Save(path); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second Save error = %v, want fs.ErrExist", err)
	}

	loaded, err := keys.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !bytes.Equal(loaded.PublicKey(), key.PublicKey()) {
		t.Fatal("loaded public key differs from saved key")
	}
	if loaded.PublicKeyText() != key.PublicKeyText() {
		t.Fatalf("loaded public key text = %q, want %q", loaded.PublicKeyText(), key.PublicKeyText())
	}

	message := []byte("a statement body\n")
	if !keys.Verify(key.PublicKey(), message, loaded.Sign(message)) {
		t.Fatal("signature from loaded key does not verify")
	}
}

func TestPrivateKeyFileFormat(t *testing.T) {
	key := mustKeyFromHex(t, operatorSeedHex)
	path := filepath.Join(t.TempDir(), "k")
	if err := key.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	seed, err := hex.DecodeString(operatorSeedHex)
	if err != nil {
		t.Fatal(err)
	}
	want := "trumpet-private-key 1\n" +
		"seed=" + encodeBase32(seed) + "\n" +
		"public=" + operatorPublic + "\n"
	if string(data) != want {
		t.Fatalf("private key file:\n%q\nwant:\n%q", data, want)
	}
}

func TestLoadRejectsMismatchedPublicKey(t *testing.T) {
	seed := bytes.Repeat([]byte{1}, ed25519.SeedSize)
	otherSeed := bytes.Repeat([]byte{2}, ed25519.SeedSize)
	other, err := keys.NewFromSeed(otherSeed)
	if err != nil {
		t.Fatal(err)
	}

	data := "trumpet-private-key 1\n" +
		"seed=" + encodeBase32(seed) + "\n" +
		"public=" + other.PublicKeyText() + "\n"
	path := filepath.Join(t.TempDir(), "k")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Load(path); err == nil {
		t.Fatal("Load accepted a public key that does not match the seed")
	}
}

func TestPrivateKeyFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not available on Windows")
	}
	key, err := keys.Generate()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "k")
	if err := key.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %04o, want 0600", got)
	}

	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Load(path); err == nil {
		t.Fatal("Load accepted a key file accessible by group")
	}
}

func TestSignAndVerify(t *testing.T) {
	key := mustKeyFromHex(t, operatorSeedHex)
	message := []byte("the exact bytes that are signed\n")

	signature := key.Sign(message)
	if len(signature) != keys.SignatureSize {
		t.Fatalf("signature length = %d, want %d", len(signature), keys.SignatureSize)
	}
	if !keys.Verify(key.PublicKey(), message, signature) {
		t.Fatal("signature did not verify")
	}
	if !keys.Verify(key.PublicKey(), message, keys.Sign(key, message)) {
		t.Fatal("package Sign signature did not verify")
	}

	changedMessage := append([]byte(nil), message...)
	changedMessage[0] ^= 1
	if keys.Verify(key.PublicKey(), changedMessage, signature) {
		t.Fatal("verification succeeded after a message byte changed")
	}
	changedSignature := append([]byte(nil), signature...)
	changedSignature[0] ^= 1
	if keys.Verify(key.PublicKey(), message, changedSignature) {
		t.Fatal("verification succeeded after a signature byte changed")
	}
	if keys.Verify(key.PublicKey(), message, signature[:len(signature)-1]) {
		t.Fatal("verification accepted a short signature")
	}
}

func TestParsePublicKey(t *testing.T) {
	key := mustKeyFromHex(t, operatorSeedHex)
	text := key.PublicKeyText()
	if len(text) != 52 {
		t.Fatalf("public key text length = %d, want 52", len(text))
	}

	parsed, err := keys.ParsePublicKey(text)
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	if !bytes.Equal(parsed, key.PublicKey()) {
		t.Fatal("parsed public key differs from original")
	}

	bad := map[string]string{
		"empty":          "",
		"short":          text[:51],
		"long":           text + "a",
		"wrong alphabet": "!" + text[1:],
		"upper case":     strings.ToUpper(text),
	}
	for name, value := range bad {
		if _, err := keys.ParsePublicKey(value); err == nil {
			t.Errorf("ParsePublicKey accepted %s value %q", name, value)
		}
	}

	// The last base32 symbol has one data bit and four zero padding bits.
	// Changing a padding bit leaves the same decoded bytes but is not the
	// canonical text form.
	alphabet := "abcdefghijklmnopqrstuvwxyz234567"
	last := text[len(text)-1]
	index := strings.IndexByte(alphabet, last)
	if index < 0 {
		t.Fatalf("last character %q is not base32", last)
	}
	nonCanonical := text[:len(text)-1] + string(alphabet[index^1])
	if _, err := keys.ParsePublicKey(nonCanonical); err == nil {
		t.Errorf("ParsePublicKey accepted non-zero padding bits in %q", nonCanonical)
	}
}

func TestTOOT19WorkedVectorVerifies(t *testing.T) {
	key := mustKeyFromHex(t, operatorSeedHex)
	if got := key.PublicKeyText(); got != operatorPublic {
		t.Fatalf("public key = %q, want %q", got, operatorPublic)
	}

	// The Statement body is the version line, the body line, and the LF that
	// ends the body line. The signature line is not part of it.
	body := "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=1 previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=new-feed-key feed-key=ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq\n"
	wantSignature := decodeBase32(t, "3gnvfev3hqhzlfey6z4tv6g3gkcaktmkxpnyf76hfk2sainaia7o54b5v46y3rih76kqq3lhxubxweytig3uo6ngfk7cjgw5r7llqdq")

	signature := key.Sign([]byte(body))
	if !bytes.Equal(signature, wantSignature) {
		t.Fatal("signature does not match the TOOT-19 worked vector")
	}
	if !keys.Verify(key.PublicKey(), []byte(body), wantSignature) {
		t.Fatal("TOOT-19 worked vector signature did not verify")
	}
}

func TestNewFromSeedRejectsWrongLength(t *testing.T) {
	if _, err := keys.NewFromSeed(make([]byte, ed25519.SeedSize-1)); err == nil {
		t.Fatal("NewFromSeed accepted a 31-byte seed")
	}
}

func TestKeyStringDoesNotExposeSeed(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	key, err := keys.NewFromSeed(seed)
	if err != nil {
		t.Fatal(err)
	}
	seedText := encodeBase32(seed)
	seedHex := hex.EncodeToString(seed)

	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		rendered := fmt.Sprintf(format, key)
		if strings.Contains(rendered, seedText) || strings.Contains(rendered, seedHex) {
			t.Errorf("format %s exposed the seed: %q", format, rendered)
		}
	}
}
