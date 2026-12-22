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
	toot22FeedID    = "l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq"
	toot22FeedKey1  = "ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq"
	toot22FeedKey2  = "klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq"
	toot22After     = "i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q"
	toot22Operator1 = "3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q"
	toot22Operator2 = "vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla"
	toot22Trustee6  = "3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq"

	toot22Seq1 = "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=1 previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=new-feed-key feed-key=ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq\n" +
		"signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q 3gnvfev3hqhzlfey6z4tv6g3gkcaktmkxpnyf76hfk2sainaia7o54b5v46y3rih76kqq3lhxubxweytig3uo6ngfk7cjgw5r7llqdq\n"
	toot22Seq1ID = "x4i32lllmqpogmz2pbrwmr732dhxjlfikhn74qbojplu5pdl5e6a"

	toot22Seq2 = "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=2 previous=x4i32lllmqpogmz2pbrwmr732dhxjlfikhn74qbojplu5pdl5e6a kind=new-trustee trustee=3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq replaces=btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq\n" +
		"signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka 2w7wux3wnij3326a6uhgli2qjrijkpdjjuuw4654kxc2en7dhwfwaca2qd2flnw2wc3ljqeaicp3laxpqujvkiynltcbq5qkyu2doci\n" +
		"signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a lnchaoppk5g6xiz6zusd4hohxod2prbmit7imdcvbx6ozdpr5qjyupltuvocwcwmbwenbjlnwrubtwrndtub4ye4yrfkkiriev2cocq\n" +
		"signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa yffo2b6ma274vw4goodljixawshvar2oe4ny5f6wzcp5qkt3lmw7h55vwwo5crgnkdhe5djn73g6hfuqycdufsayzpdzov3w4n63qdq\n"
	toot22Seq2ID = "iinj23mpyhtarxzq6dodfgg24e5hxgu4diyw5emrgd2x3gja2d2q"

	toot22Seq3 = "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=iinj23mpyhtarxzq6dodfgg24e5hxgu4diyw5emrgd2x3gja2d2q kind=new-operator-key operator=vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla activation=immediate\n" +
		"signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka f5btxwfioyvpik4khlnfzqrsyuirzc3wj4zzqrjft7mn5yvdlmbhtsaie7zvtt3irqfmprrywgk5n7n7hnp4r7lqvfgnzabjrekvgcq\n" +
		"signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a agzsor65wuocbelvoi7dlgqab3x35axo246lbyx6rhtuliamh3hdremej4gqbrazqerd52wfrk2efn7zlxmuv3icfblsnyupcgsaody\n" +
		"signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa nimcyw6i74xeiqelsdkqdjxm2owsdqajel7nyylk5to2uqilc777hpqe3ndrrvlo5pmdgnhrfuyxwvoawkdhtz4g5m7erle2flil4ay\n" +
		"signature qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta o2pqof234p5zgt6i7imh5h5cehzvg5j22tfm66lwmnf6bkerlv67l33lx24t3rdm3d2vflxysnzypee67iasatou5j42z3he6d2fkdi\n"
	toot22Seq3ID = "yukjvkjk446swxvwazf4kdiil46ztyii7fpdqr3oezassbqo4osa"

	toot22Seq4 = "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=4 previous=yukjvkjk446swxvwazf4kdiil46ztyii7fpdqr3oezassbqo4osa kind=new-feed-key feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q\n" +
		"signature vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla gngq5ezpwxw3vtrbigvxe5ktbmeb5jfsbhgqcxe2kehghkob5yj6jjt4tvijadvil4vpsnk4dv4mwa3n3smacedsyjnu3kxcmbguiaq\n"
	toot22Seq4ID = "kg6pkouk6ujjagduia5tf57mirtm4ulzuvyg5edcpsg2x4uxxy3q"
)

