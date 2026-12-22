package index

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

const (
	workedRootID = "l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq"

	workedEntry1 = `trumpet-entry 1
previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=add dataset=0000000000000000000000000000000000000001 name=demo-000001 size=1048576 collection=demo weight=1
signature ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq 5lrmr3vxkhphtlb33lajoqvbrdl6yk7wizof7ar3n2627kiylasjojks3cnmwn6ckyukuhughaqseavi7ln225wtc2kbu7ajremvgcq
`
	workedEntry2 = `trumpet-entry 1
previous=y5bxb25w53vldhcjllitmcu7jowow4jtt2xdlxaksbdbdzqj3wnq kind=add dataset=0000000000000000000000000000000000000002 name=demo-000002 size=2097152 collection=demo weight=2
signature ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq ngki75mhuvi3yhlwc3lrh5o3n5vwfxkvtukfvbgdz77wzplbl45xc2upiloe5chg7vzcrnv6k7m4zsabi7eknriutixueoikpwxnwaa
`
	workedEntry3 = `trumpet-entry 1
previous=ibj62x4w74ab223j55bwp3lzdbixgkp7jp2yru25nuki7o64m2ka kind=retire dataset=0000000000000000000000000000000000000001
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q julzq3vqikv3gebhwamo3ud3oelqao3zai74cbkigcxag6avrpy5mj3pif4k5zseexka3sk26gk57yq6zjjvaettev4ie67ad5h7gaa
`
	workedEntry4 = `trumpet-entry 1
previous=m6cvyvoqomgvdsrvebrrzlspotqpoozwvvuisujvayfdij6kb3la kind=void entry=m6cvyvoqomgvdsrvebrrzlspotqpoozwvvuisujvayfdij6kb3la
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q qp66rmpbksrq3vyosm6uty6qd35c7tk2ne4dcywnuur3iwlqlrwdt5vbhl5b73ttbxmurwcgszkgjfhtb5ehq7bxesme2emtycioycy
`
	workedEntry5 = `trumpet-entry 1
previous=gl2qqsx7wptxfk6fc5qd4yplg6eystspwuevhv3f77erwwz7w7ua kind=delete dataset=0000000000000000000000000000000000000002
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q yf4drxzmkim56iihgwdiru7knbzgtxcceszw6fc7rb2rnx6ytn7hnt74xpqkjevcucunm6hqfv25u5syabw3bqiivdln7udzvxnkgcq
`
	workedEntry6 = `trumpet-entry 1
previous=cijfoe7td6quant7fe4qmc3sl52zllgb523bvmlg4krtcy5bqcsa kind=void entry=cijfoe7td6quant7fe4qmc3sl52zllgb523bvmlg4krtcy5bqcsa
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q ljixoipsq2jl4g6jhjvt35ahlwzo4ehlwn7cp2nhqu7fuufwqbzpz5xt34eh2boqtvsijf5d6x6i5urshrjhoksjy5qnlefqv4hzadq
`
	workedEntry7 = `trumpet-entry 1
previous=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q kind=add dataset=0000000000000000000000000000000000000003 name=demo-000003 size=4096 collection=demo weight=1
signature klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq 6plmbepnrkiyf6zpsfzrukshncg5plti4htxtrhcvx22ohdtn4p4466l2hnrlb6y3hh5r2mxyycalqk64iam2gjyf5omzzi4g3mvaca
`
	workedEntry8 = `trumpet-entry 1
previous=egjsoogi4mxfyopbbwth6nfsyh4cvn2aki3qmxluvwagtxh3tfeq kind=void entry=egjsoogi4mxfyopbbwth6nfsyh4cvn2aki3qmxluvwagtxh3tfeq
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q 7ibzowqdkgozqefy5tmyt2x5gkvnqh4kzhpmfrp2rumd4ao4gsabw2sfpvrotdsciucap4woeq3nw6lhoex6n274mmr3ladutp66ebi
`
	workedEntry9 = `trumpet-entry 1
previous=swilgycsn7sqrj5q4rxs2mnt6htyft3amqxisjo4mhnkfzxml4da kind=delete dataset=0000000000000000000000000000000000000001
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q x67knlsb7qb5qagt5agfj6egn3rlfxbaoyfzrxj63mbjepe3myn7kfnidr6asm52lp7pd2523ck7foliij6e3qcckb2bbsbxd33h4bi
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka vvwrn5r4234mwtywa2obig56theyk5affdejksi6uyqs6ugd2leoapxt76mcpkdxt7ibj776tygobb74ztqhwjlq4txjvufcoyqticy
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a k6vc2bpe5h35ppd4irpg23cpgnfi7sp7xisgm7sxzj4hfxmajqc7hfeedbhj2qus5ywwso5xw7u4p6rk7ndethtgy3e47un5jfl36ca
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa a7sjnglrozrxn7d5y4gyezk6w6dmnsv2lxe3drw4gg3kmlkcooizd4xuc3zr3xg6dwput6zu4nilj3ukcroe3npns5s23eqzxvxh6dy
`
)

