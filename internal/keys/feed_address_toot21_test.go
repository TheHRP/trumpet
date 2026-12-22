package keys_test

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

func TestTOOT21FeedAddressVector(t *testing.T) {
	root := toot21MustRoot(t)
	feedKey1 := toot21MustPublic(t, toot21FeedKey1)
	feedKey2 := toot21MustPublic(t, toot21FeedKey2)

	current, err := keys.NewFeedAddress(root.Bytes(), feedKey2)
	if err != nil {
		t.Fatalf("NewFeedAddress: %v", err)
	}
	if got := current.String(); got != toot21Current {
		t.Fatalf("current address:\n%s\nwant:\n%s", got, toot21Current)
	}
	if got := len(current.String()); got != keys.FeedAddressLength {
		t.Fatalf("address length = %d, want %d", got, keys.FeedAddressLength)
	}
	if got := current.RootStatementID(); got != toot21RootID {
		t.Fatalf("RootStatementID = %q, want %q", got, toot21RootID)
	}

	stale, err := keys.NewFeedAddress(root.Bytes(), feedKey1)
	if err != nil {
		t.Fatalf("NewFeedAddress with stale hint: %v", err)
	}
	if got := stale.String(); got != toot21Stale {
		t.Fatalf("stale address:\n%s\nwant:\n%s", got, toot21Stale)
	}
	if !current.SameFeed(stale) {
		t.Fatal("addresses with the same root hash do not name the same feed")
	}
	if current.String() == stale.String() {
		t.Fatal("different feed key hints produced the same address text")
	}

	parsed, err := keys.ParseFeedAddress(toot21Current)
	if err != nil {
		t.Fatalf("ParseFeedAddress: %v", err)
	}
	if parsed.String() != toot21Current {
		t.Fatalf("parsed address = %q, want canonical text", parsed.String())
	}
	if !bytes.Equal(parsed.RootHash[:], current.RootHash[:]) {
		t.Fatal("parsed root hash differs")
	}
	if !bytes.Equal(parsed.FeedKeyHint, feedKey2) {
		t.Fatal("parsed feed key hint differs")
	}
	if !keys.VerifyRootStatement(parsed, root.Bytes()) {
		t.Fatal("worked-vector root does not verify against the current address")
	}

	// The hint is only a lookup hint; the same root verifies under either
	// address because both carry the same root Statement ID.
	if !keys.VerifyRootStatement(stale, root.Bytes()) {
		t.Fatal("the root Statement ID should verify independently of the hint")
	}
}

func TestTOOT21ParseFeedAddressAcceptsUpperCaseAndSurroundingWhitespace(t *testing.T) {
	typed := " \t\r\n" + strings.ToUpper(toot21Current) + "\n "
	parsed, err := keys.ParseFeedAddress(typed)
	if err != nil {
		t.Fatalf("ParseFeedAddress: %v", err)
	}
	if got := parsed.String(); got != toot21Current {
		t.Fatalf("canonical address = %q, want %q", got, toot21Current)
	}
	if got := keys.ClassifyAddress(typed); got != keys.AddressKindFeedAddress {
		t.Fatalf("ClassifyAddress(typed) = %v, want feed address", got)
	}
}

func TestTOOT21ParseFeedAddressChecksumCatchesMistypedCharacter(t *testing.T) {
	position := len(keys.FeedAddressPrefix) + 1 + 20
	replacement := byte('a')
	if toot21Current[position] == replacement {
		replacement = 'b'
	}
	mistyped := toot21Current[:position] + string(replacement) + toot21Current[position+1:]
	if _, err := keys.ParseFeedAddress(mistyped); !errors.Is(err, keys.ErrFeedAddressChecksum) {
		t.Fatalf("mistyped address error = %v, want ErrFeedAddressChecksum", err)
	}

	checksumPosition := len(toot21Current) - 3
	replacement = 'a'
	if toot21Current[checksumPosition] == replacement {
		replacement = 'b'
	}
	mistyped = toot21Current[:checksumPosition] + string(replacement) + toot21Current[checksumPosition+1:]
	if _, err := keys.ParseFeedAddress(mistyped); !errors.Is(err, keys.ErrFeedAddressChecksum) {
		t.Fatalf("mistyped checksum error = %v, want ErrFeedAddressChecksum", err)
	}
}