var toot22SeedHex = map[string]string{
	"trustee1":  "1317b193d1915e5a9a77c4c9b572c8cd621c56f5834d2c4a9a7eff5a4937e60e",
	"trustee2":  "9f1c9adc580a096c21b5bc3f3e3f10a5d1365816d59d98a74c007e0676abece5",
	"trustee3":  "13abaf718893359f3c949168ee43ddc14e78700c2833853cc0b4bbf51eef7389",
	"trustee4":  "e00d9d33459b1729b18bb36a5ea65770813b0be7af5141d3b5dc17a989f9ea09",
	"trustee5":  "780f30a9741af316742f9c534908bb5285b3a7a167a2a209bf71dcbeef8dce4e",
	"trustee6":  "b7d7c040a390171080a77335df8dfa179f18ce08612dba9301d602742f7f9b56",
	"operator1": "a9e8dfd6b3bd3baa6e3e1aa46df0d9aae1c64e65748da57be3644985d7cb198f",
	"operator2": "9255107ce257da1d5bca1e3fd986693794ed405f8229e344e6d02544c5757f67",
	"feedkey1":  "de47f5ca547b7aeb646812a368e5182681673e45d19d2f5a1cea1aae9bb7879f",
	"feedkey2":  "c45e76f0e606a8f205e7dc471b16770a3e41db6f000bd4c80821b194b11de034",
}

func toot22Key(t *testing.T, role string) keys.Key {
	t.Helper()
	seedHex, ok := toot22SeedHex[role]
	if !ok {
		t.Fatalf("unknown test role %q", role)
	}
	return mustKeyFromHex(t, seedHex)
}

func toot22Public(t *testing.T, role string) ed25519.PublicKey {
	t.Helper()
	return toot22Key(t, role).PublicKey()
}

func toot22Trustees(t *testing.T) []ed25519.PublicKey {
	t.Helper()
	return []ed25519.PublicKey{
		toot22Public(t, "trustee1"),
		toot22Public(t, "trustee2"),
		toot22Public(t, "trustee3"),
		toot22Public(t, "trustee4"),
		toot22Public(t, "trustee5"),
	}
}

func toot22Parse(t *testing.T, text string) keys.Statement {
	t.Helper()
	statement, err := keys.ParseStatement([]byte(text))
	if err != nil {
		t.Fatalf("ParseStatement: %v", err)
	}
	return statement
}

func toot22Sign(t *testing.T, statement keys.Statement, roles ...string) keys.Statement {
	t.Helper()
	for _, role := range roles {
		statement = statement.AddSignature(toot22Key(t, role))
	}
	return statement
}

func toot22Body(t *testing.T, text string) string {
	t.Helper()
	lines := strings.Split(text, "\n")
	if len(lines) < 3 {
		t.Fatalf("bad test statement")
	}
	return lines[0] + "\n" + lines[1] + "\n"
}

func toot22SignatureLine(t *testing.T, role, body string) string {
	t.Helper()
	key := toot22Key(t, role)
	return "signature " + key.PublicKeyText() + " " + encodeBase32(key.Sign([]byte(body))) + "\n"
}