var workedEntries = []string{
	workedEntry1,
	workedEntry2,
	workedEntry3,
	workedEntry4,
	workedEntry5,
	workedEntry6,
	workedEntry7,
	workedEntry8,
	workedEntry9,
}

var workedHashes = []string{
	"y5bxb25w53vldhcjllitmcu7jowow4jtt2xdlxaksbdbdzqj3wnq",
	"ibj62x4w74ab223j55bwp3lzdbixgkp7jp2yru25nuki7o64m2ka",
	"m6cvyvoqomgvdsrvebrrzlspotqpoozwvvuisujvayfdij6kb3la",
	"gl2qqsx7wptxfk6fc5qd4yplg6eystspwuevhv3f77erwwz7w7ua",
	"cijfoe7td6quant7fe4qmc3sl52zllgb523bvmlg4krtcy5bqcsa",
	"i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q",
	"egjsoogi4mxfyopbbwth6nfsyh4cvn2aki3qmxluvwagtxh3tfeq",
	"swilgycsn7sqrj5q4rxs2mnt6htyft3amqxisjo4mhnkfzxml4da",
	"ooxxzzkt4gi4mbba2kyp52bij7aydmabrmu3eutfbtne2efiuopa",
}

const (
	feedKey1SeedHex = "de47f5ca547b7aeb646812a368e5182681673e45d19d2f5a1cea1aae9bb7879f"
	feedKey2SeedHex = "c45e76f0e606a8f205e7dc471b16770a3e41db6f000bd4c80821b194b11de034"
	operatorSeedHex = "a9e8dfd6b3bd3baa6e3e1aa46df0d9aae1c64e65748da57be3644985d7cb198f"
	trustee1SeedHex = "1317b193d1915e5a9a77c4c9b572c8cd621c56f5834d2c4a9a7eff5a4937e60e"
	trustee2SeedHex = "9f1c9adc580a096c21b5bc3f3e3f10a5d1365816d59d98a74c007e0676abece5"
	trustee3SeedHex = "13abaf718893359f3c949168ee43ddc14e78700c2833853cc0b4bbf51eef7389"
	feedKey1Public  = "ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq"
	feedKey2Public  = "klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq"
	operatorPublic  = "3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q"
	trustee1Public  = "fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka"
	trustee2Public  = "n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a"
	trustee3Public  = "6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa"
)

