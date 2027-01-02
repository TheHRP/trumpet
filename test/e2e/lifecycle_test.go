//go:build e2e

// Package e2e runs the trumpet binary through a feed's whole life on one
// computer, with real BitTorrent and DHT traffic on 127.0.0.1. `make e2e` runs it.
package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/place"
	"github.com/TheHRP/trumpet/internal/store"
)

const (
	isLinux = runtime.GOOS == "linux"

	megabyte = 1_000_000
	// followers is how many volunteers start, and survivors how many of them are
	// not killed.
	followers, survivors = 6, 3
	// space is a follower's budget: 55,000,000 bytes in the test's build. It has
	// room for every dataset, but a tenth of it is the reserve, so fill leaves out
	// the one with the worst score. A rescue may then use the reserve.
	space        = "55G"
	budget       = 55 * megabyte
	recordSize   = 6 * megabyte
	joinedByDay  = 9
	quarantine   = 30 * day
	collectionA  = "library"
	collectionB  = "records"
	splitFile    = "film/reel.bin"
	smallFile    = "texts/letter.txt"
	addedFile    = "texts/found-later.bin"
	leaveMessage = "every dataset has 5 verified holders from the post-stop check; the archive can stop seeding"
)

// archive is the publishing side: its folders, keys and feed address.
type archive struct {
	w                   *world
	keys, sources, work string
	address             string
	port                string
}

// follower is one volunteer.
type follower struct {
	*process
	dir string
	// missing is the dataset that fill leaves out.
	missing string
}