func TestTOOT22WorkedExamples(t *testing.T) {
	tests := []struct {
		name      string
		file      string
		id        string
		length    int
		kind      keys.StatementKind
		signers   int
		trustees  int
		threshold string
		after     string
	}{
		{name: "new feed key", file: toot22Seq1, id: toot22Seq1ID, length: 398, kind: keys.KindNewFeedKey, signers: 1},
		{name: "new trustee", file: toot22Seq2, id: toot22Seq2ID, length: 792, kind: keys.KindNewTrustee, signers: 3, trustees: 3},
		{name: "new operator key", file: toot22Seq3, id: toot22Seq3ID, length: 924, kind: keys.KindNewOperatorKey, signers: 4, trustees: 4, threshold: keys.TrusteeThresholdImmediate},
		{name: "replacement feed key", file: toot22Seq4, id: toot22Seq4ID, length: 457, kind: keys.KindNewFeedKey, signers: 1, after: toot22After},
	}
	trustees := toot22Trustees(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement := toot22Parse(t, test.file)
			if got := len(statement.Bytes()); got != test.length {
				t.Fatalf("file length = %d, want %d", got, test.length)
			}
			if got := string(statement.Bytes()); got != test.file {
				t.Fatalf("parse/encode changed the file:\n%s\nwant:\n%s", got, test.file)
			}
			if got := statement.StatementID(); got != test.id {
				t.Fatalf("StatementID = %q, want %q", got, test.id)
			}
			if got := keys.StatementID(statement.SignedBytes()); got != test.id {
				t.Fatalf("package StatementID = %q, want %q", got, test.id)
			}
			if statement.Version != keys.StatementVersion {
				t.Fatalf("Version = %d, want %d", statement.Version, keys.StatementVersion)
			}
			if statement.Feed != toot22FeedID {
				t.Fatalf("Feed = %q, want %q", statement.Feed, toot22FeedID)
			}
			if statement.Kind != test.kind {
				t.Fatalf("Kind = %q, want %q", statement.Kind, test.kind)
			}
			if statement.After != test.after {
				t.Fatalf("After = %q, want %q", statement.After, test.after)
			}
			if got := len(statement.Signatures); got != test.signers {
				t.Fatalf("signature lines = %d, want %d", got, test.signers)
			}
			check := statement.CheckSignatures()
			if len(check.Invalid) != 0 {
				t.Fatalf("invalid signatures: %+v", check.Invalid)
			}
			if len(check.Valid) != test.signers {
				t.Fatalf("valid signers = %d, want %d", len(check.Valid), test.signers)
			}
			if got := statement.CountTrustees(trustees); got != test.trustees {
				t.Fatalf("CountTrustees = %d, want %d", got, test.trustees)
			}
			if test.threshold != "" {
				authorization, err := statement.Authorize(toot22Public(t, "operator1"), trustees)
				if err != nil {
					t.Fatalf("Authorize: %v", err)
				}
				if !authorization.Authorized || authorization.Threshold != test.threshold {
					t.Fatalf("authorization = %+v, want threshold %q", authorization, test.threshold)
				}
			}
		})
	}
}

func TestTOOT22RoundTripBuiltStatements(t *testing.T) {
	trustees := toot22Trustees(t)
	tests := []struct {
		name      string
		statement keys.Statement
		file      string
		signers   []string
	}{
		{
			name: "new feed key",
			statement: func() keys.Statement {
				s, err := keys.NewFeedKeyStatement(toot22FeedID, 1, toot22FeedID, toot22Public(t, "feedkey1"))
				if err != nil {
					t.Fatal(err)
				}
				return s
			}(),
			file:    toot22Seq1,
			signers: []string{"operator1"},
		},
		{
			name: "new trustee",
			statement: func() keys.Statement {
				s, err := keys.NewTrusteeStatement(toot22FeedID, 2, toot22Seq1ID, toot22Public(t, "trustee6"), trustees[4])
				if err != nil {
					t.Fatal(err)
				}
				return s
			}(),
			file:    toot22Seq2,
			signers: []string{"trustee1", "trustee2", "trustee3"},
		},
		{
			name: "new operator key",
			statement: func() keys.Statement {
				s, err := keys.NewOperatorKeyStatement(toot22FeedID, 3, toot22Seq2ID, toot22Public(t, "operator2"), keys.ActivationImmediate)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}(),
			file:    toot22Seq3,
			signers: []string{"trustee1", "trustee2", "trustee3", "trustee4"},
		},
		{
			name: "replacement feed key",
			statement: func() keys.Statement {
				s, err := keys.NewFeedKeyStatement(toot22FeedID, 4, toot22Seq3ID, toot22Public(t, "feedkey2"), toot22After)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}(),
			file:    toot22Seq4,
			signers: []string{"operator2"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			unsigned := test.statement
			if len(unsigned.Bytes()) == 0 {
				t.Fatal("constructed statement does not encode")
			}
			signed := toot22Sign(t, unsigned, test.signers...)
			if got := string(signed.Bytes()); got != test.file {
				t.Fatalf("built statement differs from the worked vector:\n%s\nwant:\n%s", got, test.file)
			}
			id := signed.StatementID()
			again := signed.AddSignature(toot22Key(t, test.signers[0]))
			if !bytes.Equal(again.Bytes(), signed.Bytes()) {
				t.Fatal("adding the same signer twice changed the statement")
			}
			if again.StatementID() != id {
				t.Fatal("adding a signature changed the Statement ID")
			}
		})
	}
}