func testKey(t *testing.T, seedHex string) keys.Key {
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

func testPublic(t *testing.T, seedHex string) ed25519.PublicKey {
	t.Helper()
	return testKey(t, seedHex).PublicKey()
}

func testSignatureLine(key keys.Key, body string) string {
	signature := keys.Sign(key, []byte(body))
	return "signature " + key.PublicKeyText() + " " + encodeEntryBase32(signature) + "\n"
}

func testEntryWithBody(body string, signers ...keys.Key) string {
	raw := body
	for _, signer := range signers {
		raw += testSignatureLine(signer, body)
	}
	return raw
}

func testBodyForLine(line string) string {
	return entryMagic + "\n" + line + "\n"
}

func parseWorkedEntries(t *testing.T) []Entry {
	t.Helper()
	entries := make([]Entry, len(workedEntries))
	for i, raw := range workedEntries {
		entry, err := ParseEntry([]byte(raw))
		if err != nil {
			t.Fatalf("ParseEntry(entry %d): %v", i+1, err)
		}
		entries[i] = entry
	}
	return entries
}

func TestFixedTestKeys(t *testing.T) {
	for _, test := range []struct {
		seed string
		want string
	}{
		{feedKey1SeedHex, feedKey1Public},
		{feedKey2SeedHex, feedKey2Public},
		{operatorSeedHex, operatorPublic},
		{trustee1SeedHex, trustee1Public},
		{trustee2SeedHex, trustee2Public},
		{trustee3SeedHex, trustee3Public},
	} {
		if got := testKey(t, test.seed).PublicKeyText(); got != test.want {
			t.Errorf("public key = %q, want %q", got, test.want)
		}
	}
}

func TestWorkedLogParsesVerifiesAndReencodes(t *testing.T) {
	entries := parseWorkedEntries(t)
	accepted := []ed25519.PublicKey{
		testPublic(t, feedKey1SeedHex),
		testPublic(t, feedKey2SeedHex),
		testPublic(t, operatorSeedHex),
		testPublic(t, trustee1SeedHex),
		testPublic(t, trustee2SeedHex),
		testPublic(t, trustee3SeedHex),
	}

	wantSigners := [][]ed25519.PublicKey{
		{testPublic(t, feedKey1SeedHex)},
		{testPublic(t, feedKey1SeedHex)},
		{testPublic(t, operatorSeedHex)},
		{testPublic(t, operatorSeedHex)},
		{testPublic(t, operatorSeedHex)},
		{testPublic(t, operatorSeedHex)},
		{testPublic(t, feedKey2SeedHex)},
		{testPublic(t, operatorSeedHex)},
		{
			testPublic(t, operatorSeedHex),
			testPublic(t, trustee1SeedHex),
			testPublic(t, trustee2SeedHex),
			testPublic(t, trustee3SeedHex),
		},
	}

	for i, entry := range entries {
		if err := entry.Validate(); err != nil {
			t.Errorf("entry %d Validate: %v", i+1, err)
		}
		if got := string(entry.Encode()); got != workedEntries[i] {
			t.Errorf("entry %d did not re-encode byte-identically", i+1)
		}
		if got := entry.Hash(); got != workedHashes[i] {
			t.Errorf("entry %d hash = %q, want %q", i+1, got, workedHashes[i])
		}
		if got := entry.BodyLine(); !bytes.Equal(got, []byte(strings.Split(workedEntries[i], "\n")[1])) {
			t.Errorf("entry %d BodyLine = %q", i+1, got)
		}
		gotSigners := entry.ValidSigners(accepted)
		if len(gotSigners) != len(wantSigners[i]) {
			t.Fatalf("entry %d valid signers = %d, want %d", i+1, len(gotSigners), len(wantSigners[i]))
		}
		for j := range gotSigners {
			if !gotSigners[j].Equal(wantSigners[i][j]) {
				t.Errorf("entry %d signer %d = %x, want %x", i+1, j, gotSigners[j], wantSigners[i][j])
			}
		}
	}

	if err := CheckChain(entries, workedRootID); err != nil {
		t.Fatalf("worked chain: %v", err)
	}
	if got := entries[8].Signatures; len(got) != 4 {
		t.Fatalf("emergency erase has %d signature lines, want 4", len(got))
	}
	for i, signature := range entries[8].Signatures {
		if !signature.Verifies() {
			t.Errorf("emergency erase signature %d does not verify: %v", i+1, signature.Err)
		}
	}
}

func TestConstructedEntriesMatchWorkedBytes(t *testing.T) {
	feedKey := testKey(t, feedKey1SeedHex)
	operator := testKey(t, operatorSeedHex)

	for _, test := range []struct {
		name string
		got  Entry
		want string
	}{
		{
			name: "add",
			got: mustEntry(t, func() (Entry, error) {
				return NewAdd(workedRootID, "0000000000000000000000000000000000000001", "demo-000001", 1048576, "demo", 1, feedKey)
			}),
			want: workedEntry1,
		},
		{
			name: "retire",
			got: mustEntry(t, func() (Entry, error) {
				return NewRetire(workedHashes[1], "0000000000000000000000000000000000000001", operator)
			}),
			want: workedEntry3,
		},
		{
			name: "void",
			got: mustEntry(t, func() (Entry, error) {
				return NewVoid(workedHashes[2], workedHashes[2], operator)
			}),
			want: workedEntry4,
		},
		{
			name: "delete",
			got: mustEntry(t, func() (Entry, error) {
				return NewDelete(workedHashes[3], "0000000000000000000000000000000000000002", operator)
			}),
			want: workedEntry5,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := string(test.got.Encode()); got != test.want {
				t.Fatalf("constructed entry bytes:\n%s\nwant:\n%s", got, test.want)
			}
		})
	}
}