func TestLifecycle(t *testing.T) {
	w := newWorld(t)
	w.step("guard: %s", guardName)
	before, err := escapes()
	if err != nil {
		t.Fatal(err)
	}

	w.step("step 1: keys and a root statement, offline")
	a := newArchive(w, "archive")

	w.step("step 2: publish two collections, with a split file and a duplicate")
	a.writeSources()
	a.publishFirst(collectionA)
	listed := a.datasets()
	records := a.checkFirst(listed)
	seeder := a.seed("archive", "publish", "--seed-only")

	w.step("step 3: %d followers with a budget of %d bytes each", followers, budget)
	group := w.startFollowers(a, listed, records)
	w.wait("each follower to hold what the score rule predicts", 2*time.Minute, func() string {
		for _, f := range group {
			if missing := compareHeld(f, listed, f.missing); missing != "" {
				return missing
			}
		}
		return ""
	})

	w.step("step 4: survey, while the archive is stopped")
	// As soon as it has seen enough holders, the archive stops serving datasets to
	// check the others, and a survey would wait for it in vain.
	w.interrupt(seeder)
	w.wait("the survey to find every holder", 2*time.Minute, func() string {
		return checkSurvey(w, a, group, listed)
	})

	w.step("step 5: the seed-and-leave report of the restarted archive")
	seeder = a.seed("archive, restarted", "publish", "--seed-only")
	w.wait("5 verified holders of every dataset", 3*time.Minute, func() string {
		report := w.run("publish", "--seed-only", "--status", "--work-dir", a.work)
		for _, dataset := range listed {
			groups := regexp.MustCompile(`(?m)^dataset ` + dataset.DatasetID + ` .*: (\d+) of 5 verified holders`).FindStringSubmatch(report)
			if groups == nil || atoi(groups[1]) < 5 {
				return fmt.Sprintf("%s: %v", dataset.Name, groups)
			}
		}
		return ""
	})
	w.wait("the final check of the archive", 3*time.Minute, func() string {
		if _, groups := seeder.find(regexp.QuoteMeta(leaveMessage)); groups == nil {
			return "the line that says so"
		}
		return ""
	})
	w.interrupt(seeder)

	w.step("step 6: kill %d followers; the archive has left too", followers-survivors)
	for _, f := range group[survivors:] {
		w.kill(f.process)
	}
	group = group[:survivors]
	for _, f := range group {
		if exists(f.dir, f.missing) {
			t.Fatalf("%s holds %s before its rescue", f.name, f.missing)
		}
	}
	w.wait("the rescues", 5*time.Minute, func() string {
		for _, f := range group {
			if missing := compareHeld(f, listed, ""); missing != "" {
				return missing
			}
		}
		return ""
	})
	for _, f := range group {
		if _, groups := f.find(`^rescue: dataset ` + f.missing + ` .*joining`); groups == nil {
			t.Fatalf("%s holds %s, but not from a rescue", f.name, f.missing)
		}
		if used := diskUse(f.dir); used > budget {
			t.Fatalf("%s uses %d bytes, more than its budget of %d", f.name, used, budget)
		}
	}

	w.step("step 7: a second version, for followers that keep running")
	a.write(collectionA, addedFile, 1*megabyte)
	seeder = a.seed("archive, version 2", "publish", filepath.Join(a.sources, collectionA), "--collection", collectionA, "--weight", "1000")
	w.waitAdopted(seeder, group)
	added := newDatasets(a.datasets(), listed)
	if len(added) != 2 { // the new file's dataset and its catalog
		t.Fatalf("the second version added %d datasets, want 2: %v", len(added), added)
	}

	w.step("step 8: retire one dataset and delete another")
	retired, deleted, dropped := records[survivors], records[survivors+1], records[survivors+2]
	w.interrupt(seeder)
	entries := a.signEntries(retired, deleted)
	appended := time.Now()
	seeder = a.seed("archive, version 3", append([]string{"publish", "--append"}, entries...)...)
	w.waitAdopted(seeder, group)
	w.wait("the quarantine of the deleted dataset", time.Minute, func() string {
		for _, f := range group {
			if exists(f.dir, deleted) || !exists(f.dir, "quarantine", deleted) {
				return f.name
			}
		}
		return ""
	})
	for _, f := range group {
		// Only an eviction may remove a retired dataset that is held.
		if !exists(f.dir, retired) {
			t.Fatalf("%s erased the retired dataset", f.name)
		}
	}
	active := slices.DeleteFunc(a.datasets(), func(dataset index.Dataset) bool { return dataset.Status != index.StatusListed })
	// With room for everything, a new follower shows what is still wanted.
	late := w.follow(a, "late follower", "200G", place.ClientID(sha256.Sum256([]byte("TOOT-79 late follower"))))
	w.wait("the late follower to hold every listed dataset", 2*time.Minute, func() string { return compareHeld(late, active, "") })

	w.step("step 9: a local drop")
	dropper := group[0]
	output := w.run("drop", dropped, "--data-dir", dropper.dir)
	if exists(dropper.dir, dropped) || !strings.Contains(output, "Erased your copy of "+dropped) {
		t.Fatalf("the drop did not erase %s at once:\n%s", dropped, output)
	}
	checksAtDrop := dropper.checks()

	w.step("step 10: retrieve and rebuild on a fresh machine")
	source := tree(t, a.sources)
	for _, name := range []string{smallFile, splitFile} {
		path := collectionA + "/" + name
		out := filepath.Join(w.base, "retrieved", filepath.Base(name))
		w.run("retrieve", "--port", w.port(), a.address, "^"+regexp.QuoteMeta(path)+"$", out)
		sameTree(t, "retrieve "+path, tree(t, out), map[string]string{path: source[path]})
	}
	// Each records file is a dataset of its own.
	restorable := maps.Clone(source)
	for _, gone := range []string{retired, deleted} {
		delete(restorable, collectionB+"/"+a.recordFile(gone))
	}
	if len(restorable) != len(source)-2 {
		t.Fatal("the retired and the deleted dataset do not hold one file each")
	}
	rebuilt := filepath.Join(w.base, "rebuilt")
	w.run("rebuild", "--port", w.port(), a.address, rebuilt)
	sameTree(t, "rebuild", tree(t, rebuilt), restorable)

	w.step("step 11: recovery with stock tools only")
	recovered := filepath.Join(w.base, "recovered")
	recoverWithStockTools(t, a, late, recovered)
	sameTree(t, "recover.sh", tree(t, recovered), restorable)

	w.step("step 8, continued: the deleted dataset is erased when its quarantine is over")
	w.wait("the erase", quarantine+time.Minute, func() string {
		for _, f := range group {
			if _, groups := f.find(`^dataset erased: ` + deleted); groups == nil || exists(f.dir, "quarantine", deleted) {
				return f.name
			}
		}
		return ""
	})
	for _, f := range group {
		_, stopped := f.find(`^dataset stopped: ` + deleted + ` .* after (\d{4}-\d\d-\d\d \d\d:\d\d UTC)$`)
		if stopped == nil {
			t.Fatalf("%s did not say when it would erase the deleted dataset", f.name)
		}
		until, err := time.Parse("2006-01-02 15:04 MST", stopped[1])
		if err != nil {
			t.Fatal(err)
		}
		earliest := w.realTime(until)
		erased, _ := f.find(`^dataset erased: ` + deleted)
		// The time it printed has no seconds. A minute is 3 milliseconds here.
		if earliest.Add(5 * time.Millisecond).Before(appended.Add(quarantine)) {
			t.Fatalf("%s planned the erase %s after the delete, want at least %s", f.name, earliest.Sub(appended), quarantine)
		}
		if erased.at.Before(earliest) {
			t.Fatalf("%s erased the deleted dataset %s too early", f.name, earliest.Sub(erased.at))
		}
		w.step("%s erased it %.1fs after the delete; the quarantine is %s", f.name, erased.at.Sub(appended).Seconds(), quarantine)
	}

	w.step("step 7, continued: the erase and the drop made room for the new file")
	w.wait("the second version's datasets", time.Minute, func() string {
		for _, f := range group {
			for _, dataset := range added {
				if !exists(f.dir, dataset.DatasetID) {
					return f.name + ": " + dataset.Name
				}
			}
		}
		return ""
	})
	// The dropper has had room for the dropped dataset for many feed checks.
	if checks := dropper.checks() - checksAtDrop; checks < 10 {
		t.Fatalf("only %d feed checks since the drop", checks)
	}
	if exists(dropper.dir, dropped) || exists(dropper.dir, "partial", dropped) {
		t.Fatal("the dropped dataset was fetched again")
	}
	for _, id := range []string{retired, deleted} {
		if _, groups := late.find(id); groups != nil {
			t.Fatalf("the late follower touched a dataset that is not listed: %s", groups[0])
		}
	}

	for _, p := range append([]*process{seeder, late.process}, group[0].process, group[1].process, group[2].process) {
		w.interrupt(p)
	}
	after, err := escapes()
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the network guard saw %d attempts to reach an address outside loopback", after-before)
	}
	w.step("done")
}