func TestTOOT22AuthorizationThresholds(t *testing.T) {
	trustees := toot22Trustees(t)
	operator := toot22Public(t, "operator1")

	newTrustee, err := keys.NewTrusteeStatement(toot22FeedID, 2, toot22Seq1ID, toot22Public(t, "trustee6"), trustees[4])
	if err != nil {
		t.Fatal(err)
	}
	newOperator, err := keys.NewOperatorKeyStatement(toot22FeedID, 3, toot22Seq2ID, toot22Public(t, "operator2"), keys.ActivationDelayed)
	if err != nil {
		t.Fatal(err)
	}
	newFeedKey, err := keys.NewFeedKeyStatement(toot22FeedID, 1, toot22FeedID, toot22Public(t, "feedkey1"))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name          string
		statement     keys.Statement
		signers       []string
		authorized    bool
		threshold     string
		trusteeCount  int
		errorContains string
	}{
		{name: "trustee with two", statement: newTrustee, signers: []string{"trustee1", "trustee2"}, trusteeCount: 2, errorContains: "new trustee: 2 trustee signatures, need 3"},
		{name: "trustee with three", statement: newTrustee, signers: []string{"trustee1", "trustee2", "trustee3"}, authorized: true, trusteeCount: 3},
		{name: "trustee with four", statement: newTrustee, signers: []string{"trustee1", "trustee2", "trustee3", "trustee4"}, authorized: true, trusteeCount: 4},
		{name: "trustee with five", statement: newTrustee, signers: []string{"trustee1", "trustee2", "trustee3", "trustee4", "trustee5"}, authorized: true, trusteeCount: 5},
		{name: "operator with two", statement: newOperator, signers: []string{"trustee1", "trustee2"}, trusteeCount: 2, errorContains: "new operator key: 2 trustee signatures, need 3"},
		{name: "operator with three", statement: newOperator, signers: []string{"trustee1", "trustee2", "trustee3"}, authorized: true, trusteeCount: 3, threshold: keys.TrusteeThresholdDelayed},
		{name: "operator with four", statement: newOperator, signers: []string{"trustee1", "trustee2", "trustee3", "trustee4"}, authorized: true, trusteeCount: 4, threshold: keys.TrusteeThresholdImmediate},
		{name: "operator with five", statement: newOperator, signers: []string{"trustee1", "trustee2", "trustee3", "trustee4", "trustee5"}, authorized: true, trusteeCount: 5, threshold: keys.TrusteeThresholdImmediate},
		{name: "feed key with operator", statement: newFeedKey, signers: []string{"operator1"}, authorized: true},
		{name: "feed key with trustee only", statement: newFeedKey, signers: []string{"trustee1"}, errorContains: "new feed key: operator signature required"},
		{name: "trustee with operator only", statement: newTrustee, signers: []string{"operator1"}, errorContains: "new trustee: 0 trustee signatures, need 3"},
		{name: "operator kind with operator only", statement: newOperator, signers: []string{"operator1"}, errorContains: "new operator key: 0 trustee signatures, need 3"},
		{name: "trustee with non-trustee signer", statement: newTrustee, signers: []string{"trustee1", "trustee2", "trustee6"}, trusteeCount: 2, errorContains: "new trustee: 2 trustee signatures, need 3"},
		{name: "trustee with outside signer in addition", statement: newTrustee, signers: []string{"trustee1", "trustee2", "trustee3", "trustee6"}, authorized: true, trusteeCount: 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			statement := toot22Sign(t, test.statement, test.signers...)
			authorization, err := statement.Authorize(operator, trustees)
			if test.authorized {
				if err != nil {
					t.Fatalf("Authorize: %v", err)
				}
				if !authorization.Authorized {
					t.Fatal("statement is not authorised")
				}
			} else {
				if err == nil {
					t.Fatal("Authorize accepted an unauthorized statement")
				}
				if !errors.Is(err, keys.ErrUnauthorized) {
					t.Fatalf("error = %v, want ErrUnauthorized", err)
				}
				if !strings.Contains(err.Error(), test.errorContains) {
					t.Fatalf("error = %q, want it to contain %q", err, test.errorContains)
				}
			}
			if authorization.TrusteeSignatures != test.trusteeCount {
				t.Fatalf("TrusteeSignatures = %d, want %d", authorization.TrusteeSignatures, test.trusteeCount)
			}
			if authorization.Threshold != test.threshold {
				t.Fatalf("Threshold = %q, want %q", authorization.Threshold, test.threshold)
			}
		})
	}
}

