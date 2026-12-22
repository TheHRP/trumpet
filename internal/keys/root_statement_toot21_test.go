package keys_test

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	toot21RootStatement = "trumpet-root 1\n" +
		"trustee=fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka trustee=n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a trustee=6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa trustee=qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta trustee=btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq operator=3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q class=open policy=5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga\n"
	toot21PolicyHash = "5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga"
	toot21RootID     = "l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq"
	toot21FeedKey1   = "ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq"
	toot21FeedKey2   = "klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq"
	toot21Current    = "trumpet1-bxrk64jbz77hs0jvw7m61v2z442adrc503k8xd6rnbz7kbpqf5qn5p9gav0spj50x854smkfkvqzx3bva7jzmp0gxjz7cvrx53xcswr-tb5fxx8"
	toot21Stale      = "trumpet1-bxrk64jbz77hs0jvw7m61v2z442adrc503k8xd6rnbz7kbpqf5qqav2ayhpnvx6qk8frf6hpbyf6e81cdgc06rwbrhhc3fy4dp2k968-zzek7mr"
)

var toot21TrusteeTexts = []string{
	"fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka",
	"n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a",
	"6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa",
	"qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta",
	"btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq",
}

func toot21MustPublic(t *testing.T, text string) ed25519.PublicKey {
	t.Helper()
	public, err := keys.ParsePublicKey(text)
	if err != nil {
		t.Fatalf("ParsePublicKey(%q): %v", text, err)
	}
	return public
}

func toot21MustTrustees(t *testing.T) []ed25519.PublicKey {
	t.Helper()
	trustees := make([]ed25519.PublicKey, keys.RootTrusteeCount)
	for i, text := range toot21TrusteeTexts {
		trustees[i] = toot21MustPublic(t, text)
	}
	return trustees
}

func toot21MustRoot(t *testing.T) keys.RootStatement {
	t.Helper()
	root, err := keys.NewRootStatement(
		toot21MustTrustees(t),
		toot21MustPublic(t, operatorPublic),
		"open",
		decodeBase32(t, toot21PolicyHash),
	)
	if err != nil {
		t.Fatalf("NewRootStatement: %v", err)
	}
	return root
}

func TestTOOT21RootStatementVector(t *testing.T) {
	root := toot21MustRoot(t)

	if got := len(root.Bytes()); got != 453 {
		t.Fatalf("root statement is %d bytes, want 453", got)
	}
	if got := string(root.Bytes()); got != toot21RootStatement {
		t.Fatalf("root statement bytes:\n%s\nwant:\n%s", got, toot21RootStatement)
	}
	if got := root.Version; got != keys.RootStatementVersion {
		t.Fatalf("Version = %d, want %d", got, keys.RootStatementVersion)
	}
	if got := root.StatementID(); got != toot21RootID {
		t.Fatalf("StatementID = %q, want %q", got, toot21RootID)
	}
	if got := root.PolicyHashText(); got != toot21PolicyHash {
		t.Fatalf("PolicyHashText = %q, want %q", got, toot21PolicyHash)
	}
	if got := root.Class; got != "open" {
		t.Fatalf("Class = %q, want open", got)
	}
	if !bytes.Equal(root.OperatorKey, toot21MustPublic(t, operatorPublic)) {
		t.Fatal("operator key differs from the worked vector")
	}
	for i, want := range toot21TrusteeTexts {
		if got := keys.EncodePublicKey(root.TrusteeKeys[i]); got != want {
			t.Errorf("trustee %d = %q, want %q", i+1, got, want)
		}
	}

	parsed, err := keys.ParseRootStatement(root.Bytes())
	if err != nil {
		t.Fatalf("ParseRootStatement: %v", err)
	}
	if !bytes.Equal(parsed.Bytes(), root.Bytes()) {
		t.Fatal("parse and encode did not preserve the exact root bytes")
	}
	if parsed.StatementID() != toot21RootID {
		t.Fatalf("parsed StatementID = %q, want %q", parsed.StatementID(), toot21RootID)
	}
}

