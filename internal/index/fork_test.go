package index

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

var forkNow = time.Unix(1700000000, 0).UTC()

// forkFeed is one feed of these tests: a fork, or the feed it adopts.
type forkFeed struct {
	root       keys.RootStatement
	operator   keys.Key
	feedKey    keys.Key
	statements []keys.Statement
	dir        string
}

func forkKey(t *testing.T, role string) keys.Key {
	t.Helper()
	seed := sha256.Sum256([]byte("trumpet TOOT-72 test vector: " + role))
	key, err := keys.NewFromSeed(seed[:])
	forkCheck(t, err)
	return key
}

func forkCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f forkFeed) address(t *testing.T) keys.FeedAddress {
	t.Helper()
	address, err := keys.NewFeedAddress(f.root.Bytes(), f.feedKey.PublicKey())
	forkCheck(t, err)
	return address
}

func (f forkFeed) verify(t *testing.T) DirectoryVerification {
	t.Helper()
	verified, err := VerifyDirectory(f.address(t), f.dir, forkNow)
	forkCheck(t, err)
	return verified
}

// write adds one version to the feed's directory.
func (f forkFeed) write(t *testing.T, args ...any) {
	t.Helper()
	forkCheck(t, WriteDirectory(append([]any{f.dir, f.root, f.statements, dir29ImplPolicy}, args...)...))
}

func addEntry(t *testing.T, previous string, number byte, key keys.Key) Entry {
	t.Helper()
	id := strings.Repeat("0", 39) + string("0123456789abcdef"[number])
	entry, err := NewAdd(previous, id, "demo-00000"+string("0123456789"[number]), 4096, "demo", 1, key)
	forkCheck(t, err)
	return entry
}

// oldTenEntries is the worked nine-entry log in two segments, and a tenth
// entry in a third: the old operator's delete of dataset A.
func oldTenEntries(t *testing.T) (forkFeed, []Entry) {
	t.Helper()
	operator := testKey(t, operatorSeedHex)
	feedKey := testKey(t, feedKey2SeedHex)
	entries := parseWorkedEntries(t)
	last, err := NewDelete(entries[8].Hash(), entries[0].DatasetID, operator)
	forkCheck(t, err)
	old := forkFeed{root: dir29ImplRoot(t), operator: operator, feedKey: feedKey, statements: dir29ImplStatements(t), dir: t.TempDir()}
	all := append(slices.Clone(entries[:]), last)
	old.write(t, [][]Entry{all[:4], all[4:9], all[9:]})
	return old, all
}

// newFork starts a fork of the feed whose index is in oldDir.
func newFork(t *testing.T, name, oldDir, cutoff string) (forkFeed, Adoption) {
	t.Helper()
	adoption, err := Adopt(oldDir, cutoff, forkNow)
	forkCheck(t, err)
	fork := forkFeed{operator: forkKey(t, name+" operator"), feedKey: forkKey(t, name+" feed key 1"), dir: t.TempDir()}
	var trustees []ed25519.PublicKey
	for _, number := range []string{"1", "2", "3"} {
		trustees = append(trustees, forkKey(t, name+" trustee "+number).PublicKey())
	}
	policy := sha256.Sum256(dir29ImplPolicy)
	fork.root, err = keys.NewForkRootStatement(trustees, fork.operator.PublicKey(), "open", policy[:], adoption.Names)
	forkCheck(t, err)
	rootID := fork.root.StatementID()
	first, err := keys.NewFeedKeyStatement(rootID, 1, rootID, fork.feedKey.PublicKey())
	forkCheck(t, err)
	first, err = first.AddSignatureChecked(fork.operator)
	forkCheck(t, err)
	fork.statements = []keys.Statement{first}
	fork.write(t, adoption.Segments, adoption.Feeds)
	return fork, adoption
}