func mustEntry(t *testing.T, build func() (Entry, error)) Entry {
	t.Helper()
	entry, err := build()
	if err != nil {
		t.Fatalf("construct entry: %v", err)
	}
	return entry
}

func TestEncodingIsDeterministicAndDoesNotMutate(t *testing.T) {
	unsigned, err := NewAdd(
		workedRootID,
		"0000000000000000000000000000000000000001",
		"demo-000001",
		1048576,
		"demo",
		1,
	)
	if err != nil {
		t.Fatalf("NewAdd: %v", err)
	}
	feedKey := testKey(t, feedKey1SeedHex)
	first, err := unsigned.Sign(feedKey)
	if err != nil {
		t.Fatalf("Sign first: %v", err)
	}
	second, err := unsigned.Sign(feedKey)
	if err != nil {
		t.Fatalf("Sign second: %v", err)
	}
	if !bytes.Equal(first.Encode(), second.Encode()) {
		t.Fatal("signing the same entry twice produced different bytes")
	}
	if len(unsigned.Signatures) != 0 {
		t.Fatal("Sign mutated the unsigned entry")
	}
	if bytes.Equal(unsigned.Encode(), first.Encode()) {
		t.Fatal("signed encoding equals unsigned encoding")
	}
	if !bytes.Equal(first.Encode(), first.Encode()) {
		t.Fatal("encoding the same entry twice differs")
	}
	if len(first.Signatures) != 1 {
		t.Fatalf("signed entry has %d signatures, want 1", len(first.Signatures))
	}
}

func TestParseEntryAcceptsBodyLine(t *testing.T) {
	line := strings.Split(workedEntry1, "\n")[1]
	entry, err := ParseEntry([]byte(line))
	if err != nil {
		t.Fatalf("ParseEntry(body line): %v", err)
	}
	if got := string(entry.EncodeBody()); got != entryMagic+"\n"+line+"\n" {
		t.Fatalf("body = %q, want magic and original line", got)
	}
	if entry.Hash() != workedHashes[0] {
		t.Fatalf("hash = %q, want %q", entry.Hash(), workedHashes[0])
	}
	if len(entry.Signatures) != 0 {
		t.Fatalf("body-only entry has %d signatures, want 0", len(entry.Signatures))
	}
}