func atoi(text string) int {
	number, _ := strconv.Atoi(text)
	return number
}

// newArchive makes an archive's keys, root statement and first key statement.
// They are new in every run: `trumpet keys` takes no seed. No dataset ID or score
// depends on them. Its files are in folder.
func newArchive(w *world, folder string) *archive {
	folder = filepath.Join(w.base, folder)
	a := &archive{
		w: w, port: w.port(), keys: filepath.Join(folder, "keys"),
		sources: filepath.Join(folder, "sources"), work: filepath.Join(folder, "work"),
	}
	if err := os.MkdirAll(a.keys, 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(a.key("policy.txt"), []byte("Generated test files only, for "+filepath.Base(folder)+".\n"), 0o644); err != nil {
		w.t.Fatal(err)
	}
	root := []string{"keys", "root", "--class", "open", "--policy", a.key("policy.txt"), "--out", a.key("root.txt")}
	public := func(name string) string { return strings.TrimSpace(w.run("keys", "new", "--out", a.key(name))) }
	for i := range keys.RootTrusteeCount {
		root = append(root, "--trustee", public(fmt.Sprintf("trustee-%d.key", i+1)))
	}
	feedKey := public("feed.key")
	root = append(root, "--operator", public("operator.key"), "--feed-key", feedKey)
	a.address, _, _ = strings.Cut(w.run(root...), "\n")
	if _, err := keys.ParseFeedAddress(a.address); err != nil {
		w.t.Fatalf("trumpet keys root printed no feed address: %v", err)
	}
	w.run("keys", "statement", "feed-key", "--root", a.key("root.txt"), "--new", feedKey, "--out", a.key("unsigned.txt"))
	w.run("keys", "sign", "--key", a.key("operator.key"), "--in", a.key("unsigned.txt"), "--out", a.key("statement.txt"))
	w.run("keys", "item", "--key", a.key("operator.key"), "--in", a.key("statement.txt"), "--out", a.key("statement.dht-item"))
	return a
}

func (a *archive) key(name string) string { return filepath.Join(a.keys, name) }

// write makes a source file. Its contents depend on its path only.
func (a *archive) write(collection, name string, size int) {
	a.w.t.Helper()
	path := filepath.Join(a.sources, collection, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		a.w.t.Fatal(err)
	}
	contents := make([]byte, size)
	_, _ = rand.NewChaCha8(sha256.Sum256([]byte("TOOT-79 " + collection + "/" + name))).Read(contents)
	if err := os.WriteFile(path, contents, 0o644); err != nil {
		a.w.t.Fatal(err)
	}
}

func (a *archive) writeSources() {
	a.write(collectionA, splitFile, 15*megabyte)
	a.write(collectionA, smallFile, 200_000)
	a.write(collectionA, "texts/notes.txt", 150_000)
	contents, err := os.ReadFile(filepath.Join(a.sources, collectionA, filepath.FromSlash(smallFile)))
	if err == nil {
		err = os.WriteFile(filepath.Join(a.sources, collectionA, "texts", "letter-copy.txt"), contents, 0o644)
	}
	if err != nil {
		a.w.t.Fatal(err)
	}
	for i := range followers {
		a.write(collectionB, fmt.Sprintf("box-%d.bin", i+1), recordSize)
	}
}

func (a *archive) publishFirst(collection string) {
	a.w.run("publish", filepath.Join(a.sources, collection), "--collection", collection, "--weight", "1000",
		"--work-dir", a.work, "--feed-key", a.key("feed.key"), "--root", a.key("root.txt"),
		"--policy", a.key("policy.txt"), "--key-statement", a.key("statement.txt"), "--no-seed")
	a.w.run("publish", filepath.Join(a.sources, collectionB), "--collection", collectionB, "--weight", "1",
		"--work-dir", a.work, "--feed-key", a.key("feed.key"), "--no-seed")
	item, err := os.ReadFile(a.key("statement.dht-item"))
	if err == nil {
		err = os.MkdirAll(filepath.Join(a.work, "dht-items"), 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(a.work, "dht-items", "statement.dht-item"), item, 0o644)
	}
	if err != nil {
		a.w.t.Fatal(err)
	}
}

// seed starts a publish command that goes on to seed.
func (a *archive) seed(name string, args ...string) *process {
	return a.w.launch(name, append(args, "--work-dir", a.work, "--feed-key", a.key("feed.key"), "--port", a.port)...)
}

// datasets reads the archive's index.
func (a *archive) datasets() []index.Dataset {
	a.w.t.Helper()
	address, err := keys.ParseFeedAddress(a.address)
	if err != nil {
		a.w.t.Fatal(err)
	}
	verified, err := index.VerifyDirectory(address, filepath.Join(a.work, "index"), time.Now())
	if err != nil {
		a.w.t.Fatal(err)
	}
	return verified.Log.State().Datasets
}

// checkFirst checks how the first version was packed, and returns the IDs of the
// records datasets.
func (a *archive) checkFirst(listed []index.Dataset) (records []string) {
	a.w.t.Helper()
	parts, letters := 0, 0
	for _, dataset := range listed {
		a.w.step("dataset %s: %s, %d bytes, weight %d", dataset.DatasetID, dataset.Name, dataset.Size, dataset.Weight)
		manifest := a.manifest(dataset.DatasetID)
		if strings.Contains(manifest, splitFile) {
			parts++
		}
		letters += strings.Count(manifest, "texts/letter")
		if dataset.Collection == collectionB {
			records = append(records, dataset.DatasetID)
		}
	}
	if parts != 2 {
		a.w.t.Fatalf("%s is in %d datasets, want its parts in 2", splitFile, parts)
	}
	if letters != 2 {
		a.w.t.Fatalf("the manifests name the duplicate file %d times, want both paths", letters)
	}
	if len(records) != followers {
		a.w.t.Fatalf("%d datasets in %s, want %d", len(records), collectionB, followers)
	}
	return records
}

func (a *archive) manifest(id string) string {
	contents, err := os.ReadFile(filepath.Join(a.work, "datasets", id, "manifest"))
	if err != nil {
		a.w.t.Fatal(err)
	}
	return string(contents)
}

// recordFile returns the name of the one file in a records dataset.
func (a *archive) recordFile(id string) string {
	name := regexp.MustCompile(`box-\d\.bin`).FindString(a.manifest(id))
	if name == "" {
		a.w.t.Fatalf("no records file in dataset %s", id)
	}
	return name
}

// signEntries signs a retire and a delete away from the work directory, as an
// operator does.
func (a *archive) signEntries(retired, deleted string) (paths []string) {
	head := a.key("head.txt")
	a.w.run("publish", "--export-head", head, "--work-dir", a.work)
	paths = []string{a.key("retire.entry"), a.key("delete.entry")}
	a.w.run("keys", "entry", "retire", "--dataset", retired, "--head", head, "--key", a.key("operator.key"), "--out", paths[0])
	a.w.run("keys", "entry", "delete", "--dataset", deleted, "--head", head, "--key", a.key("operator.key"), "--out", paths[1], "--previous", paths[0])
	return paths
}

// chooseClientID returns a client ID, always the same one, with which fill leaves
// out exactly the dataset missing. A volunteer's client ID is random; here it is
// chosen, so that every dataset has five followers and each survivor has a rescue
// that it joins within joinedByDay days.
func chooseClientID(w *world, number int, listed []index.Dataset, missing string) place.ClientID {
	w.t.Helper()
	raw, err := hex.DecodeString(missing)
	if err != nil {
		w.t.Fatal(err)
	}
	for try := range 1_000_000 {
		id := place.ClientID(sha256.Sum256(fmt.Appendf(nil, "TOOT-79 follower %d try %d", number, try)))
		if u := place.U(id, place.DatasetID(raw)); u > joinedByDay/100.0 {
			continue
		}
		result := place.Fill(place.FillInput{ClientID: id, Datasets: listed, Budget: budget, Reserve: place.ReserveFor(budget)})
		if len(result.WantedIDs) == len(listed)-1 && !slices.Contains(result.WantedIDs, missing) {
			return id
		}
	}
	w.t.Fatalf("no client ID for follower %d", number)
	return place.ClientID{}
}

func (w *world) startFollowers(a *archive, listed []index.Dataset, records []string) (group []*follower) {
	for i := range followers {
		f := w.follow(a, fmt.Sprintf("follower %d", i+1), space, chooseClientID(w, i+1, listed, records[i]))
		f.missing = records[i]
		group = append(group, f)
	}
	return group
}

// follow starts a volunteer with a given client ID.
func (w *world) follow(a *archive, name, space string, id place.ClientID) *follower {
	w.t.Helper()
	f := &follower{dir: filepath.Join(w.base, strings.ReplaceAll(name, " ", "-"))}
	data, err := store.Open(f.dir)
	if err == nil {
		_, err = data.LoadDurable(w.epoch)
		data.Close()
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(f.dir, "client-id"), fmt.Appendf(nil, "trumpet-client-id 1\n%x\ncreated=%d\n", id[:], w.epoch.Unix()), 0o600)
	}
	if err != nil {
		w.t.Fatalf("prepare the data directory of %s: %v", name, err)
	}
	f.process = w.launch(name, "follow", a.address, "--space", space, "--data-dir", f.dir, "--port", w.port())
	return f
}

