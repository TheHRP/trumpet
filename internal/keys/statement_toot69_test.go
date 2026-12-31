package keys_test

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

// The worked statements of ARCHITECTURE.md, "Worked test vector for key
// compromise". They extend the index vector, whose sequence 2 is
// toot69Previous.
const (
	toot69Previous = "pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za"

	toot69Freeze = "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za kind=freeze feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq feed-after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q operator=3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q operator-after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q\n" +
		"signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka mfyjkgyysal22lfhamiebfu2kvrbtjpr7re6jns3blngz7ktnxj5ps7lwxczovwzbd7g3refqtykwlz2giqpr6ydzxaxopx5kmlfiaa\n" +
		"signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a y6yjigvqhql72sabq77hlpoedmvken22lnqpxd4miczw7jhmqfkmnoa6ndge77ucov5y3txfsalpxbmrwed2e763fgzbattsxms2way\n" +
		"signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa ty76sc4i4s4ujdqizd2ofvd7j467z3upo47wmwsl4pvm6kjkyqahswd3qwnrd77jd56ayrjjwknpewpwtpkimxrfumo5qsau6o4eqaa\n"
	toot69FreezeID = "jgxnbbjpa5t2jsrwlfulifsh3usmdhjermykt2q2r5zowf5lgrxa"

	toot69Succession = "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za kind=new-operator-key operator=vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla activation=delayed after=ooxxzzkt4gi4mbba2kyp52bij7aydmabrmu3eutfbtne2efiuopa\n" +
		"signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka bbe3wjq3fpseykq5orydcpggd7rdcvm7ugts45im57442jlfixf2wb27yzwho7iuil2aby6ckt3tbfvwlurpqiwmyhn6qjzn5n5wcdq\n" +
		"signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a qbugztl6dzawicaytmnrwkbtict6fybmmnm6j2ggdxkzopodypplacrjgivmz6k22hz4uod2mq66mqldqoij5vp5n5tbtlpn7yrrecq\n" +
		"signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa xlbirpuypwm7vzbomlyiutzhj5mpxtdwijsiuqyq2b3fy462flhzs7wvpexdddw5kxskjfp4cs73jolbr35m4stlomzffsq43ru7wai\n"
	toot69Veto = "trumpet-statement 1\n" +
		"feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=4 previous=mrisudb5i3ryztopqwump4o6decvwvp2qaccaf3cauk2sccm26fq kind=veto\n" +
		"signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q glws52bakvqdwmwltcwo2w6wptkgn5a2wbcxzpsjk62nelwmafbyl75img65nu33wchmyai5ene4zc2hebogboqrmeupwrdvbdt76dq\n"
	toot69VetoID = "zhtd6u6frqsjjkarq7mzuszxxlv7a4ahvf7yq5oklbiqrvcnuguq"
)

func TestFreezeAndVetoWorkedExamples(t *testing.T) {
	freeze, err := keys.NewFreezeStatement(toot22FeedID, 3, toot69Previous,
		toot22Public(t, "feedkey2"), toot22After, toot22Public(t, "operator1"), toot22After)
	if err != nil {
		t.Fatal(err)
	}
	veto, err := keys.NewVetoStatement(toot22Parse(t, toot69Succession))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		built    keys.Statement
		signers  []string
		file, id string
		size     int
	}{
		{freeze, []string{"trustee1", "trustee2", "trustee3"}, toot69Freeze, toot69FreezeID, 920},
		{veto, []string{"operator1"}, toot69Veto, toot69VetoID, 328},
	} {
		if len(test.file) != test.size {
			t.Fatalf("%s vector is %d bytes, want %d", test.built.Kind, len(test.file), test.size)
		}
		parsed := toot22Parse(t, test.file)
		built := toot22Sign(t, test.built, test.signers...)
		if got := string(built.Encode()); got != test.file || string(parsed.Encode()) != test.file {
			t.Fatalf("%s:\n%s\nwant\n%s", test.built.Kind, got, test.file)
		}
		if parsed.StatementID() != test.id || built.StatementID() != test.id {
			t.Fatalf("%s Statement ID = %s and %s, want %s", test.built.Kind, parsed.StatementID(), built.StatementID(), test.id)
		}
		if len(parsed.ExtraFields) != 0 || !bytes.Equal(parsed.FeedKey, built.FeedKey) || !bytes.Equal(parsed.Operator, built.Operator) ||
			parsed.FeedAfter != built.FeedAfter || parsed.OperatorAfter != built.OperatorAfter {
			t.Fatalf("%s fields: %+v", test.built.Kind, parsed)
		}
		if _, err := parsed.Authorize(toot22Public(t, "operator1"), toot22Trustees(t)); err != nil {
			t.Fatalf("%s: %v", test.built.Kind, err)
		}
		// A changed byte in the body spoils every signature.
		changed := toot22Parse(t, strings.Replace(test.file, "sequence=", "sequence=1", 1))
		if _, err := changed.Authorize(toot22Public(t, "operator1"), toot22Trustees(t)); !errors.Is(err, keys.ErrUnauthorized) {
			t.Fatalf("changed %s: %v, want ErrUnauthorized", test.built.Kind, err)
		}
	}
}