func TestTOOT21RootStatementValidation(t *testing.T) {
	trustees := toot21MustTrustees(t)
	operator := toot21MustPublic(t, operatorPublic)
	policyHash := decodeBase32(t, toot21PolicyHash)
	sixth := toot21MustPublic(t, "3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq")

	tests := []struct {
		name     string
		trustees []ed25519.PublicKey
		operator ed25519.PublicKey
		class    string
		policy   []byte
		want     error
	}{
		{
			name:     "four trustees",
			trustees: trustees[:4],
			operator: operator,
			class:    "open",
			policy:   policyHash,
			want:     keys.ErrRootTrusteeCount,
		},
		{
			name:     "six trustees",
			trustees: append(append([]ed25519.PublicKey(nil), trustees...), sixth),
			operator: operator,
			class:    "open",
			policy:   policyHash,
			want:     keys.ErrRootTrusteeCount,
		},
		{
			name: "duplicate trustee",
			trustees: func() []ed25519.PublicKey {
				keys := append([]ed25519.PublicKey(nil), trustees...)
				keys[4] = keys[0]
				return keys
			}(),
			operator: operator,
			class:    "open",
			policy:   policyHash,
			want:     keys.ErrRootDuplicateTrustee,
		},
		{
			name:     "operator is trustee",
			trustees: trustees,
			operator: trustees[2],
			class:    "open",
			policy:   policyHash,
			want:     keys.ErrRootOperatorMatchesTrustee,
		},
		{
			name:     "short trustee key",
			trustees: append(append([]ed25519.PublicKey(nil), trustees[:4]...), ed25519.PublicKey(make([]byte, 31))),
			operator: operator,
			class:    "open",
			policy:   policyHash,
			want:     keys.ErrRootTrusteeKey,
		},
		{
			name:     "short operator key",
			trustees: trustees,
			operator: ed25519.PublicKey(make([]byte, 31)),
			class:    "open",
			policy:   policyHash,
			want:     keys.ErrRootOperatorKey,
		},
		{
			name:     "empty class",
			trustees: trustees,
			operator: operator,
			class:    "",
			policy:   policyHash,
			want:     keys.ErrRootClassEmpty,
		},
		{
			name:     "short policy hash",
			trustees: trustees,
			operator: operator,
			class:    "open",
			policy:   policyHash[:31],
			want:     keys.ErrRootPolicyHashLength,
		},
		{
			name:     "long policy hash",
			trustees: trustees,
			operator: operator,
			class:    "open",
			policy:   append(append([]byte(nil), policyHash...), 0),
			want:     keys.ErrRootPolicyHashLength,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := keys.NewRootStatement(test.trustees, test.operator, test.class, test.policy)
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestTOOT21RootStatementClassGrammar(t *testing.T) {
	invalid := []string{
		"Open",
		"-open",
		"1open",
		"open_now",
		"open now",
		"open=now",
		"opén",
		"a" + strings.Repeat("b", 32),
	}
	for _, class := range invalid {
		t.Run(class, func(t *testing.T) {
			if _, err := keys.NewRootStatement(toot21MustTrustees(t), toot21MustPublic(t, operatorPublic), class, decodeBase32(t, toot21PolicyHash)); !errors.Is(err, keys.ErrRootClassInvalid) {
				t.Fatalf("class %q: error = %v, want ErrRootClassInvalid", class, err)
			}
		})
	}

	valid := []string{"open", "a", "a-b", "a0", "a" + strings.Repeat("b", 31)}
	for _, class := range valid {
		t.Run("valid_"+class, func(t *testing.T) {
			if _, err := keys.NewRootStatement(toot21MustTrustees(t), toot21MustPublic(t, operatorPublic), class, decodeBase32(t, toot21PolicyHash)); err != nil {
				t.Fatalf("class %q: unexpected error: %v", class, err)
			}
		})
	}
}

func TestTOOT21ParseRootStatementRejectsWrongTrusteeCount(t *testing.T) {
	lines := strings.Split(strings.TrimSuffix(toot21RootStatement, "\n"), "\n")
	body := lines[1]

	fourTrustees := strings.Replace(body, " trustee="+toot21TrusteeTexts[4], "", 1)
	if _, err := keys.ParseRootStatement([]byte("trumpet-root 1\n" + fourTrustees + "\n")); !errors.Is(err, keys.ErrRootTrusteeCount) {
		t.Fatalf("four trustees: error = %v, want ErrRootTrusteeCount", err)
	}

	sixTrustees := body + " trustee=3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq"
	if _, err := keys.ParseRootStatement([]byte("trumpet-root 1\n" + sixTrustees + "\n")); !errors.Is(err, keys.ErrRootTrusteeCount) {
		t.Fatalf("six trustees: error = %v, want ErrRootTrusteeCount", err)
	}
}

func TestTOOT21ParseRootStatementRejectsDuplicateKeys(t *testing.T) {
	lines := strings.Split(strings.TrimSuffix(toot21RootStatement, "\n"), "\n")
	body := lines[1]
	duplicateTrustee := strings.Replace(body, "trustee="+toot21TrusteeTexts[4], "trustee="+toot21TrusteeTexts[0], 1)
	if _, err := keys.ParseRootStatement([]byte("trumpet-root 1\n" + duplicateTrustee + "\n")); !errors.Is(err, keys.ErrRootDuplicateTrustee) {
		t.Fatalf("duplicate trustee: error = %v, want ErrRootDuplicateTrustee", err)
	}
	operatorIsTrustee := strings.Replace(body, "operator="+operatorPublic, "operator="+toot21TrusteeTexts[0], 1)
	if _, err := keys.ParseRootStatement([]byte("trumpet-root 1\n" + operatorIsTrustee + "\n")); !errors.Is(err, keys.ErrRootOperatorMatchesTrustee) {
		t.Fatalf("operator is trustee: error = %v, want ErrRootOperatorMatchesTrustee", err)
	}
}

func TestTOOT21ParseRootStatementPreservesUnknownFields(t *testing.T) {
	data := []byte(strings.TrimSuffix(toot21RootStatement, "\n") + " future-field=abc123 another=v1\n")
	root, err := keys.ParseRootStatement(data)
	if err != nil {
		t.Fatalf("ParseRootStatement: %v", err)
	}
	if !bytes.Equal(root.Bytes(), data) {
		t.Fatalf("unknown fields were not preserved:\n%s\nwant:\n%s", root.Bytes(), data)
	}
	encoded := root.Encode()
	if !bytes.Equal(encoded, data) {
		t.Fatal("Encode changed unknown fields")
	}
	if root.StatementID() != keys.RootStatementID(data) {
		t.Fatal("StatementID does not hash the original bytes")
	}
	address, err := keys.NewFeedAddress(data, toot21MustPublic(t, toot21FeedKey2))
	if err != nil {
		t.Fatalf("NewFeedAddress: %v", err)
	}
	if !keys.VerifyRootStatement(address, data) {
		t.Fatal("root bytes with unknown fields did not verify against the address")
	}
	if !keys.VerifyRootStatementText(address.String(), data) {
		t.Fatal("root bytes with unknown fields did not verify against the address text")
	}
	if !root.VerifyRootStatement(address) {
		t.Fatal("parsed root did not verify against the address")
	}
}

func TestTOOT21ParseRootStatementRejectsMalformedFields(t *testing.T) {
	body := strings.Split(strings.TrimSuffix(toot21RootStatement, "\n"), "\n")[1]
	tests := map[string]string{
		"no final LF":       strings.TrimSuffix(toot21RootStatement, "\n"),
		"extra line":        toot21RootStatement + "\n",
		"CRLF":              strings.ReplaceAll(toot21RootStatement, "\n", "\r\n"),
		"wrong version":     "trumpet-root 2\n" + body + "\n",
		"wrong magic":       "trumpet-statement 1\n" + body + "\n",
		"unknown before":    "trumpet-root 1\nfuture=x " + body + "\n",
		"duplicate unknown": "trumpet-root 1\n" + body + " future=x future=y\n",
		"known after":       "trumpet-root 1\n" + body + " operator=" + operatorPublic + "\n",
		"bad policy hash":   "trumpet-root 1\n" + strings.Replace(body, toot21PolicyHash, "!", 1) + "\n",
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := keys.ParseRootStatement([]byte(data)); err == nil {
				t.Fatal("ParseRootStatement accepted malformed input")
			}
		})
	}
}

func TestTOOT21ChangedRootBytesDoNotMatchOldAddress(t *testing.T) {
	root := toot21MustRoot(t)
	feedKey := toot21MustPublic(t, toot21FeedKey2)
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey)
	if err != nil {
		t.Fatalf("NewFeedAddress: %v", err)
	}
	if !keys.VerifyRootStatement(address, root.Bytes()) {
		t.Fatal("the unchanged root does not verify")
	}
	if !keys.VerifyRootStatementText(toot21Current, root.Bytes()) {
		t.Fatal("the worked-vector address does not verify the worked-vector root")
	}

	for i := range root.Bytes() {
		changed := append([]byte(nil), root.Bytes()...)
		changed[i] ^= 1
		if keys.VerifyRootStatement(address, changed) {
			t.Fatalf("root with byte %d changed still verifies against the old address", i)
		}
		changedAddress, err := keys.NewFeedAddress(changed, feedKey)
		if err != nil {
			t.Fatal(err)
		}
		if changedAddress.SameFeed(address) {
			t.Fatalf("root with byte %d changed kept the same feed identity", i)
		}
	}

	appended := append(append([]byte(nil), root.Bytes()...), '\n')
	if keys.VerifyRootStatement(address, appended) {
		t.Fatal("an appended byte did not change verification")
	}
	truncated := root.Bytes()[:len(root.Bytes())-1]
	if keys.VerifyRootStatement(address, truncated) {
		t.Fatal("a removed byte did not change verification")
	}
}