// checks returns how many feed checks the follower has reported.
func (f *follower) checks() (count int) {
	for _, line := range f.output() {
		if strings.HasPrefix(line.text, "datasets held: ") {
			count++
		}
	}
	return count
}

// compareHeld says how the datasets in a follower's data directory differ from
// want without the dataset except, or "".
func compareHeld(f *follower, want []index.Dataset, except string) string {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return err.Error()
	}
	held := make(map[string]bool)
	for _, entry := range entries {
		if store.ValidDatasetID(entry.Name()) {
			held[entry.Name()] = true
		}
	}
	for _, dataset := range want {
		if dataset.DatasetID == except {
			continue
		}
		if !held[dataset.DatasetID] {
			return fmt.Sprintf("%s does not hold %s", f.name, dataset.Name)
		}
		delete(held, dataset.DatasetID)
	}
	for id := range held {
		return fmt.Sprintf("%s holds %s", f.name, id)
	}
	return ""
}

func newDatasets(now, before []index.Dataset) []index.Dataset {
	return slices.DeleteFunc(now, func(dataset index.Dataset) bool {
		return slices.ContainsFunc(before, func(old index.Dataset) bool { return old.DatasetID == dataset.DatasetID })
	})
}

// waitAdopted waits until every follower has adopted the index that the archive
// has just put in the DHT.
func (w *world) waitAdopted(seeder *process, group []*follower) {
	w.t.Helper()
	w.wait("the new index", 2*time.Minute, func() string {
		_, groups := seeder.find(`^index info hash: ([0-9a-f]{40})$`)
		if groups == nil {
			return "the archive's new index"
		}
		for _, f := range group {
			if _, adopted := f.find(`^index adopted: ` + groups[1]); adopted == nil {
				return f.name
			}
		}
		return ""
	})
}