// TestForkMatchesTheWorkedVector uses the bytes in ARCHITECTURE.md, "Worked
// test vector for key compromise".
func TestForkMatchesTheWorkedVector(t *testing.T) {
	old, entries := oldTenEntries(t)
	fork, _ := newFork(t, "fork", old.dir, entries[5].Hash())
	const root = "trumpet-root 2\n" +
		"trustee=35j5szwaeu5ouywu7u2diiiqdzumjhbye5ustigvlya64ekg74oq trustee=ajbtisgczr4cy5c6fw4xxw2774mrs5rivyctlgeyfawhjcb345mq trustee=free2bdsixmm3vszahak5wtxj5oco4u5ji3wllua2xxvist3zfpa operator=b4zlxskwnwmhygnvteww5gwpxv6kgfsc4mjcjobxp57h3ov2kmja class=open policy=5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga adopts=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq statements=gqftoi2kd3xrguuqqczg4xmb5pz3exrtq6o6wjdjr5335v7ebhaq cutoff=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q\n"
	if got := string(fork.root.Bytes()); got != root {
		t.Fatalf("root =\n%s\nwant\n%s", got, root)
	}
	if got := fork.root.StatementID(); got != "hyaoffw3mkqqlapgjgj2xwcktjnr7ewzulhv5shy2vddxchvoalq" {
		t.Fatalf("root Statement ID = %s", got)
	}
	parsed, err := keys.ParseRootStatement([]byte(root))
	if err != nil || parsed.Adoption != fork.root.Adoption || len(parsed.TrusteeKeys) != 3 {
		t.Fatalf("parsed = %+v, %v", parsed, err)
	}
	const address = "trumpet1-7r0e55pvcaggb0f6969tqp2ak9dhz4psmb7nxj7rtn33q27ne0bpxygfx5z68t7pe87e07re8frsxfjm8t5vp5nphrzcc7z8c6yszsg-apmr7m8"
	if got := fork.address(t).String(); got != address {
		t.Fatalf("address = %s", got)
	}
	if got := fork.statements[0].StatementID(); got != "paiuabrycqagor56pwzbkft36lyxfzg2rdp6o3nbytobqo4bofta" {
		t.Fatalf("sequence 1 = %s", got)
	}

	// The fork's entry 7 lists dataset C again with the old body, so only the
	// signer differs.
	seventh := addEntry(t, entries[5].Hash(), 3, fork.feedKey)
	if seventh.Hash() != "egjsoogi4mxfyopbbwth6nfsyh4cvn2aki3qmxluvwagtxh3tfeq" || seventh.Hash() != entries[6].Hash() {
		t.Fatalf("entry 7 = %s, old entry 7 = %s", seventh.Hash(), entries[6].Hash())
	}
	fork.write(t, []Entry{seventh})
	verified := fork.verify(t)
	if row, ok := verified.Log.State().Dataset(seventh.DatasetID); !ok || row.Status != StatusListed || len(verified.Ignored) != 0 {
		t.Fatalf("dataset C = %+v, ignored = %v", row, verified.Ignored)
	}
}

// The fork's state at every possible cutoff is the old feed's state there. The
// old feed's private keys are not used: Adopt reads only the directory.
func TestForkStateEqualsTheOldStateAtTheCutoff(t *testing.T) {
	old, entries := oldTenEntries(t)
	before := readTree(t, old.dir)
	for n := 1; n <= len(entries); n++ {
		cutoff := entries[n-1].Hash()
		fork, adoption := newFork(t, "fork", old.dir, cutoff)
		verified := fork.verify(t)

		at := forkFeed{root: old.root, feedKey: old.feedKey, dir: t.TempDir(), statements: old.statements[:1]}
		if n >= 6 {
			at.statements = old.statements
		}
		at.write(t, slices.Clone(entries[:n]))
		want := at.verify(t).Log.State()
		// How entries are cut into segments is not part of the state.
		got := verified.Log.State()
		for i := range want.Datasets {
			want.Datasets[i].Segment, want.Datasets[i].AddSegment = got.Datasets[i].Segment, got.Datasets[i].AddSegment
		}
		if !reflect.DeepEqual(got.Datasets, want.Datasets) || len(got.Ignored) != 0 {
			t.Fatalf("cutoff %d: state = %+v, want %+v; ignored %v", n, got.Datasets, want.Datasets, got.Ignored)
		}
		if verified.Head != cutoff || len(adoption.Left) != len(entries)-n {
			t.Fatalf("cutoff %d: head %s, %d entries left out", n, verified.Head, len(adoption.Left))
		}
		if files, err := DirectoryFileOrder(fork.dir); err != nil || ValidateDirectoryFileOrderContents(fork.dir, files) != nil {
			t.Fatalf("cutoff %d: file order %v, %v", n, files, err)
		}
	}
	if !reflect.DeepEqual(before, readTree(t, old.dir)) {
		t.Fatal("forking changed the old index")
	}
}