func TestTOOT22DuplicateSignerCountsOnce(t *testing.T) {
	trustees := toot22Trustees(t)
	statement, err := keys.NewTrusteeStatement(toot22FeedID, 2, toot22Seq1ID, toot22Public(t, "trustee6"), trustees[4])
	if err != nil {
		t.Fatal(err)
	}
	statement = toot22Sign(t, statement, "trustee1", "trustee1", "trustee2")
	if got := len(statement.Signatures); got != 2 {
		t.Fatalf("signature lines = %d, want 2", got)
	}
	if got := statement.CountTrustees(trustees); got != 2 {
		t.Fatalf("CountTrustees = %d, want 2", got)
	}

	// A statement assembled elsewhere can carry two lines for one signer.
	// Verification still counts that trustee once.
	duplicate := statement
	duplicate.Signatures = append([]keys.Signature(nil), statement.Signatures...)
	duplicate.Signatures = append(duplicate.Signatures, duplicate.Signatures[0])
	check := duplicate.CheckSignatures()
	if len(check.Valid) != 2 {
		t.Fatalf("distinct valid signers = %d, want 2", len(check.Valid))
	}
	if got := duplicate.CountTrustees(trustees); got != 2 {
		t.Fatalf("CountTrustees with a duplicate line = %d, want 2", got)
	}
}

func TestTOOT22InvalidCoSignatureDoesNotSpoilThreshold(t *testing.T) {
	trustees := toot22Trustees(t)
	statement := toot22Parse(t, toot22Seq3)

	// Keep the first three signatures valid and replace the fourth signature
	// with canonically encoded garbage.
	lines := strings.Split(statement.String(), "\n")
	badSignature := encodeBase32(make([]byte, keys.SignatureSize))
	lines[5] = "signature " + toot22Key(t, "trustee4").PublicKeyText() + " " + badSignature
	tampered := strings.Join(lines, "\n")

	parsed, err := keys.ParseStatement([]byte(tampered))
	if err != nil {
		t.Fatalf("ParseStatement: %v", err)
	}
	check := parsed.CheckSignatures()
	if len(check.Valid) != 3 {
		t.Fatalf("valid signatures = %d, want 3", len(check.Valid))
	}
	if len(check.Invalid) != 1 {
		t.Fatalf("invalid signatures = %d, want 1", len(check.Invalid))
	}
	if !errors.Is(check.Invalid[0].Err, keys.ErrSignatureInvalid) {
		t.Fatalf("invalid signature error = %v", check.Invalid[0].Err)
	}
	authorization, err := parsed.Authorize(toot22Public(t, "operator1"), trustees)
	if err != nil {
		t.Fatalf("Authorize with one bad co-signature: %v", err)
	}
	if !authorization.Authorized || authorization.Threshold != keys.TrusteeThresholdDelayed {
		t.Fatalf("authorization = %+v, want the three-trustee level", authorization)
	}
}