// checkSurvey compares a survey with what each process holds, and returns what
// is missing, or "" when the survey found every expected holder.
func checkSurvey(w *world, a *archive, group []*follower, listed []index.Dataset) string {
	w.t.Helper()
	output := w.run("survey", a.address, "--format", "tsv", "--piece-check", "--lookups-per-second", "50")
	full, files := make(map[string]int), make(map[string]int)
	var columns []string
	for text := range strings.Lines(output) {
		fields := strings.Split(strings.TrimSuffix(text, "\n"), "\t")
		if fields[0] == "record" {
			columns = fields
		}
		get := func(name string) string {
			if i := slices.Index(columns, name); i >= 0 && i < len(fields) {
				return fields[i]
			}
			return ""
		}
		switch fields[0] {
		case "dataset":
			full[get("dataset_id")] = min(atoi(get("full_groups")), atoi(get("piece_checked_groups")))
		case "file":
			files[get("collection")+"/"+get("path")] = min(atoi(get("full_groups")), atoi(get("piece_checked_groups")))
		}
	}
	var missing []string
	for _, dataset := range listed {
		expected := 0
		for _, f := range group {
			if f.missing != dataset.DatasetID {
				expected++
			}
		}
		w.step("survey: %s: %d holders served a correct piece, %d expected", dataset.Name, full[dataset.DatasetID], expected)
		if full[dataset.DatasetID] < expected {
			missing = append(missing, fmt.Sprintf("%s has %d of %d holders", dataset.Name, full[dataset.DatasetID], expected))
		}
	}
	if path := collectionA + "/" + splitFile; files[path] < followers {
		missing = append(missing, fmt.Sprintf("the split file %s has %d of %d holders", path, files[path], followers))
	}
	if len(missing) > 0 {
		return strings.Join(missing, "; ") + ":\n" + output
	}
	return ""
}