func TestForkCarriesWholeSegmentsUnchanged(t *testing.T) {
	old, entries := oldTenEntries(t)
	fork, adoption := newFork(t, "fork", old.dir, entries[5].Hash())
	oldFiles, files := readTree(t, old.dir), readTree(t, fork.dir)
	if files["segments/000001"] != oldFiles["segments/000001"] {
		t.Fatal("a whole old segment is not byte-identical")
	}
	if second := files["segments/000002"]; !strings.HasPrefix(oldFiles["segments/000002"], second) || second == oldFiles["segments/000002"] {
		t.Fatal("the last adopted segment is not the old one cut at the cutoff")
	}
	first := "adopted/key-statements/1-" + old.statements[0].StatementID() + ".txt"
	second := "adopted/key-statements/2-" + old.statements[1].StatementID() + ".txt"
	own := "key-statements/1-" + fork.statements[0].StatementID() + ".txt"
	want := []string{"root.txt", "policy.txt", "adopted/root.txt", first, second, own, "segments/000001", "segments/000002", "padding/2-1"}
	if order, err := DirectoryFileOrder(fork.dir); err != nil || !slices.Equal(order, want) {
		t.Fatalf("file order = %v, %v; want %v", order, err, want)
	}
	if files["adopted/root.txt"] != oldFiles["root.txt"] {
		t.Fatal("the old root statement changed")
	}
	// The old delete after the cutoff is left out, so A keeps its state at 6.
	if last := adoption.Left[len(adoption.Left)-1]; last.Position != 10 || last.Entry.Kind != KindDelete {
		t.Fatalf("last entry left out = %+v", last)
	}
}

func TestOnlyTheForksKeysCountAfterTheCutoff(t *testing.T) {
	old, entries := oldTenEntries(t)
	fork, _ := newFork(t, "fork", old.dir, entries[5].Hash())
	oldAdd := addEntry(t, entries[5].Hash(), 4, old.feedKey)
	oldDelete, err := NewDelete(oldAdd.Hash(), entries[1].DatasetID, old.operator)
	forkCheck(t, err)
	ownAdd := addEntry(t, oldDelete.Hash(), 5, fork.feedKey)
	ownRetire, err := NewRetire(ownAdd.Hash(), entries[1].DatasetID, fork.operator)
	forkCheck(t, err)
	fork.write(t, []Entry{oldAdd, oldDelete, ownAdd, ownRetire})

	log := fork.verify(t).Log
	var ignored []int
	for _, entry := range log.Ignored {
		ignored = append(ignored, entry.Position)
	}
	if !slices.Equal(ignored, []int{7, 8}) {
		t.Fatalf("ignored = %v, want the old keys' entries 7 and 8", log.Ignored)
	}
	state := log.State()
	if _, listed := state.Dataset(oldAdd.DatasetID); listed {
		t.Fatal("an add by the old feed key after the cutoff counted")
	}
	if row, _ := state.Dataset(entries[1].DatasetID); row.Status != StatusRetired {
		t.Fatalf("dataset B = %s, want retired by the fork's operator", row.Status)
	}
	if row, _ := state.Dataset(ownAdd.DatasetID); row.Status != StatusListed {
		t.Fatalf("the fork's own add = %s", row.Status)
	}
}

// A fork's second feed key may be anchored at the cutoff, because that is an
// entry. In any other feed a second key cannot be anchored at the root.
func TestForkReplacesItsFeedKeyAtTheCutoff(t *testing.T) {
	old, entries := oldTenEntries(t)
	cutoff := entries[5].Hash()
	fork, _ := newFork(t, "fork", old.dir, cutoff)
	next := forkKey(t, "fork feed key 2")
	second, err := keys.NewFeedKeyStatement(fork.root.StatementID(), 2, fork.statements[0].StatementID(), next.PublicKey(), cutoff)
	forkCheck(t, err)
	second, err = second.AddSignatureChecked(fork.operator)
	forkCheck(t, err)
	fork.statements = append(fork.statements, second)
	fork.write(t, []Entry{addEntry(t, cutoff, 3, next)})
	if verified := fork.verify(t); len(verified.Log.Ignored) != 0 {
		t.Fatalf("ignored = %v", verified.Log.Ignored)
	}
}