func TestUnknownFieldIsPreservedAndVerified(t *testing.T) {
	entry, err := ParseEntry([]byte(workedEntry1))
	if err != nil {
		t.Fatal(err)
	}
	body := string(entry.EncodeBody())
	body = body[:len(body)-1] + " future=abc\n"
	raw := testEntryWithBody(body, testKey(t, feedKey1SeedHex))

	parsed, err := ParseEntry([]byte(raw))
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if err := parsed.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got := string(parsed.Encode()); got != raw {
		t.Fatal("unknown field was not preserved byte-for-byte")
	}
	if got := parsed.Hash(); got != HashBody([]byte(body)) {
		t.Fatalf("hash = %q, want hash of exact body %q", got, HashBody([]byte(body)))
	}
	extra := parsed.UnknownFields()
	if len(extra) != 1 || extra[0].Name != "future" || extra[0].Value != "abc" {
		t.Fatalf("UnknownFields = %#v, want future=abc", extra)
	}
	if got := parsed.ValidSigners([]ed25519.PublicKey{testPublic(t, feedKey1SeedHex)}); len(got) != 1 {
		t.Fatalf("valid signers = %d, want 1", len(got))
	}
}

func TestUnknownKindIsCarriedAndFlagged(t *testing.T) {
	body := testBodyForLine("previous=" + workedRootID + " kind=future-kind foo=bar")
	raw := testEntryWithBody(body, testKey(t, operatorSeedHex))
	entry, err := ParseEntry([]byte(raw))
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if !entry.UnknownKind || !entry.Unknown {
		t.Fatal("unknown kind was not flagged")
	}
	if entry.Kind != KindUnknown {
		t.Fatalf("Kind = %q, want %q", entry.Kind, KindUnknown)
	}
	if entry.RawKind != "future-kind" {
		t.Fatalf("RawKind = %q, want future-kind", entry.RawKind)
	}
	if !errors.Is(entry.Validate(), ErrUnknownKind) {
		t.Fatalf("Validate error = %v, want ErrUnknownKind", entry.Validate())
	}
	if got := string(entry.Encode()); got != raw {
		t.Fatal("unknown kind was not carried byte-for-byte")
	}
	if got := entry.Hash(); got != HashBody([]byte(body)) {
		t.Fatalf("hash = %q, want %q", got, HashBody([]byte(body)))
	}
	if got := entry.ValidSigners([]ed25519.PublicKey{testPublic(t, operatorSeedHex)}); len(got) != 1 {
		t.Fatalf("valid signers = %d, want 1", len(got))
	}
	if err := CheckChain([]Entry{entry}, workedRootID); err != nil {
		t.Fatalf("chain through unknown kind: %v", err)
	}
}

func TestChangedByteBreaksSignatureAndChain(t *testing.T) {
	entries := parseWorkedEntries(t)
	changedRaw := bytes.Replace(
		[]byte(workedEntries[0]),
		[]byte("size=1048576"),
		[]byte("size=1048577"),
		1,
	)
	changed, err := ParseEntry(changedRaw)
	if err != nil {
		t.Fatalf("ParseEntry changed entry: %v", err)
	}
	if err := changed.Validate(); err != nil {
		t.Fatalf("changed entry validation: %v", err)
	}
	if got := changed.ValidSigners([]ed25519.PublicKey{testPublic(t, feedKey1SeedHex)}); len(got) != 0 {
		t.Fatal("changed body still has a valid signature")
	}
	entries[0] = changed
	err = CheckChain(entries, workedRootID)
	var chainErr *ChainError
	if !errors.As(err, &chainErr) {
		t.Fatalf("CheckChain error = %v, want ChainError", err)
	}
	if chainErr.Position != 2 || chainErr.Index != 1 {
		t.Fatalf("chain break position = %d (index %d), want 2", chainErr.Position, chainErr.Index)
	}
	if chainErr.Expected != changed.Hash() {
		t.Fatalf("chain break expected hash = %q, want changed hash %q", chainErr.Expected, changed.Hash())
	}
	if got := FirstChainBreak(entries, workedRootID); got != 2 {
		t.Fatalf("FirstChainBreak = %d, want 2", got)
	}
}