func TestFreezeNeedsAMajorityAndVetoTheOperator(t *testing.T) {
	for n, want := range map[int]int{3: 2, 4: 3, 5: 3, 6: 4, 7: 4, 8: 5, 9: 5} {
		if got := keys.Majority(n); got != want {
			t.Errorf("Majority(%d) = %d, want %d", n, got, want)
		}
	}
	freeze := toot22Parse(t, toot69Freeze)
	trustees, operator := toot22Trustees(t), toot22Public(t, "operator1")
	freeze.Signatures = freeze.Signatures[:2]
	if got, err := freeze.Authorize(operator, trustees); !errors.Is(err, keys.ErrUnauthorized) || got.Reason != "freeze: 2 trustee signatures, need 3" {
		t.Fatalf("two of five: %+v, %v", got, err)
	}
	if _, err := freeze.Authorize(operator, trustees[:3]); err != nil {
		t.Fatalf("two of three: %v", err)
	}
	if signed := toot22Sign(t, freeze, "operator1"); signed.CountTrustees(trustees) != 2 {
		t.Fatal("the operator counted as a trustee")
	}
	veto := toot22Parse(t, toot69Veto)
	veto.Signatures = nil
	veto = toot22Sign(t, veto, "trustee1", "trustee2", "trustee3", "trustee4")
	if _, err := veto.Authorize(operator, trustees); !errors.Is(err, keys.ErrUnauthorized) {
		t.Fatalf("veto by trustees: %v", err)
	}
}

func TestFreezeFieldForms(t *testing.T) {
	head := "trumpet-statement 1\nfeed=" + toot22FeedID + " sequence=3 previous=" + toot69Previous + " kind=freeze"
	feedPair := " feed-key=" + toot22FeedKey2 + " feed-after=" + toot22After
	operatorPair := " operator=" + toot22Operator1 + " operator-after=" + toot22After
	for name, fields := range map[string]string{
		"feed key only": feedPair, "operator only": operatorPair, "both": feedPair + operatorPair, "extra field": operatorPair + " later=1",
	} {
		if got := toot22Parse(t, head+fields+"\n"); string(got.Encode()) != head+fields+"\n" {
			t.Errorf("%s did not round-trip", name)
		}
	}
	for name, fields := range map[string]string{
		"no key":                "",
		"wrong order":           operatorPair + feedPair,
		"key without a cutoff":  " feed-key=" + toot22FeedKey2,
		"cutoff without a key":  " operator-after=" + toot22After,
		"half of a second pair": feedPair + " operator=" + toot22Operator1,
		"bad cutoff":            " feed-key=" + toot22FeedKey2 + " feed-after=6",
		"bad key":               " feed-key=6 feed-after=" + toot22After,
	} {
		if _, err := keys.ParseStatement([]byte(head + fields + "\n")); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := keys.NewFreezeStatement(toot22FeedID, 3, toot69Previous, nil, "", nil, ""); err == nil {
		t.Error("a freeze that names no key was built")
	}
	if _, err := keys.NewFreezeStatement(toot22FeedID, 3, toot69Previous, toot22Public(t, "feedkey2"), "", nil, ""); err == nil {
		t.Error("a freeze without a cutoff was built")
	}
}

// TestSideStatementsDoNotChangeTheKeySet puts authorised side statements at
// the sequence of the next chain statement. They neither fork key history nor
// end it. The freeze is of a feed key that has been replaced.
func TestSideStatementsDoNotChangeTheKeySet(t *testing.T) {
	root := toot21MustRoot(t)
	now := time.Unix(1_800_000_000, 0)
	first := toot24FeedKeyStatement(t, root, 1, root.StatementID(), "feedkey1", "operator1")
	second := toot24FeedKeyStatement(t, root, 2, first.StatementID(), "feedkey2", "operator1")
	chain := []keys.ObservedStatement{toot24Observation(first, now), toot24Observation(second, now)}
	want := keys.ResolveKeySet(root, chain, now)

	freeze, err := keys.NewFreezeStatement(root.StatementID(), 2, first.StatementID(), toot22Public(t, "feedkey1"), toot22After, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	freeze = toot22Sign(t, freeze, "trustee1", "trustee2", "trustee3")
	veto, err := keys.NewVetoStatement(first)
	if err != nil {
		t.Fatal(err)
	}
	veto = toot22Sign(t, veto, "operator1")
	got := keys.ResolveKeySet(root, append(chain, toot24Observation(freeze, now), toot24Observation(veto, now)), now)

	reasons := toot24Reasons(got)
	if !slices.Equal(reasons, []string{"veto: not applied yet"}) {
		t.Errorf("reasons = %q, want only the veto", reasons)
	}
	if len(got.Freezes) != 1 {
		t.Errorf("%d keys are frozen, want 1", len(got.Freezes))
	}
	got.Ignored, got.Freezes = want.Ignored, want.Freezes
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("side statements changed the key set:\n%+v\nwant\n%+v", got, want)
	}
}