func TestForkOfAFork(t *testing.T) {
	old, entries := oldTenEntries(t)
	first, _ := newFork(t, "fork", old.dir, entries[7].Hash())
	own := addEntry(t, entries[7].Hash(), 4, first.feedKey)
	first.write(t, []Entry{own, addEntry(t, own.Hash(), 5, first.feedKey)})

	// At the first fork's own cutoff, and later.
	for _, cutoff := range []string{entries[7].Hash(), own.Hash()} {
		second, _ := newFork(t, "second fork", first.dir, cutoff)
		added := addEntry(t, cutoff, 6, second.feedKey)
		second.write(t, []Entry{added})
		verified := second.verify(t)
		if len(verified.Ignored) != 0 || verified.Head != added.Hash() {
			t.Fatalf("ignored = %v, head = %s", verified.Ignored, verified.Head)
		}
		if _, err := os.Stat(filepath.Join(second.dir, "adopted", "adopted", "root.txt")); err != nil {
			t.Fatal(err)
		}
		if order, err := DirectoryFileOrder(second.dir); err != nil || ValidateDirectoryFileOrderContents(second.dir, order) != nil {
			t.Fatalf("file order = %v, %v", order, err)
		}
	}
	// Nine feeds inside each other are one too many, for the writer as well.
	last, dir := first, first.dir
	for depth := 2; depth <= MaxAdoptedDepth; depth++ {
		last, _ = newFork(t, "deep fork "+strings.Repeat("x", depth), dir, entries[7].Hash())
		dir = last.dir
	}
	last.verify(t)
	if _, err := Adopt(dir, entries[7].Hash(), forkNow); !errors.Is(err, ErrAdoption) {
		t.Fatalf("a ninth adopted feed: %v", err)
	}
	if err := WriteDirectory(t.TempDir(), last.root, last.statements, dir29ImplPolicy, make([]AdoptedFeed, MaxAdoptedDepth+1)); !errors.Is(err, ErrAdoption) || !strings.Contains(err.Error(), "more than 8 adopted folders") {
		t.Fatalf("writing nine adopted feeds: %v", err)
	}
	// Before it, the older feed is the one to fork.
	if _, err := Adopt(first.dir, entries[4].Hash(), forkNow); !errors.Is(err, ErrAdoption) || !strings.Contains(err.Error(), old.root.StatementID()) {
		t.Fatalf("cutoff before the first fork's own: %v", err)
	}
}