func TestTOOT21ParseFeedAddressRejectsBadForms(t *testing.T) {
	payloadStart := len(keys.FeedAddressPrefix) + 1
	payloadEnd := payloadStart + keys.FeedAddressPayloadLength
	tests := []struct {
		name string
		text string
		want error
	}{
		{
			name: "prefix",
			text: "bitcoin-" + toot21Current[len("bitcoin-"):],
			want: keys.ErrFeedAddressPrefix,
		},
		{
			name: "version",
			text: strings.Replace(toot21Current, "trumpet1-", "trumpet2-", 1),
			want: keys.ErrFeedAddressVersion,
		},
		{
			name: "short",
			text: toot21Current[:len(toot21Current)-1],
			want: keys.ErrFeedAddressLength,
		},
		{
			name: "long",
			text: toot21Current + "a",
			want: keys.ErrFeedAddressLength,
		},
		{
			name: "missing separator",
			text: toot21Current[:payloadEnd] + "a" + toot21Current[payloadEnd+1:],
			want: keys.ErrFeedAddressFormat,
		},
		{
			name: "outside alphabet",
			text: toot21Current[:payloadStart+10] + "u" + toot21Current[payloadStart+11:],
			want: keys.ErrFeedAddressAlphabet,
		},
		{
			name: "payload padding bits",
			text: toot21NonCanonicalLastSymbol(t, toot21Current, payloadEnd-1),
			want: keys.ErrFeedAddressPadding,
		},
		{
			name: "checksum padding bits",
			text: toot21NonCanonicalLastSymbol(t, toot21Current, len(toot21Current)-1),
			want: keys.ErrFeedAddressPadding,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := keys.ParseFeedAddress(test.text); !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
}

func toot21NonCanonicalLastSymbol(t *testing.T, text string, position int) string {
	t.Helper()
	const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	index := strings.IndexByte(alphabet, text[position])
	if index < 0 {
		t.Fatalf("character %q is not in the Crockford alphabet", text[position])
	}
	// Version-1 payload and checksum lengths leave unused low bits in the
	// final symbol. Flipping one changes the spelling but not the decoded
	// bytes, which the canonical-encoding check must reject.
	return text[:position] + string(alphabet[index^1]) + text[position+1:]
}

func TestTOOT21FeedAddressRejectsWrongHintLength(t *testing.T) {
	if _, err := keys.NewFeedAddress(toot21MustRoot(t).Bytes(), make([]byte, keys.FeedKeyHintSize-1)); !errors.Is(err, keys.ErrFeedKeyHint) {
		t.Fatalf("NewFeedAddress error = %v, want ErrFeedKeyHint", err)
	}
	address := keys.FeedAddress{FeedKeyHint: make([]byte, keys.FeedKeyHintSize+1)}
	if _, err := address.Text(); !errors.Is(err, keys.ErrFeedKeyHint) {
		t.Fatalf("Text error = %v, want ErrFeedKeyHint", err)
	}
}

func TestTOOT21ClassifyAddress(t *testing.T) {
	validDatasetID := "0123456789abcdef0123456789abcdef01234567"
	tests := []struct {
		text string
		want keys.AddressKind
	}{
		{toot21Current, keys.AddressKindFeedAddress},
		{" " + strings.ToUpper(toot21Current) + " ", keys.AddressKindFeedAddress},
		{validDatasetID, keys.AddressKindDatasetID},
		{"", keys.AddressKindNeither},
		{"trumpet1-not-an-address", keys.AddressKindNeither},
		{strings.ToUpper(validDatasetID), keys.AddressKindNeither},
		{validDatasetID[:39], keys.AddressKindNeither},
		{validDatasetID + "0", keys.AddressKindNeither},
		{"g123456789abcdef0123456789abcdef01234567", keys.AddressKindNeither},
	}
	for _, test := range tests {
		got := keys.ClassifyAddress(test.text)
		if got != test.want {
			t.Errorf("ClassifyAddress(%q) = %v, want %v", test.text, got, test.want)
		}
	}
}

func TestTOOT21FeedAddressFormattingAndVerification(t *testing.T) {
	root := toot21MustRoot(t)
	feedKey := toot21MustPublic(t, toot21FeedKey2)
	address, err := keys.NewFeedAddressFromRoot(root, feedKey)
	if err != nil {
		t.Fatalf("NewFeedAddressFromRoot: %v", err)
	}
	formatted, err := keys.FormatFeedAddress(address)
	if err != nil {
		t.Fatalf("FormatFeedAddress: %v", err)
	}
	if formatted != toot21Current {
		t.Fatalf("formatted address = %q, want %q", formatted, toot21Current)
	}
	text, err := address.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}
	if string(text) != formatted {
		t.Fatal("MarshalText did not use canonical text")
	}
	if !address.VerifyRootStatement(root.Bytes()) {
		t.Fatal("address.VerifyRootStatement returned false")
	}
	if !root.VerifyRootStatement(address) {
		t.Fatal("root.VerifyRootStatement returned false")
	}
}

func TestTOOT21ParseFeedAddressReturnsRootAndHint(t *testing.T) {
	address, err := keys.ParseFeedAddress(toot21Current)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys.RootStatementID(toot21MustRoot(t).Bytes()); got != address.RootStatementID() {
		t.Fatalf("RootStatementID(root) = %q, address = %q", got, address.RootStatementID())
	}
	if got := keys.EncodePublicKey(address.FeedKeyHint); got != toot21FeedKey2 {
		t.Fatalf("feed key hint = %q, want %q", got, toot21FeedKey2)
	}
}

func TestTOOT21VerifyRootStatementTextRejectsBadAddress(t *testing.T) {
	root := toot21MustRoot(t).Bytes()
	if keys.VerifyRootStatementText("not a feed address", root) {
		t.Fatal("invalid address text verified")
	}
	if keys.VerifyRootStatementText(toot21Stale[:len(toot21Stale)-1]+"a", root) {
		t.Fatal("address with a bad checksum verified")
	}
}

func TestTOOT21FeedAddressZeroValueIsInvalidText(t *testing.T) {
	var address keys.FeedAddress
	if _, err := address.Text(); !errors.Is(err, keys.ErrFeedKeyHint) {
		t.Fatalf("zero-value Text error = %v, want ErrFeedKeyHint", err)
	}
	if got := address.String(); got != "trumpet feed address <invalid>" {
		t.Fatalf("zero-value String = %q", got)
	}
}

func TestTOOT21RootStatementHashFunctions(t *testing.T) {
	root := toot21MustRoot(t).Bytes()
	hash := keys.RootStatementHash(root)
	if got := keys.RootStatementID(root); got != toot21RootID {
		t.Fatalf("RootStatementID = %q, want %q", got, toot21RootID)
	}
	rootHash := toot21MustRoot(t).RootHash()
	if !bytes.Equal(rootHash[:], hash[:]) {
		t.Fatal("RootHash method disagrees with RootStatementHash")
	}
}

func TestTOOT21FeedAddressWrongRootDoesNotVerify(t *testing.T) {
	address, err := keys.ParseFeedAddress(toot21Current)
	if err != nil {
		t.Fatal(err)
	}
	otherRoot := []byte("a different root statement\n")
	if keys.VerifyRootStatement(address, otherRoot) {
		t.Fatal("different root bytes verified")
	}
	if keys.VerifyRootStatement(address, nil) {
		t.Fatal("nil root bytes verified")
	}
}

func TestTOOT21AddressKindNames(t *testing.T) {
	names := map[keys.AddressKind]string{
		keys.AddressKindNeither:     "neither",
		keys.AddressKindFeedAddress: "feed address",
		keys.AddressKindDatasetID:   "dataset ID",
	}
	for kind, want := range names {
		if got := kind.String(); got != want {
			t.Errorf("AddressKind(%s).String() = %q, want %q", kind, got, want)
		}
	}
}

func TestTOOT21NewFeedAddressDoesNotRequireValidRootEncoding(t *testing.T) {
	// An address commits to bytes. Parsing the root is a separate step, and
	// verification must still reject every byte string that was not committed
	// to. This keeps verification independent of a second parser.
	raw := []byte("not a root statement\n")
	hint := ed25519.PublicKey(bytes.Repeat([]byte{9}, 32))
	address, err := keys.NewFeedAddress(raw, hint)
	if err != nil {
		t.Fatalf("NewFeedAddress: %v", err)
	}
	if !keys.VerifyRootStatement(address, raw) {
		t.Fatal("the exact committed bytes did not verify")
	}
	if keys.VerifyRootStatement(address, []byte("different")) {
		t.Fatal("different bytes verified")
	}
}