func TestChainDetectsSwapDropAndInsert(t *testing.T) {
	base := parseWorkedEntries(t)
	clone := func() []Entry { return append([]Entry(nil), base...) }

	swapped := clone()
	swapped[0], swapped[1] = swapped[1], swapped[0]

	dropped := clone()
	dropped = append(dropped[:1], dropped[2:]...)

	inserted := clone()
	inserted = append(inserted, Entry{})
	copy(inserted[2:], inserted[1:])
	inserted[1] = base[0]

	for _, test := range []struct {
		name     string
		entries  []Entry
		position int
	}{
		{"swapped", swapped, 1},
		{"dropped", dropped, 2},
		{"inserted", inserted, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := FirstChainBreak(test.entries, workedRootID); got != test.position {
				t.Fatalf("FirstChainBreak = %d, want %d", got, test.position)
			}
			var chainErr *ChainError
			if err := CheckChain(test.entries, workedRootID); !errors.As(err, &chainErr) {
				t.Fatalf("CheckChain error = %v, want ChainError", err)
			}
		})
	}
}

func TestCoSignedEntryReportsBothSigners(t *testing.T) {
	unsigned, err := NewDelete(workedRootID, "0000000000000000000000000000000000000001")
	if err != nil {
		t.Fatalf("NewDelete: %v", err)
	}
	operator := testKey(t, operatorSeedHex)
	trustee := testKey(t, trustee1SeedHex)

	signed, err := unsigned.Sign(operator)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	coSigned, err := signed.AddSignature(trustee)
	if err != nil {
		t.Fatalf("AddSignature: %v", err)
	}
	if len(unsigned.Signatures) != 0 || len(signed.Signatures) != 1 {
		t.Fatal("AddSignature mutated an earlier entry value")
	}
	if len(coSigned.Signatures) != 2 {
		t.Fatalf("co-signed entry has %d signatures, want 2", len(coSigned.Signatures))
	}
	accepted := []ed25519.PublicKey{operator.PublicKey(), trustee.PublicKey(), testPublic(t, feedKey1SeedHex)}
	signers := coSigned.ValidSigners(accepted)
	if len(signers) != 2 {
		t.Fatalf("valid signers = %d, want 2", len(signers))
	}
	if !signers[0].Equal(operator.PublicKey()) || !signers[1].Equal(trustee.PublicKey()) {
		t.Fatalf("signers = %x, %x; want operator and trustee", signers[0], signers[1])
	}
	if coSigned.Hash() != signed.Hash() {
		t.Fatal("co-signature changed the entry hash")
	}
}