// Every change to the adopted part breaks verification from the fork's address.
func TestForkRefusesAnAlteredAdoptedPart(t *testing.T) {
	old, entries := oldTenEntries(t)
	statement := "key-statements/2-" + old.statements[1].StatementID() + ".txt"
	for name, change := range map[string]func(t *testing.T, dir string){
		"entry": func(t *testing.T, dir string) {
			replaceInFile(t, filepath.Join(dir, "segments/000001"), "size=1048576", "size=1048577")
		},
		"cutoff entry missing": func(t *testing.T, dir string) {
			segment, err := EncodeSegment(entries[4:5])
			forkCheck(t, err)
			forkCheck(t, os.WriteFile(filepath.Join(dir, "segments/000002"), segment, 0o644))
		},
		"old root": func(t *testing.T, dir string) {
			replaceInFile(t, filepath.Join(dir, "adopted/root.txt"), "class=open", "class=shut")
		},
		"statement removed": func(t *testing.T, dir string) {
			forkCheck(t, os.Remove(filepath.Join(dir, "adopted", statement)))
		},
		"statement added": func(t *testing.T, dir string) {
			extra, err := keys.NewFeedKeyStatement(old.root.StatementID(), 3, old.statements[1].StatementID(), forkKey(t, "x").PublicKey(), entries[5].Hash())
			forkCheck(t, err)
			extra, err = extra.AddSignatureChecked(old.operator)
			forkCheck(t, err)
			forkCheck(t, os.WriteFile(filepath.Join(dir, "adopted", KeyStatementPath(extra)), extra.Encode(), 0o644))
		},
		"statement signature removed": func(t *testing.T, dir string) {
			name := filepath.Join(dir, "adopted", statement)
			body, _, _ := strings.Cut(string(dir29ImplRead(t, name)), "signature ")
			forkCheck(t, os.WriteFile(name, []byte(body), 0o644))
		},
		"adopted folder removed": func(t *testing.T, dir string) {
			forkCheck(t, os.RemoveAll(filepath.Join(dir, "adopted")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			fork, _ := newFork(t, "fork", old.dir, entries[5].Hash())
			change(t, fork.dir)
			if _, err := VerifyDirectory(fork.address(t), fork.dir, forkNow); err == nil {
				t.Fatal("the altered index verified")
			}
		})
	}
}

func TestCutoffThatIsNotInTheOldLog(t *testing.T) {
	old, entries := oldTenEntries(t)
	unknown := HashBody([]byte("not an entry"))
	if _, err := Adopt(old.dir, unknown, forkNow); !errors.Is(err, ErrCutoffNotInLog) {
		t.Fatalf("Adopt = %v, want ErrCutoffNotInLog", err)
	}
	// A root that names it, with everything else right, does not verify.
	fork, adoption := newFork(t, "fork", old.dir, entries[5].Hash())
	names := adoption.Names
	names.Cutoff = unknown
	var err error
	fork.root, err = keys.NewForkRootStatement(fork.root.TrusteeKeys, fork.root.OperatorKey, "open", fork.root.PolicyHash, names)
	forkCheck(t, err)
	fork.statements, fork.dir = nil, t.TempDir()
	fork.write(t, adoption.Segments, adoption.Feeds)
	if _, err := VerifyDirectory(fork.address(t), fork.dir, forkNow); !errors.Is(err, ErrCutoffNotInLog) || !errors.Is(err, ErrStep4) {
		t.Fatalf("VerifyDirectory = %v, want ErrCutoffNotInLog in the log step", err)
	}
}

// A statement that this release cannot apply is refused when it reaches back
// before the cutoff, and left out when it counts only after it.
func TestForkOfAFeedWithAnOperatorReplacement(t *testing.T) {
	old, entries := oldTenEntries(t)
	statement, err := keys.NewOperatorKeyStatement(old.root.StatementID(), 3, old.statements[1].StatementID(), forkKey(t, "thief").PublicKey(), keys.ActivationImmediate)
	forkCheck(t, err)
	body := strings.TrimSuffix(string(statement.SignedBytes()), "\n") + " after=" + entries[7].Hash() + "\n"
	statement, err = keys.ParseStatement([]byte(body))
	forkCheck(t, err)
	for _, seed := range []string{trustee1SeedHex, trustee2SeedHex, trustee3SeedHex, local27Trustee4SeedHex} {
		trustee := testKey(t, seed)
		statement, err = statement.AddSignatureChecked(trustee)
		forkCheck(t, err)
	}
	old.statements = append(old.statements, statement)
	old.write(t)

	adoption, err := Adopt(old.dir, entries[6].Hash(), forkNow)
	forkCheck(t, err)
	if got := adoption.Feeds[0].Statements; len(got) != 2 {
		t.Fatalf("adopted %d statements, want the 2 anchored at or before the cutoff", len(got))
	}
	if _, err := Adopt(old.dir, entries[8].Hash(), forkNow); !errors.Is(err, ErrAdoptedStatement) {
		t.Fatalf("Adopt after the replacement = %v, want ErrAdoptedStatement", err)
	}
}

// The co-signature threshold follows the number of trustees in force.
func TestCoSignedDeleteWithThreeTrustees(t *testing.T) {
	old, entries := oldTenEntries(t)
	fork, _ := newFork(t, "fork", old.dir, entries[5].Hash())
	previous, dataset := entries[5].Hash(), entries[1].DatasetID
	var batch []Entry
	for signers := 1; signers <= 3; signers++ {
		entry, err := NewDelete(previous, dataset, fork.operator)
		forkCheck(t, err)
		for _, number := range []string{"1", "2", "3"}[:signers] {
			entry, err = entry.AddSignature(forkKey(t, "fork trustee "+number))
			forkCheck(t, err)
		}
		batch = append(batch, entry)
		previous = entry.Hash()
	}
	fork.write(t, batch)
	log := fork.verify(t).Log
	if len(log.Ignored) != 1 || log.Ignored[0].Position != 7 {
		t.Fatalf("ignored = %v, want only the delete with one trustee", log.Ignored)
	}
	if row, _ := log.State().Dataset(dataset); !row.CoSigned {
		t.Fatalf("dataset = %+v, want a co-signed delete", row)
	}
}

func replaceInFile(t *testing.T, name, old, new string) {
	t.Helper()
	data := dir29ImplRead(t, name)
	if !bytes.Contains(data, []byte(old)) {
		t.Fatalf("%s does not contain %q", name, old)
	}
	forkCheck(t, os.WriteFile(name, bytes.Replace(data, []byte(old), []byte(new), 1), 0o644))
}

func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	forkCheck(t, filepath.WalkDir(dir, func(name string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(dir, name)
		files[filepath.ToSlash(relative)] = string(dir29ImplRead(t, name))
		return err
	}))
	return files
}