// recoverWithStockTools runs scripts/recover.sh on a follower's data directory,
// with no trumpet binary on the path.
func recoverWithStockTools(t *testing.T, a *archive, from *follower, out string) {
	t.Helper()
	// The system's own folders. macOS 14 has no sha256sum and has shasum;
	// macOS 15.2 has sha256sum in /sbin.
	const path = "/usr/bin:/bin:/usr/sbin:/sbin"
	hasChecksum := false
	for _, folder := range filepath.SplitList(path) {
		if exists(folder, "trumpet") {
			t.Fatalf("there is a trumpet binary in %s", folder)
		}
		if exists(folder, "sha256sum") || exists(folder, "shasum") {
			hasChecksum = true
		}
	}
	if !hasChecksum {
		t.Fatalf("recover.sh needs sha256sum or shasum, and %s has neither", path)
	}
	versions := filepath.Join(from.dir, "feeds", a.address, "index")
	pointer, err := os.ReadFile(filepath.Join(versions, "current"))
	if err != nil {
		t.Fatal(err)
	}
	current := regexp.MustCompile(`(?m)^[0-9a-f]{40}$`).FindString(string(pointer))
	script, err := filepath.Abs("../../scripts/recover.sh")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("/bin/sh", script, filepath.Join(versions, current), from.dir, out)
	command.Env = []string{"PATH=" + path}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("recover.sh: %v\n%s", err, output)
	}
}