func TestTOOT22FeedBinding(t *testing.T) {
	statement := toot22Parse(t, toot22Seq1)
	root := toot21MustRoot(t)
	address, err := keys.NewFeedAddress(root.Bytes(), toot22Public(t, "feedkey2"))
	if err != nil {
		t.Fatal(err)
	}
	if !statement.BelongsToFeed(address) {
		t.Fatal("statement does not belong to the worked feed")
	}
	if err := statement.VerifyFeedAddress(address); err != nil {
		t.Fatalf("VerifyFeedAddress: %v", err)
	}
	authorization, err := statement.AuthorizeForFeed(address, root.OperatorKey, root.TrusteeKeys)
	if err != nil || !authorization.Authorized {
		t.Fatalf("AuthorizeForFeed = %+v, %v", authorization, err)
	}

	// A different hint with the same root hash is the same feed.
	sameFeed, err := keys.NewFeedAddress(root.Bytes(), toot22Public(t, "feedkey1"))
	if err != nil {
		t.Fatal(err)
	}
	if !statement.BelongsToFeed(sameFeed) {
		t.Fatal("a new feed key hint changed the feed identity")
	}

	other := address
	other.RootHash[0] ^= 1
	if statement.BelongsToFeed(other) {
		t.Fatal("statement belongs to a different feed")
	}
	if err := statement.VerifyFeedAddress(other); !errors.Is(err, keys.ErrStatementFeedMismatch) {
		t.Fatalf("VerifyFeedAddress error = %v, want ErrStatementFeedMismatch", err)
	}
	if _, err := statement.AuthorizeForFeed(other, root.OperatorKey, root.TrusteeKeys); !errors.Is(err, keys.ErrStatementFeedMismatch) {
		t.Fatalf("AuthorizeForFeed error = %v, want ErrStatementFeedMismatch", err)
	}
}

func TestTOOT22UnknownKindAndUnknownField(t *testing.T) {
	trustees := toot22Trustees(t)

	t.Run("unknown kind parses and is never authorised", func(t *testing.T) {
		body := "trumpet-statement 1\n" +
			"feed=" + toot22FeedID + " sequence=2 previous=" + toot22Seq1ID + " kind=future-kind trustee=" + toot22Trustee6 + " replaces=" + toot21TrusteeTexts[4] + "\n"
		file := body +
			toot22SignatureLine(t, "trustee1", body) +
			toot22SignatureLine(t, "trustee2", body) +
			toot22SignatureLine(t, "trustee3", body)
		statement, err := keys.ParseStatement([]byte(file))
		if err != nil {
			t.Fatalf("ParseStatement: %v", err)
		}
		if statement.Kind.Known() {
			t.Fatal("unknown kind is reported as known")
		}
		if got := statement.Kind.Name(); got != "unknown kind" {
			t.Fatalf("Kind.Name = %q, want unknown kind", got)
		}
		if len(statement.ExtraFields) != 2 {
			t.Fatalf("ExtraFields = %d, want 2", len(statement.ExtraFields))
		}
		if got := string(statement.Bytes()); got != file {
			t.Fatalf("unknown kind did not round-trip:\n%s\nwant:\n%s", got, file)
		}
		if got := len(statement.CheckSignatures().Valid); got != 3 {
			t.Fatalf("valid signatures = %d, want 3", got)
		}
		if _, err := statement.Authorize(toot22Public(t, "operator1"), trustees); !errors.Is(err, keys.ErrUnknownStatementKind) {
			t.Fatalf("Authorize error = %v, want ErrUnknownStatementKind", err)
		}
	})

	t.Run("unknown field stays signed", func(t *testing.T) {
		body := strings.TrimSuffix(toot22Body(t, toot22Seq1), "\n") + " future-field=abc123\n"
		file := body + toot22SignatureLine(t, "operator1", body)
		statement, err := keys.ParseStatement([]byte(file))
		if err != nil {
			t.Fatalf("ParseStatement: %v", err)
		}
		if len(statement.ExtraFields) != 1 || statement.ExtraFields[0].Name != "future-field" {
			t.Fatalf("ExtraFields = %+v", statement.ExtraFields)
		}
		if got := string(statement.Bytes()); got != file {
			t.Fatalf("unknown field did not round-trip:\n%s\nwant:\n%s", got, file)
		}
		if got := len(statement.CheckSignatures().Valid); got != 1 {
			t.Fatalf("valid signatures = %d, want 1", got)
		}
		authorization, err := statement.Authorize(toot22Public(t, "operator1"), trustees)
		if err != nil || !authorization.Authorized {
			t.Fatalf("authorization = %+v, %v", authorization, err)
		}
	})
}