func TestValidationFailuresNameField(t *testing.T) {
	validDataset := "0000000000000000000000000000000000000001"
	base := "previous=" + workedRootID + " kind=add dataset=" + validDataset +
		" name=demo-000001 size=1048576 collection=demo weight=1"

	for _, test := range []struct {
		name  string
		line  string
		field string
		want  error
	}{
		{
			name:  "dataset length",
			line:  strings.Replace(base, validDataset, "000000000000000000000000000000000000001", 1),
			field: "dataset",
			want:  ErrDatasetIDLength,
		},
		{
			name:  "dataset characters",
			line:  strings.Replace(base, validDataset, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", 1),
			field: "dataset",
			want:  ErrDatasetIDEncoding,
		},
		{
			name:  "negative size",
			line:  strings.Replace(base, "size=1048576", "size=-1", 1),
			field: "size",
			want:  ErrInvalidSize,
		},
		{
			name:  "zero size",
			line:  strings.Replace(base, "size=1048576", "size=0", 1),
			field: "size",
			want:  ErrInvalidSize,
		},
		{
			name:  "size above cap",
			line:  strings.Replace(base, "size=1048576", "size=10000000001", 1),
			field: "size",
			want:  ErrInvalidSize,
		},
		{
			name:  "size leading zero",
			line:  strings.Replace(base, "size=1048576", "size=01048576", 1),
			field: "size",
			want:  ErrInvalidSize,
		},
		{
			name:  "zero weight",
			line:  strings.Replace(base, "weight=1", "weight=0", 1),
			field: "weight",
			want:  ErrInvalidWeight,
		},
		{
			name:  "negative weight",
			line:  strings.Replace(base, "weight=1", "weight=-1", 1),
			field: "weight",
			want:  ErrInvalidWeight,
		},
		{
			name:  "weight above range",
			line:  strings.Replace(base, "weight=1", "weight=1000001", 1),
			field: "weight",
			want:  ErrInvalidWeight,
		},
		{
			name:  "weight leading zero",
			line:  strings.Replace(base, "weight=1", "weight=01", 1),
			field: "weight",
			want:  ErrInvalidWeight,
		},
		{
			name:  "collection slash",
			line:  strings.Replace(strings.Replace(base, "name=demo-000001", "name=bad/name-000001", 1), "collection=demo", "collection=bad/name", 1),
			field: "collection",
			want:  ErrInvalidCollection,
		},
		{
			name:  "collection backslash",
			line:  strings.Replace(strings.Replace(base, "name=demo-000001", "name=bad\\name-000001", 1), "collection=demo", "collection=bad\\name", 1),
			field: "collection",
			want:  ErrInvalidCollection,
		},
		{
			name:  "collection dot",
			line:  strings.Replace(strings.Replace(base, "name=demo-000001", "name=.-000001", 1), "collection=demo", "collection=.", 1),
			field: "collection",
			want:  ErrInvalidCollection,
		},
		{
			name:  "collection too long",
			line:  strings.Replace(strings.Replace(base, "name=demo-000001", "name="+strings.Repeat("a", 249)+"-000001", 1), "collection=demo", "collection="+strings.Repeat("a", 249), 1),
			field: "collection",
			want:  ErrInvalidCollection,
		},
		{
			name:  "name does not match collection",
			line:  strings.Replace(base, "name=demo-000001", "name=other-000001", 1),
			field: "name",
			want:  ErrInvalidName,
		},
		{
			name:  "name zero sequence",
			line:  strings.Replace(base, "name=demo-000001", "name=demo-000000", 1),
			field: "name",
			want:  ErrInvalidName,
		},
		{
			name:  "previous hash",
			line:  strings.Replace(base, "previous="+workedRootID, "previous=abc", 1),
			field: "previous",
			want:  ErrInvalidEntryHash,
		},
		{
			name:  "void target",
			line:  "previous=" + workedRootID + " kind=void entry=abc",
			field: "entry",
			want:  ErrInvalidEntryHash,
		},
		{
			name:  "missing weight",
			line:  "previous=" + workedRootID + " kind=add dataset=" + validDataset + " name=demo-000001 size=1048576 collection=demo",
			field: "weight",
			want:  ErrMissingField,
		},
		{
			name:  "known fields out of order",
			line:  "previous=" + workedRootID + " kind=add dataset=" + validDataset + " name=demo-000001 size=1048576 weight=1 collection=demo",
			field: "collection",
			want:  ErrFieldOrder,
		},
		{
			name:  "repeated field",
			line:  "previous=" + workedRootID + " kind=delete dataset=" + validDataset + " dataset=" + validDataset,
			field: "dataset",
			want:  ErrDuplicateField,
		},
		{
			name:  "unknown field before known fields",
			line:  "previous=" + workedRootID + " kind=add dataset=" + validDataset + " future=x name=demo-000001 size=1048576 collection=demo weight=1",
			field: "future",
			want:  ErrFieldOrder,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := testBodyForLine(test.line)
			raw := testEntryWithBody(body, testKey(t, feedKey1SeedHex))
			entry, err := ParseEntry([]byte(raw))
			if err != nil {
				t.Fatalf("ParseEntry: %v", err)
			}
			err = entry.Validate()
			if err == nil {
				t.Fatal("Validate succeeded, want failure")
			}
			if !strings.Contains(err.Error(), test.field) {
				t.Errorf("error %q does not name field %q", err, test.field)
			}
			if !errors.Is(err, test.want) {
				t.Errorf("error = %v, want errors.Is %v", err, test.want)
			}
		})
	}
}

