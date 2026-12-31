package keys_test

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

func toot74Keys(t *testing.T, count int) (private []keys.Key, public []ed25519.PublicKey) {
	t.Helper()
	for i := range count {
		key, err := keys.NewFromSeed([]byte(fmt.Sprintf("%032d", i)))
		if err != nil {
			t.Fatal(err)
		}
		private, public = append(private, key), append(public, key.PublicKey())
	}
	return private, public
}

func TestForkRootStatementFields(t *testing.T) {
	_, public := toot74Keys(t, 11)
	id := keys.RootStatementID([]byte("any 32-byte hash"))
	names := keys.Adoption{Feed: id, Statements: id, Cutoff: id}
	policy := make([]byte, keys.PolicyHashSize)
	for count := 2; count <= 10; count++ {
		root, err := keys.NewForkRootStatement(public[1:1+count], public[0], strings.Repeat("a", 32), policy, names)
		if valid := count >= 3 && count <= 9; valid != (err == nil) || !valid && !errors.Is(err, keys.ErrRootTrusteeCount) {
			t.Fatalf("%d trustees: %v", count, err)
		}
		if err != nil {
			continue
		}
		// ARCHITECTURE.md, "Longest files": 909 bytes fit in a DHT item.
		if count == 9 && len(root.Bytes()) != 909 {
			t.Fatalf("longest root = %d bytes, want 909", len(root.Bytes()))
		}
		parsed, err := keys.ParseRootStatement(root.Bytes())
		if err != nil || !parsed.IsFork() || parsed.Adoption != names || len(parsed.TrusteeKeys) != count {
			t.Fatalf("parsed = %+v, %v", parsed, err)
		}
	}

	root, err := keys.NewForkRootStatement(public[1:4], public[0], "open", policy, names)
	if err != nil {
		t.Fatal(err)
	}
	text := string(root.Bytes())
	for name, broken := range map[string]string{
		"no cutoff":     strings.Replace(text, " cutoff="+id, "", 1),
		"no adopts":     strings.Replace(text, " adopts="+id, "", 1),
		"out of place":  strings.Replace(text, " adopts=", " future=1 adopts=", 1),
		"repeated":      strings.TrimSuffix(text, "\n") + " cutoff=" + id + "\n",
		"not a hash":    strings.Replace(text, "cutoff="+id, "cutoff=x", 1),
		"not canonical": strings.Replace(text, "adopts="+id, "adopts="+strings.ToUpper(id), 1),
	} {
		if _, err := keys.ParseRootStatement([]byte(broken)); !errors.Is(err, keys.ErrRootAdoption) {
			t.Errorf("%s: %v, want ErrRootAdoption", name, err)
		}
	}

	// In version 1 the names have no meaning, like any unknown field.
	first, err := keys.NewRootStatement(public[1:6], public[0], "open", policy)
	if err != nil {
		t.Fatal(err)
	}
	extended := strings.TrimSuffix(string(first.Bytes()), "\n") + " adopts=" + id + "\n"
	if parsed, err := keys.ParseRootStatement([]byte(extended)); err != nil || parsed.IsFork() {
		t.Fatalf("version 1 with an unknown adopts field = %+v, %v", parsed, err)
	}
}

// The table in ARCHITECTURE.md, "Thresholds".
func TestTrusteeThresholdsFollowTheNumberOfTrustees(t *testing.T) {
	private, public := toot74Keys(t, 11)
	id := keys.RootStatementID([]byte("feed"))
	for n, want := range map[int][2]int{3: {2, 3}, 4: {3, 4}, 5: {3, 4}, 6: {4, 5}, 7: {4, 6}, 8: {5, 7}, 9: {5, 8}} {
		statement, err := keys.NewOperatorKeyStatement(id, 2, id, public[10], keys.ActivationImmediate)
		if err != nil {
			t.Fatal(err)
		}
		majority, fourFifths := 0, 0
		for signed := 1; signed <= n; signed++ {
			if statement, err = statement.AddSignatureChecked(private[signed]); err != nil {
				t.Fatal(err)
			}
			authorization, err := statement.Authorize(public[0], public[1:1+n])
			if err == nil && majority == 0 {
				majority = signed
			}
			if authorization.Threshold == keys.TrusteeThresholdImmediate && fourFifths == 0 {
				fourFifths = signed
			}
		}
		if got := [2]int{majority, fourFifths}; got != want {
			t.Errorf("%d trustees: majority and four fifths = %v, want %v", n, got, want)
		}
	}
}