func TestTOOT22FlippedBit(t *testing.T) {
	t.Run("body", func(t *testing.T) {
		// 'o' and 'n' differ in the low bit and are both base32 letters.
		body := strings.Replace(toot22Body(t, toot22Seq1), "feed-key=ovwev5", "feed-key=nvwev5", 1)
		file := body + "signature " + strings.SplitN(toot22Seq1, "signature ", 2)[1]
		statement, err := keys.ParseStatement([]byte(file))
		if err != nil {
			t.Fatalf("ParseStatement: %v", err)
		}
		check := statement.CheckSignatures()
		if len(check.Valid) != 0 || len(check.Invalid) != 1 {
			t.Fatalf("valid = %d, invalid = %d, want 0 and 1", len(check.Valid), len(check.Invalid))
		}
		if _, err := statement.Authorize(toot22Public(t, "operator1"), nil); !errors.Is(err, keys.ErrUnauthorized) {
			t.Fatalf("Authorize error = %v, want ErrUnauthorized", err)
		}
	})

	t.Run("signature", func(t *testing.T) {
		// '3' and '2' differ in the low bit and are both base32 symbols.
		file := strings.Replace(toot22Seq1, " 3gnvfev3", " 2gnvfev3", 1)
		statement, err := keys.ParseStatement([]byte(file))
		if err != nil {
			t.Fatalf("ParseStatement: %v", err)
		}
		check := statement.CheckSignatures()
		if len(check.Valid) != 0 || len(check.Invalid) != 1 {
			t.Fatalf("valid = %d, invalid = %d, want 0 and 1", len(check.Valid), len(check.Invalid))
		}
		if !errors.Is(check.Invalid[0].Err, keys.ErrSignatureInvalid) {
			t.Fatalf("invalid signature error = %v", check.Invalid[0].Err)
		}
	})
}

func TestTOOT22BadSignatureEncodingIsReportedNotFatal(t *testing.T) {
	t.Run("one signature", func(t *testing.T) {
		file := []byte(toot22Seq1)
		file[len(file)-2] ^= 1 // low bit of the last signature character
		statement, err := keys.ParseStatement(file)
		if err != nil {
			t.Fatalf("ParseStatement: %v", err)
		}
		if got := string(statement.Bytes()); got != string(file) {
			t.Fatalf("bad signature encoding did not round-trip:\n%s\nwant:\n%s", got, file)
		}
		check := statement.CheckSignatures()
		if len(check.Valid) != 0 || len(check.Invalid) != 1 {
			t.Fatalf("valid = %d, invalid = %d, want 0 and 1", len(check.Valid), len(check.Invalid))
		}
		if !errors.Is(check.Invalid[0].Err, keys.ErrStatementSignature) {
			t.Fatalf("invalid signature error = %v", check.Invalid[0].Err)
		}
	})

	t.Run("beside a valid threshold", func(t *testing.T) {
		file := []byte(toot22Seq3)
		file[len(file)-2] ^= 1
		statement, err := keys.ParseStatement(file)
		if err != nil {
			t.Fatalf("ParseStatement: %v", err)
		}
		check := statement.CheckSignatures()
		if len(check.Valid) != 3 || len(check.Invalid) != 1 {
			t.Fatalf("valid = %d, invalid = %d, want 3 and 1", len(check.Valid), len(check.Invalid))
		}
		authorization, err := statement.Authorize(toot22Public(t, "operator1"), toot22Trustees(t))
		if err != nil {
			t.Fatalf("Authorize: %v", err)
		}
		if !authorization.Authorized || authorization.Threshold != keys.TrusteeThresholdDelayed {
			t.Fatalf("authorization = %+v, want the three-trustee level", authorization)
		}
	})
}

