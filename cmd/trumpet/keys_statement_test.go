package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

type toot23Party struct {
	key    keys.Key
	path   string
	public string
}

func toot23NewParty(t *testing.T, dir, name string) toot23Party {
	t.Helper()
	key, err := keys.Generate()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".key")
	if err := key.Save(path); err != nil {
		t.Fatal(err)
	}
	return toot23Party{key: key, path: path, public: key.PublicKeyText()}
}

func toot23Run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func toot23Root(t *testing.T, dir string, trustees []toot23Party, operator, feedKey toot23Party) (string, keys.RootStatement, string) {
	t.Helper()
	policy := filepath.Join(dir, "policy.txt")
	if err := os.WriteFile(policy, []byte("Carry public-domain works only.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "root.txt")
	args := []string{"keys", "root"}
	for _, trustee := range trustees {
		args = append(args, "--trustee", trustee.public)
	}
	args = append(args,
		"--operator", operator.public,
		"--feed-key", feedKey.public,
		"--class", "open",
		"--policy", policy,
		"--out", out,
	)
	code, stdout, stderr := toot23Run(t, args...)
	if code != 0 {
		t.Fatalf("keys root exit code = %d; stderr:\n%s", code, stderr)
	}
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "trumpet1-") {
		t.Fatalf("keys root stdout:\n%s", stdout)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	root, err := keys.ParseRootStatement(data)
	if err != nil {
		t.Fatal(err)
	}
	return out, root, lines[0]
}

func toot23ParseStatement(t *testing.T, path string) keys.Statement {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.ParseStatement(data)
	if err != nil {
		t.Fatalf("ParseStatement(%s): %v", path, err)
	}
	return statement
}

func toot23Sign(t *testing.T, key toot23Party, in, out string, extra ...string) (int, string, string) {
	t.Helper()
	args := []string{"keys", "sign", "--key", key.path, "--in", in, "--out", out}
	args = append(args, extra...)
	return toot23Run(t, args...)
}

func TestTOOT23ThreeTrusteeOfflineFlow(t *testing.T) {
	dir := t.TempDir()
	trustees := make([]toot23Party, keys.RootTrusteeCount)
	for i := range trustees {
		trustees[i] = toot23NewParty(t, dir, fmt.Sprintf("trustee%d", i+1))
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	newTrustee := toot23NewParty(t, dir, "new-trustee")

	rootPath, root, address := toot23Root(t, dir, trustees, operator, feedKey)
	unsigned := filepath.Join(dir, "new-trustee.stmt")
	code, stdout, stderr := toot23Run(t,
		"keys", "statement", "trustee",
		"--root", rootPath,
		"--replace", trustees[4].public,
		"--new", newTrustee.public,
		"--out", unsigned,
	)
	if code != 0 {
		t.Fatalf("create exit code = %d; stderr:\n%s", code, stderr)
	}
	for _, want := range []string{
		"kind: new-trustee (new trustee)",
		"feed: " + root.StatementID(),
		"sequence: 1",
		"previous: " + root.StatementID(),
		"trustee: " + newTrustee.public,
		"replaces: " + trustees[4].public,
		"signatures: none",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("create stdout lacks %q:\n%s", want, stdout)
		}
	}

	created := toot23ParseStatement(t, unsigned)
	if len(created.Signatures) != 0 {
		t.Fatalf("new statement has %d signatures, want 0", len(created.Signatures))
	}
	if created.Feed != root.StatementID() || created.Sequence != 1 || created.Previous != root.StatementID() {
		t.Fatalf("common fields = feed %s sequence %d previous %s", created.Feed, created.Sequence, created.Previous)
	}
	if created.Kind != keys.KindNewTrustee || created.Trustee == nil || created.Replaces == nil {
		t.Fatalf("kind fields = %+v", created)
	}

	current := unsigned
	var statementID string
	for i := 0; i < 3; i++ {
		signed := filepath.Join(dir, fmt.Sprintf("signed-%d.stmt", i+1))
		code, signStdout, signStderr := toot23Sign(t, trustees[i], current, signed)
		if code != 0 {
			t.Fatalf("sign %d exit code = %d; stderr:\n%s", i+1, code, signStderr)
		}
		if !strings.Contains(signStdout, "signing new trustee (new-trustee)") {
			t.Errorf("sign %d stdout lacks what is being signed:\n%s", i+1, signStdout)
		}
		if !strings.Contains(signStdout, "signer: "+trustees[i].public) {
			t.Errorf("sign %d stdout lacks public signer:\n%s", i+1, signStdout)
		}
		if strings.Contains(signStdout, "seed=") {
			t.Fatalf("sign %d printed private key material", i+1)
		}
		parsed := toot23ParseStatement(t, signed)
		if got := len(parsed.Signatures); got != i+1 {
			t.Fatalf("after sign %d: %d signatures, want %d", i+1, got, i+1)
		}
		if i == 0 {
			statementID = parsed.StatementID()
		} else if parsed.StatementID() != statementID {
			t.Fatal("adding a signature changed the Statement ID")
		}
		current = signed
	}

	final := toot23ParseStatement(t, current)
	authorization, err := final.Authorize(root.OperatorKey, root.TrusteeKeys)
	if err != nil || !authorization.Authorized {
		t.Fatalf("library authorization = %+v, %v", authorization, err)
	}
	if authorization.TrusteeSignatures != 3 {
		t.Fatalf("trustee signatures = %d, want 3", authorization.TrusteeSignatures)
	}

	// Flags after the file must work, because the on-disk flow naturally
	// reads `show statement.txt --root root.txt`.
	code, showOut, stderr := toot23Run(t, "keys", "show", current, "--root", rootPath, "--feed-key", feedKey.public)
	if code != 0 {
		t.Fatalf("show exit code = %d; stderr:\n%s", code, stderr)
	}
	for _, want := range []string{
		"kind: new-trustee (new trustee)",
		"statement id: " + statementID,
		"feed address: " + address,
		"trustee: " + newTrustee.public,
		"replaces: " + trustees[4].public,
		"signature " + trustees[0].public + ": valid",
		"signature " + trustees[1].public + ": valid",
		"signature " + trustees[2].public + ": valid",
		"threshold: met (3 trustee signatures, need 3)",
	} {
		if !strings.Contains(showOut, want) {
			t.Errorf("show stdout lacks %q:\n%s", want, showOut)
		}
	}
}

func TestTOOT23SignSameKeyLeavesOneSignature(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, _, _ := toot23Root(t, dir, trustees, operator, feedKey)

	unsigned := filepath.Join(dir, "unsigned.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", unsigned); code != 0 {
		t.Fatalf("create: %s", stderr)
	}
	first := filepath.Join(dir, "first.stmt")
	if code, _, stderr := toot23Sign(t, operator, unsigned, first); code != 0 {
		t.Fatalf("first sign: %s", stderr)
	}
	second := filepath.Join(dir, "second.stmt")
	if code, _, stderr := toot23Sign(t, operator, first, second); code != 0 {
		t.Fatalf("second sign: %s", stderr)
	}

	statement := toot23ParseStatement(t, second)
	if got := len(statement.Signatures); got != 1 {
		t.Fatalf("signature lines = %d, want 1", got)
	}
	if !statement.CheckSignatures().Contains(operator.key.PublicKey()) {
		t.Fatal("the operator's signature does not verify")
	}

	// The same file may be replaced only with --in-place.
	original, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := toot23Sign(t, operator, first, first); code == 0 {
		t.Fatal("sign replaced the input without --in-place")
	}
	afterRefusal, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterRefusal, original) {
		t.Fatal("refused in-place sign changed the file")
	}
	if code, _, stderr := toot23Sign(t, operator, first, first, "--in-place"); code != 0 {
		t.Fatalf("--in-place sign: %s", stderr)
	}
}

func TestTOOT23WrongKindKeyProducesFileButNoThreshold(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, root, _ := toot23Root(t, dir, trustees, operator, feedKey)

	unsigned := filepath.Join(dir, "unsigned.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", unsigned); code != 0 {
		t.Fatalf("create: %s", stderr)
	}
	signed := filepath.Join(dir, "signed.stmt")
	if code, _, stderr := toot23Sign(t, trustees[0], unsigned, signed); code != 0 {
		t.Fatalf("sign with a trustee key: %s", stderr)
	}
	statement := toot23ParseStatement(t, signed)
	if got := len(statement.Signatures); got != 1 {
		t.Fatalf("signature lines = %d, want 1", got)
	}
	if !statement.CheckSignatures().Contains(trustees[0].key.PublicKey()) {
		t.Fatal("the trustee's signature is not cryptographically valid")
	}
	if _, err := statement.Authorize(root.OperatorKey, root.TrusteeKeys); !errors.Is(err, keys.ErrUnauthorized) {
		t.Fatalf("Authorize error = %v, want ErrUnauthorized", err)
	}

	code, showOut, stderr := toot23Run(t, "keys", "show", "--root", rootPath, signed)
	if code != 0 {
		t.Fatalf("show exit code = %d; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(showOut, "signature "+trustees[0].public+": valid") {
		t.Errorf("show did not report the trustee signature as valid:\n%s", showOut)
	}
	if !strings.Contains(showOut, "threshold: not met (new feed key: operator signature required)") {
		t.Errorf("show did not report the missing operator threshold:\n%s", showOut)
	}
}

func TestTOOT23ShowThresholds(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	newOperator := toot23NewParty(t, dir, "new-operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, _, _ := toot23Root(t, dir, trustees, operator, feedKey)

	unsigned := filepath.Join(dir, "unsigned.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "operator", "--root", rootPath, "--new", newOperator.public, "--out", unsigned); code != 0 {
		t.Fatalf("create operator statement: %s", stderr)
	}
	created := toot23ParseStatement(t, unsigned)
	if created.Activation != keys.ActivationDelayed {
		t.Fatalf("default activation = %q, want delayed", created.Activation)
	}

	current := unsigned
	for i := 0; i < 3; i++ {
		next := filepath.Join(dir, fmt.Sprintf("signed-%d.stmt", i+1))
		if code, _, stderr := toot23Sign(t, trustees[i], current, next); code != 0 {
			t.Fatalf("sign %d: %s", i+1, stderr)
		}
		current = next
	}
	code, showOut, stderr := toot23Run(t, "keys", "show", "--root", rootPath, current)
	if code != 0 {
		t.Fatalf("show three-signature operator statement: %s", stderr)
	}
	if !strings.Contains(showOut, "activation: delayed") || !strings.Contains(showOut, "threshold: met (3 trustees)") {
		t.Errorf("three-trustee threshold output:\n%s", showOut)
	}

	fourth := filepath.Join(dir, "signed-4.stmt")
	if code, _, stderr := toot23Sign(t, trustees[3], current, fourth); code != 0 {
		t.Fatalf("fourth sign: %s", stderr)
	}
	code, showOut, stderr = toot23Run(t, "keys", "show", "--root", rootPath, fourth)
	if code != 0 {
		t.Fatalf("show four-signature operator statement: %s", stderr)
	}
	if !strings.Contains(showOut, "threshold: met (4 or more trustees)") {
		t.Errorf("four-trustee threshold output:\n%s", showOut)
	}

	immediate := filepath.Join(dir, "immediate.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "operator", "--root", rootPath, "--new", newOperator.public, "--activation", "immediate", "--out", immediate); code != 0 {
		t.Fatalf("create immediate operator statement: %s", stderr)
	}
	immediateStatement := toot23ParseStatement(t, immediate)
	if immediateStatement.Activation != keys.ActivationImmediate {
		t.Fatalf("activation = %q, want immediate", immediateStatement.Activation)
	}
}

func TestTOOT23ShowUsesEarlierStatementsForTrusteeSet(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	replacement := toot23NewParty(t, dir, "replacement")
	rootPath, _, _ := toot23Root(t, dir, trustees, operator, feedKey)

	seq1 := filepath.Join(dir, "seq1.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", seq1); code != 0 {
		t.Fatalf("create seq1: %s", stderr)
	}
	seq1Signed := filepath.Join(dir, "seq1-signed.stmt")
	if code, _, stderr := toot23Sign(t, operator, seq1, seq1Signed); code != 0 {
		t.Fatalf("sign seq1: %s", stderr)
	}
	seq1ID := toot23ParseStatement(t, seq1Signed).StatementID()

	seq2 := filepath.Join(dir, "seq2.stmt")
	if code, _, stderr := toot23Run(t,
		"keys", "statement", "trustee",
		"--root", rootPath,
		"--replace", trustees[4].public,
		"--new", replacement.public,
		"--sequence", "2",
		"--previous", seq1ID,
		"--out", seq2,
	); code != 0 {
		t.Fatalf("create seq2: %s", stderr)
	}
	current := seq2
	for i := 0; i < 3; i++ {
		next := filepath.Join(dir, fmt.Sprintf("seq2-signed-%d.stmt", i+1))
		if code, _, stderr := toot23Sign(t, trustees[i], current, next); code != 0 {
			t.Fatalf("sign seq2 with trustee %d: %s", i+1, stderr)
		}
		current = next
	}
	seq2ID := toot23ParseStatement(t, current).StatementID()

	// The replacement trustee is now in force, so its signature counts on
	// the next statement while the replaced trustee's does not.
	seq3 := filepath.Join(dir, "seq3.stmt")
	if code, _, stderr := toot23Run(t,
		"keys", "statement", "trustee",
		"--root", rootPath,
		"--replace", trustees[3].public,
		"--new", toot23NewParty(t, dir, "replacement2").public,
		"--sequence", "3",
		"--previous", seq2ID,
		"--out", seq3,
	); code != 0 {
		t.Fatalf("create seq3: %s", stderr)
	}
	seq3Signed := seq3
	for i, signer := range []toot23Party{trustees[0], trustees[1], replacement} {
		next := filepath.Join(dir, fmt.Sprintf("seq3-signed-%d.stmt", i+1))
		if code, _, stderr := toot23Sign(t, signer, seq3Signed, next); code != 0 {
			t.Fatalf("sign seq3 with %s: %s", signer.public, stderr)
		}
		seq3Signed = next
	}

	code, showOut, stderr := toot23Run(t,
		"keys", "show",
		"--root", rootPath,
		"--statement", seq1Signed,
		"--statement", current,
		seq3Signed,
	)
	if code != 0 {
		t.Fatalf("show exit code = %d; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(showOut, "threshold: met (3 trustee signatures, need 3)") {
		t.Errorf("replacement trustee was not counted:\n%s", showOut)
	}

	// The replaced trustee no longer counts towards the threshold.
	oldSigner := filepath.Join(dir, "seq3-old-signer.stmt")
	if code, _, stderr := toot23Sign(t, trustees[4], seq3, oldSigner); code != 0 {
		t.Fatalf("sign seq3 with replaced trustee: %s", stderr)
	}
	code, showOut, stderr = toot23Run(t,
		"keys", "show",
		"--root", rootPath,
		"--statement", seq1Signed,
		"--statement", current,
		oldSigner,
	)
	if code != 0 {
		t.Fatalf("show old signer: %s", stderr)
	}
	if !strings.Contains(showOut, "threshold: not met") {
		t.Errorf("replaced trustee still counted:\n%s", showOut)
	}
}

func TestTOOT23ShowImmediateOperatorReplacement(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	newOperator := toot23NewParty(t, dir, "new-operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, _, _ := toot23Root(t, dir, trustees, operator, feedKey)

	seq1 := filepath.Join(dir, "seq1.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", seq1); code != 0 {
		t.Fatalf("create seq1: %s", stderr)
	}
	seq1Signed := filepath.Join(dir, "seq1-signed.stmt")
	if code, _, stderr := toot23Sign(t, operator, seq1, seq1Signed); code != 0 {
		t.Fatalf("sign seq1: %s", stderr)
	}
	seq1ID := toot23ParseStatement(t, seq1Signed).StatementID()

	seq2 := filepath.Join(dir, "seq2.stmt")
	if code, _, stderr := toot23Run(t,
		"keys", "statement", "operator",
		"--root", rootPath,
		"--new", newOperator.public,
		"--activation", "immediate",
		"--sequence", "2",
		"--previous", seq1ID,
		"--out", seq2,
	); code != 0 {
		t.Fatalf("create seq2: %s", stderr)
	}
	current := seq2
	for i := 0; i < 4; i++ {
		next := filepath.Join(dir, fmt.Sprintf("seq2-signed-%d.stmt", i+1))
		if code, _, stderr := toot23Sign(t, trustees[i], current, next); code != 0 {
			t.Fatalf("sign seq2 with trustee %d: %s", i+1, stderr)
		}
		current = next
	}
	seq2ID := toot23ParseStatement(t, current).StatementID()

	seq3 := filepath.Join(dir, "seq3.stmt")
	after := strings.Repeat("a", 52)
	if code, _, stderr := toot23Run(t,
		"keys", "statement", "feed-key",
		"--root", rootPath,
		"--new", feedKey.public,
		"--sequence", "3",
		"--previous", seq2ID,
		"--after", after,
		"--out", seq3,
	); code != 0 {
		t.Fatalf("create seq3: %s", stderr)
	}
	seq3Signed := filepath.Join(dir, "seq3-signed.stmt")
	if code, _, stderr := toot23Sign(t, newOperator, seq3, seq3Signed); code != 0 {
		t.Fatalf("sign seq3: %s", stderr)
	}

	code, showOut, stderr := toot23Run(t,
		"keys", "show",
		"--root", rootPath,
		"--statement", seq1Signed,
		"--statement", current,
		seq3Signed,
	)
	if code != 0 {
		t.Fatalf("show exit code = %d; stderr:\n%s", code, stderr)
	}
	for _, want := range []string{
		"after: " + after,
		"signature " + newOperator.public + ": valid",
		"threshold: met (operator key)",
	} {
		if !strings.Contains(showOut, want) {
			t.Errorf("show stdout lacks %q:\n%s", want, showOut)
		}
	}
}

func TestTOOT23ShowRootStatement(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, root, address := toot23Root(t, dir, trustees, operator, feedKey)

	code, stdout, stderr := toot23Run(t, "keys", "show", rootPath)
	if code != 0 {
		t.Fatalf("show root exit code = %d; stderr:\n%s", code, stderr)
	}
	for _, want := range []string{
		"kind: root statement",
		"statement id: " + root.StatementID(),
		"trustee 1: " + trustees[0].public,
		"trustee 5: " + trustees[4].public,
		"operator key: " + operator.public,
		"class: open",
		"content policy: " + root.PolicyHashText(),
		"signatures: none",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("show root lacks %q:\n%s", want, stdout)
		}
	}

	code, stdout, stderr = toot23Run(t, "keys", "show", "--feed-key", feedKey.public, rootPath)
	if code != 0 {
		t.Fatalf("show root with feed key hint: %s", stderr)
	}
	if !strings.Contains(stdout, "feed address: "+address) {
		t.Errorf("show root did not print the feed address:\n%s", stdout)
	}
}

func TestTOOT23OverwriteRefusals(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, _, _ := toot23Root(t, dir, trustees, operator, feedKey)

	unsigned := filepath.Join(dir, "unsigned.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", unsigned); code != 0 {
		t.Fatalf("create: %s", stderr)
	}
	original, err := os.ReadFile(unsigned)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.stmt")
	if err := os.WriteFile(other, []byte("keep this\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code, _, _ := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", unsigned); code == 0 {
		t.Fatal("statement command overwrote an existing file")
	}
	after, err := os.ReadFile(unsigned)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, original) {
		t.Fatal("statement command changed the existing file")
	}

	signed := filepath.Join(dir, "signed.stmt")
	if code, _, stderr := toot23Sign(t, operator, unsigned, signed); code != 0 {
		t.Fatalf("sign: %s", stderr)
	}
	signedData, err := os.ReadFile(signed)
	if err != nil {
		t.Fatal(err)
	}

	if code, _, _ := toot23Sign(t, operator, signed, other); code == 0 {
		t.Fatal("sign overwrote a different existing output")
	}
	otherData, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	if string(otherData) != "keep this\n" {
		t.Fatal("sign changed the other existing output")
	}

	if code, _, _ := toot23Sign(t, operator, signed, signed); code == 0 {
		t.Fatal("sign replaced the input without --in-place")
	}
	after, err = os.ReadFile(signed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, signedData) {
		t.Fatal("refused sign changed the input")
	}

	newOut := filepath.Join(dir, "new.stmt")
	if code, _, _ := toot23Sign(t, operator, signed, newOut, "--in-place"); code == 0 {
		t.Fatal("sign accepted --in-place with different --in and --out")
	}
	if _, err := os.Stat(newOut); !os.IsNotExist(err) {
		t.Fatalf("sign --in-place with different paths created %s", newOut)
	}
}

func TestTOOT23ErrorsAreOneLine(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, _, _ := toot23Root(t, dir, trustees, operator, feedKey)

	validStatement := filepath.Join(dir, "valid.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", validStatement); code != 0 {
		t.Fatalf("create: %s", stderr)
	}
	malformed := filepath.Join(dir, "malformed.stmt")
	if err := os.WriteFile(malformed, []byte("not a statement\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	otherDir := t.TempDir()
	otherTrustees := make([]toot23Party, keys.RootTrusteeCount)
	for i := range otherTrustees {
		otherTrustees[i] = toot23NewParty(t, otherDir, fmt.Sprintf("trustee%d", i+1))
	}
	otherRoot, _, _ := toot23Root(t, otherDir, otherTrustees, toot23NewParty(t, otherDir, "operator"), toot23NewParty(t, otherDir, "feed-key"))

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "statement needs a kind", args: []string{"keys", "statement"}, want: "a kind is required"},
		{name: "unknown statement kind", args: []string{"keys", "statement", "future"}, want: "unknown kind"},
		{name: "feed key flags", args: []string{"keys", "statement", "feed-key"}, want: "--root, --new and --out are required"},
		{name: "bad public key", args: []string{"keys", "statement", "feed-key", "--root", rootPath, "--new", "nope", "--out", filepath.Join(dir, "x")}, want: "--new"},
		{name: "zero sequence", args: []string{"keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--sequence", "0", "--out", filepath.Join(dir, "x")}, want: "--sequence must be at least 1"},
		{name: "missing previous", args: []string{"keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--sequence", "2", "--after", strings.Repeat("a", 52), "--out", filepath.Join(dir, "x")}, want: "--previous is required"},
		{name: "missing after", args: []string{"keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--sequence", "2", "--previous", strings.Repeat("b", 52), "--out", filepath.Join(dir, "x")}, want: "--after is required"},
		{name: "after on sequence 1", args: []string{"keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--after", strings.Repeat("a", 52), "--out", filepath.Join(dir, "x")}, want: "must not have an after anchor"},
		{name: "bad activation", args: []string{"keys", "statement", "operator", "--root", rootPath, "--new", operator.public, "--activation", "soon", "--out", filepath.Join(dir, "x")}, want: "--activation must be delayed or immediate"},
		{name: "sign needs flags", args: []string{"keys", "sign"}, want: "--key, --in and --out are required"},
		{name: "sign missing private key", args: []string{"keys", "sign", "--key", filepath.Join(dir, "missing.key"), "--in", validStatement, "--out", filepath.Join(dir, "x")}, want: "read private key"},
		{name: "sign malformed statement", args: []string{"keys", "sign", "--key", operator.path, "--in", malformed, "--out", filepath.Join(dir, "x")}, want: "malformed.stmt"},
		{name: "sign other root", args: []string{"keys", "sign", "--key", operator.path, "--in", validStatement, "--out", filepath.Join(dir, "x"), "--root", otherRoot}, want: "does not match root Statement ID"},
		{name: "show needs a file", args: []string{"keys", "show"}, want: "file is required"},
		{name: "show missing file", args: []string{"keys", "show", filepath.Join(dir, "missing.stmt")}, want: "read"},
		{name: "show malformed file", args: []string{"keys", "show", malformed}, want: "neither a root statement nor a key statement"},
		{name: "earlier needs root", args: []string{"keys", "show", "--statement", validStatement, validStatement}, want: "--root is required"},
		{name: "unknown flag", args: []string{"keys", "show", "--nope", validStatement}, want: "flag provided but not defined"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			code, _, stderr := toot23Run(t, test.args...)
			if code == 0 {
				t.Fatalf("exit code = 0, want non-zero; stderr:\n%s", stderr)
			}
			trimmed := strings.TrimSuffix(stderr, "\n")
			if trimmed == "" {
				t.Fatal("stderr is empty")
			}
			if strings.Contains(trimmed, "\n") {
				t.Fatalf("stderr has more than one line:\n%s", stderr)
			}
			if !strings.Contains(stderr, test.want) {
				t.Fatalf("stderr lacks %q: %s", test.want, stderr)
			}
		})
	}
}

func TestTOOT23KeysUsageListsOfflineSubcommands(t *testing.T) {
	code, _, stderr := toot23Run(t, "keys")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	for _, want := range []string{"statement feed-key", "statement trustee", "statement operator", "sign", "item", "show", "root", "new"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("keys usage lacks %q:\n%s", want, stderr)
		}
	}
}

func TestTOOT23StatementFeedBinding(t *testing.T) {
	// A statement whose feed field names another root must not verify
	// against the root file passed to show.
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, _, _ := toot23Root(t, dir, trustees, operator, feedKey)

	otherDir := t.TempDir()
	otherTrustees := make([]toot23Party, keys.RootTrusteeCount)
	for i := range otherTrustees {
		otherTrustees[i] = toot23NewParty(t, otherDir, fmt.Sprintf("trustee%d", i+1))
	}
	otherRootPath, _, _ := toot23Root(t, otherDir, otherTrustees, toot23NewParty(t, otherDir, "operator"), toot23NewParty(t, otherDir, "feed-key"))

	statement := filepath.Join(dir, "statement.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", statement); code != 0 {
		t.Fatalf("create: %s", stderr)
	}
	signed := filepath.Join(dir, "signed.stmt")
	if code, _, stderr := toot23Sign(t, operator, statement, signed); code != 0 {
		t.Fatalf("sign: %s", stderr)
	}

	code, stdout, stderr := toot23Run(t, "keys", "show", "--root", otherRootPath, signed)
	if code != 0 {
		t.Fatalf("show exit code = %d; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "threshold: not met (statement is for another feed)") {
		t.Errorf("show did not bind the statement to the root's feed:\n%s", stdout)
	}
}

func TestTOOT23StatementKindsAndFields(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	newKey := toot23NewParty(t, dir, "new-key")
	rootPath, root, _ := toot23Root(t, dir, trustees, operator, feedKey)

	feedKeyStatement := filepath.Join(dir, "feed-key.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", newKey.public, "--out", feedKeyStatement); code != 0 {
		t.Fatalf("feed-key: %s", stderr)
	}
	parsed := toot23ParseStatement(t, feedKeyStatement)
	if parsed.Kind != keys.KindNewFeedKey || !bytes.Equal(parsed.FeedKey, newKey.key.PublicKey()) {
		t.Fatalf("new-feed-key fields = %+v", parsed)
	}

	trusteeStatement := filepath.Join(dir, "trustee.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "trustee", "--root", rootPath, "--replace", trustees[0].public, "--new", newKey.public, "--out", trusteeStatement); code != 0 {
		t.Fatalf("trustee: %s", stderr)
	}
	parsed = toot23ParseStatement(t, trusteeStatement)
	if parsed.Kind != keys.KindNewTrustee || !bytes.Equal(parsed.Trustee, newKey.key.PublicKey()) || !bytes.Equal(parsed.Replaces, trustees[0].key.PublicKey()) {
		t.Fatalf("new-trustee fields = %+v", parsed)
	}

	operatorStatement := filepath.Join(dir, "operator.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "operator", "--root", rootPath, "--new", newKey.public, "--out", operatorStatement); code != 0 {
		t.Fatalf("operator: %s", stderr)
	}
	parsed = toot23ParseStatement(t, operatorStatement)
	if parsed.Kind != keys.KindNewOperatorKey || !bytes.Equal(parsed.Operator, newKey.key.PublicKey()) || parsed.Activation != keys.ActivationDelayed {
		t.Fatalf("new-operator-key fields = %+v", parsed)
	}
	if parsed.Feed != root.StatementID() {
		t.Fatalf("feed = %s, want %s", parsed.Feed, root.StatementID())
	}
}

func TestTOOT23SignRejectsOtherFeedRoot(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, _, _ := toot23Root(t, dir, trustees, operator, feedKey)

	statement := filepath.Join(dir, "statement.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", statement); code != 0 {
		t.Fatalf("create: %s", stderr)
	}

	otherDir := t.TempDir()
	otherTrustees := make([]toot23Party, keys.RootTrusteeCount)
	for i := range otherTrustees {
		otherTrustees[i] = toot23NewParty(t, otherDir, fmt.Sprintf("trustee%d", i+1))
	}
	otherRoot, _, _ := toot23Root(t, otherDir, otherTrustees, toot23NewParty(t, otherDir, "operator"), toot23NewParty(t, otherDir, "feed-key"))

	out := filepath.Join(dir, "signed.stmt")
	code, _, stderr := toot23Run(t, "keys", "sign", "--key", operator.path, "--in", statement, "--out", out, "--root", otherRoot)
	if code == 0 {
		t.Fatal("sign accepted a statement for another root's feed")
	}
	if !strings.Contains(stderr, "does not match root Statement ID") {
		t.Fatalf("stderr lacks feed mismatch reason: %s", stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("sign wrote a statement for the wrong feed: %v", err)
	}
}

func TestTOOT23PublicKeyFlagIsOptionalForShowAddress(t *testing.T) {
	dir := t.TempDir()
	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	operator := toot23NewParty(t, dir, "operator")
	feedKey := toot23NewParty(t, dir, "feed-key")
	rootPath, _, address := toot23Root(t, dir, trustees, operator, feedKey)

	statement := filepath.Join(dir, "statement.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", feedKey.public, "--out", statement); code != 0 {
		t.Fatalf("create: %s", stderr)
	}
	signed := filepath.Join(dir, "signed.stmt")
	if code, _, stderr := toot23Sign(t, operator, statement, signed); code != 0 {
		t.Fatalf("sign: %s", stderr)
	}

	code, stdout, stderr := toot23Run(t, "keys", "show", "--root", rootPath, signed)
	if code != 0 {
		t.Fatalf("show exit code = %d; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "feed address: not derivable from this file alone") {
		t.Errorf("show without a hint should say the address is not derivable:\n%s", stdout)
	}
	code, stdout, stderr = toot23Run(t, "keys", "show", "--root", rootPath, "--feed-key", feedKey.public, signed)
	if code != 0 {
		t.Fatalf("show with hint exit code = %d; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "feed address: "+address) {
		t.Errorf("show with hint lacks feed address:\n%s", stdout)
	}
}

func TestTOOT23ParseKeysFlagsKeepsPositionalOrder(t *testing.T) {
	flags := newKeysFlagSet("test", "usage\n", os.Stderr)
	root := flags.String("root", "", "")
	positional, code, ok := parseKeysFlags(flags, []string{"first", "--root", "r", "second"}, os.Stderr)
	if !ok || code != 0 {
		t.Fatalf("parse = %v, %d", positional, code)
	}
	if *root != "r" || len(positional) != 2 || positional[0] != "first" || positional[1] != "second" {
		t.Fatalf("root = %q, positional = %q", *root, positional)
	}
}

func TestTOOT23SignerKeyIsPublicOnly(t *testing.T) {
	dir := t.TempDir()
	key := toot23NewParty(t, dir, "key")
	data, err := os.ReadFile(key.path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "seed=") {
		t.Fatal("test key file has no seed")
	}

	trustees := []toot23Party{
		toot23NewParty(t, dir, "trustee1"),
		toot23NewParty(t, dir, "trustee2"),
		toot23NewParty(t, dir, "trustee3"),
		toot23NewParty(t, dir, "trustee4"),
		toot23NewParty(t, dir, "trustee5"),
	}
	rootPath, _, _ := toot23Root(t, dir, trustees, toot23NewParty(t, dir, "operator"), toot23NewParty(t, dir, "feed-key"))
	statement := filepath.Join(dir, "statement.stmt")
	if code, _, stderr := toot23Run(t, "keys", "statement", "feed-key", "--root", rootPath, "--new", key.public, "--out", statement); code != 0 {
		t.Fatalf("create: %s", stderr)
	}
	out := filepath.Join(dir, "signed.stmt")
	code, stdout, stderr := toot23Sign(t, key, statement, out)
	if code != 0 {
		t.Fatalf("sign: %s", stderr)
	}
	if strings.Contains(stdout, "seed=") || strings.Contains(stdout, string(data)) {
		t.Fatalf("sign printed private key material:\n%s", stdout)
	}
	if !strings.Contains(stdout, key.public) {
		t.Fatalf("sign did not print the public signer:\n%s", stdout)
	}
}