func TestLineAndSignatureLimits(t *testing.T) {
	validDataset := "0000000000000000000000000000000000000001"
	longBody := testBodyForLine("previous=" + workedRootID + " kind=add dataset=" + validDataset +
		" name=demo-000001 size=1048576 collection=demo weight=1 future=" + strings.Repeat("x", MaxBodyLineBytes))
	if _, err := ParseEntry([]byte(longBody)); !errors.Is(err, ErrBodyLineTooLong) {
		t.Fatalf("long body error = %v, want ErrBodyLineTooLong", err)
	}

	body := testBodyForLine("previous=" + workedRootID + " kind=delete dataset=" + validDataset)
	one := testSignatureLine(testKey(t, operatorSeedHex), body)
	raw := body + strings.Repeat(one, MaxSignatureLines+1)
	entry, err := ParseEntry([]byte(raw))
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if !errors.Is(entry.Validate(), ErrTooManySignatures) {
		t.Fatalf("Validate error = %v, want ErrTooManySignatures", entry.Validate())
	}

	unsigned, err := ParseBodyLine([]byte("previous=" + workedRootID + " kind=delete dataset=" + validDataset))
	if err != nil {
		t.Fatalf("ParseBodyLine: %v", err)
	}
	if !errors.Is(unsigned.Validate(), ErrNoSignatures) {
		t.Fatalf("Validate error = %v, want ErrNoSignatures", unsigned.Validate())
	}
}

func TestDuplicateSignerCountsOnce(t *testing.T) {
	if _, err := ParseEntry([]byte(workedEntry1)); err != nil {
		t.Fatal(err)
	}
	raw := strings.TrimSuffix(workedEntry1, "\n") + "\n" + strings.TrimSpace(strings.Split(workedEntry1, "\n")[2]) + "\n"
	parsed, err := ParseEntry([]byte(raw))
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if len(parsed.Signatures) != 2 {
		t.Fatalf("signatures = %d, want 2", len(parsed.Signatures))
	}
	if !parsed.Signatures[1].Duplicate {
		t.Fatal("second signature by the same key was not marked duplicate")
	}
	accepted := []ed25519.PublicKey{testPublic(t, feedKey1SeedHex)}
	if got := parsed.ValidSigners(accepted); len(got) != 1 {
		t.Fatalf("valid signers = %d, want 1", len(got))
	}
}

func TestMalformedSignatureLineIsCarriedNotMalformed(t *testing.T) {
	validDataset := "0000000000000000000000000000000000000001"
	body := testBodyForLine("previous=" + workedRootID + " kind=delete dataset=" + validDataset)
	raw := body + "signature broken\n"
	entry, err := ParseEntry([]byte(raw))
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if err := entry.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(entry.Signatures) != 1 || !errors.Is(entry.Signatures[0].Err, ErrSignatureFormat) {
		t.Fatalf("signature = %#v, want ErrSignatureFormat", entry.Signatures)
	}
	if got := string(entry.Encode()); got != raw {
		t.Fatal("malformed signature line was not preserved")
	}
	if got := entry.ValidSigners([]ed25519.PublicKey{testPublic(t, operatorSeedHex)}); len(got) != 0 {
		t.Fatal("malformed signature counted as a signer")
	}
}

func TestBadSignatureDoesNotCountButEntryStaysParseable(t *testing.T) {
	raw := []byte(workedEntry1)
	// Change one signature byte while keeping canonical base32.
	position := bytes.LastIndex(raw, []byte("5lrmr3"))
	if position < 0 {
		t.Fatal("signature not found")
	}
	if raw[position] == '5' {
		raw[position] = '6'
	} else {
		raw[position] = '5'
	}
	entry, err := ParseEntry(raw)
	if err != nil {
		t.Fatalf("ParseEntry: %v", err)
	}
	if err := entry.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got := entry.ValidSigners([]ed25519.PublicKey{testPublic(t, feedKey1SeedHex)}); len(got) != 0 {
		t.Fatal("bad signature counted as a signer")
	}
	if len(entry.Signatures) != 1 || !errors.Is(entry.Signatures[0].Err, ErrInvalidSignature) {
		t.Fatalf("signature error = %v, want ErrInvalidSignature", entry.Signatures[0].Err)
	}
}