func TestTOOT22MalformedStatements(t *testing.T) {
	validBody := strings.Split(toot22Seq1, "\n")[1]
	tests := map[string]string{
		"no final LF":           strings.TrimSuffix(toot22Seq1, "\n"),
		"blank line":            toot22Seq1 + "\n",
		"wrong version":         "trumpet-statement 2\n" + validBody + "\n",
		"wrong magic":           "trumpet-root 1\n" + validBody + "\n",
		"unknown before kind":   "trumpet-statement 1\nfuture=x " + validBody + "\n",
		"leading zero sequence": "trumpet-statement 1\nfeed=" + toot22FeedID + " sequence=01 previous=" + toot22FeedID + " kind=new-feed-key feed-key=" + toot22FeedKey1 + "\n",
		"missing kind field":    "trumpet-statement 1\nfeed=" + toot22FeedID + " sequence=1 previous=" + toot22FeedID + " kind=new-feed-key\n",
		"duplicate field":       "trumpet-statement 1\n" + validBody + " feed-key=" + toot22FeedKey1 + "\n",
		"bad activation":        "trumpet-statement 1\nfeed=" + toot22FeedID + " sequence=3 previous=" + toot22Seq2ID + " kind=new-operator-key operator=" + toot22Operator2 + " activation=soon\n",
		"anchor on sequence 1":  "trumpet-statement 1\nfeed=" + toot22FeedID + " sequence=1 previous=" + toot22FeedID + " kind=new-feed-key feed-key=" + toot22FeedKey1 + " after=" + toot22After + "\n",
		"bad signature line":    toot22Seq1 + "signature " + toot22Operator1 + "\n",
	}
	for name, file := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := keys.ParseStatement([]byte(file)); err == nil {
				t.Fatal("ParseStatement accepted a malformed statement")
			}
		})
	}
}

func TestTOOT22SignatureOrderDoesNotMatter(t *testing.T) {
	trustees := toot22Trustees(t)
	statement, err := keys.NewTrusteeStatement(toot22FeedID, 2, toot22Seq1ID, toot22Public(t, "trustee6"), trustees[4])
	if err != nil {
		t.Fatal(err)
	}
	first := toot22Sign(t, statement, "trustee1", "trustee2", "trustee3")
	second := toot22Sign(t, statement, "trustee3", "trustee1", "trustee2")
	if bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("test setup: signature order did not change the file bytes")
	}
	firstAuth, err := first.Authorize(toot22Public(t, "operator1"), trustees)
	if err != nil {
		t.Fatal(err)
	}
	secondAuth, err := second.Authorize(toot22Public(t, "operator1"), trustees)
	if err != nil {
		t.Fatal(err)
	}
	if !firstAuth.Authorized || !secondAuth.Authorized || firstAuth.Threshold != secondAuth.Threshold {
		t.Fatalf("authorization depends on signature order: %+v vs %+v", firstAuth, secondAuth)
	}
	if first.StatementID() != second.StatementID() {
		t.Fatal("signature order changed the Statement ID")
	}
}
