package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/store"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const testPolicy = "Carry public-domain works only.\n\tNo exceptions — ever.\r\nEnd"

// followHarness is one published feed on a fake swarm and one volunteer's
// data directory.
type followHarness struct {
	t       *testing.T
	swarm   *swarm.FakeSwarm
	address string
	index   [20]byte
	dataDir string
	publish func()
	// The steps of publish, in the order the archive makes them.
	putRoot, putStatement, putRecord func()

	recordSalt []byte
	source     *swarm.FakeClient
	// What fork needs to make a fork of this feed.
	root      keys.RootStatement
	statement keys.Statement
	feedKey   keys.Key
	indexDir  string

	// now is the volunteer's clock.
	now time.Time

	mu      sync.Mutex
	opened  int
	port    int
	fetched [][20]byte
	// waits counts the waits for a feed not found yet. Each one ends at once,
	// after onWait has seen its number and length.
	waits  int
	onWait func(n int, d time.Duration)
	// recordFaults is how many lookups of the DHT record fail.
	recordFaults int
	// heldIndex makes any DHT lookup before the feed loop an error.
	heldIndex bool
	// blockFetch makes the index download hang until it is cancelled.
	blockFetch bool
	// during runs once the feed loop waits for its next check, while follow is
	// still running and looks for local drops.
	during func()
	stdout lockedBuffer
	stderr lockedBuffer
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// followTestClient records every info hash follow asks the swarm for.
type followTestClient struct {
	*swarm.FakeClient
	harness   *followHarness
	interrupt context.CancelFunc
	listening bool
}

func (c *followTestClient) HandleMessages(infoHash [20]byte, name string, handler *swarm.MessageHandler) error {
	c.harness.mu.Lock()
	c.listening = c.listening || infoHash == c.harness.index && handler != nil
	c.harness.mu.Unlock()
	return c.FakeClient.HandleMessages(infoHash, name, handler)
}

func (c *followTestClient) record(infoHash [20]byte) {
	if infoHash != c.harness.index && !strings.Contains(c.harness.stdout.String(), "following the feed") {
		c.harness.t.Errorf("fetched %x, which is not the index, before the class gate passed", infoHash)
	}
	c.harness.mu.Lock()
	defer c.harness.mu.Unlock()
	c.harness.fetched = append(c.harness.fetched, infoHash)
}

func (c *followTestClient) GetMutable(ctx context.Context, publicKey [32]byte, salt []byte) ([]byte, int64, [64]byte, error) {
	if c.harness.heldIndex && !strings.Contains(c.harness.stdout.String(), "following the feed") {
		c.harness.t.Error("a held index waited for a DHT lookup before the feed loop")
	}
	if c.harness.recordFaults > 0 && bytes.Equal(salt, c.harness.recordSalt) {
		c.harness.recordFaults--
		return nil, 0, [64]byte{}, errors.New("no answer")
	}
	return c.FakeClient.GetMutable(ctx, publicKey, salt)
}

func (c *followTestClient) FetchMetadata(ctx context.Context, infoHash [20]byte) (swarm.Torrent, error) {
	c.record(infoHash)
	c.harness.mu.Lock()
	listening := c.listening
	c.harness.mu.Unlock()
	if !listening {
		c.harness.t.Error("the index was opened before the record message was registered, so peers met now cannot pass records")
	}
	return c.FakeClient.FetchMetadata(ctx, infoHash)
}

func (c *followTestClient) Fetch(ctx context.Context, infoHash [20]byte, dir string, files []string, progress func(swarm.FetchProgress)) error {
	c.record(infoHash)
	if c.harness.blockFetch {
		c.interrupt()
		<-ctx.Done()
		return ctx.Err()
	}
	return c.FakeClient.Fetch(ctx, infoHash, dir, files, progress)
}

func newFollowHarness(t *testing.T, class, policy string, spoilPolicy bool) *followHarness {
	t.Helper()
	return newFeedOn(t, swarm.NewFakeSwarm(), 43001, class, policy, spoilPolicy)
}

// newFeedOn publishes a feed on a swarm that can hold others. Feeds with different
// policies are different feeds, and each needs a port of its own.
func newFeedOn(t *testing.T, network *swarm.FakeSwarm, port int, class, policy string, spoilPolicy bool) *followHarness {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	seedKey := func(fill byte) keys.Key {
		key, err := keys.NewFromSeed(bytes.Repeat([]byte{fill}, 32))
		must(err)
		return key
	}
	operator, feedKey := seedKey(1), seedKey(2)
	trustees := make([]ed25519.PublicKey, keys.RootTrusteeCount)
	for i := range trustees {
		trustees[i] = seedKey(byte(0x10 + i)).PublicKey()
	}
	policyHash := sha256.Sum256([]byte(policy))
	root, err := keys.NewRootStatement(trustees, operator.PublicKey(), class, policyHash[:])
	must(err)
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey.PublicKey())
	must(err)
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), feedKey.PublicKey())
	must(err)
	statement = statement.AddSignature(operator)

	sourceDir := t.TempDir()
	h := &followHarness{
		t:       t,
		swarm:   network,
		address: address.String(),
		dataDir: filepath.Join(t.TempDir(), "data"),
		now:     time.Unix(1_800_000_000, 0),

		source: network.NewClient(swarm.FakeClientConfig{DataDir: sourceDir, Port: port, IP: "10.0.0.1"}),
	}

	entry, err := index.NewAdd(root.StatementID(), strings.Repeat("ab", 20), "data-000001", 1000, "data", 1, feedKey)
	must(err)
	log := index.Log{
		RootID: root.StatementID(), StartingHash: root.StatementID(), Head: entry.Hash(), Valid: true,
		Entries:  []index.Entry{entry},
		Segments: []index.LogSegment{{Number: 1, FirstPosition: 1, Entries: []index.Entry{entry}}},
	}
	indexDir := filepath.Join(sourceDir, "index")
	written, err := index.WriteDirectoryResult(indexDir, root, []keys.Statement{statement}, []byte(policy), log)
	must(err)
	if spoilPolicy {
		must(os.WriteFile(filepath.Join(indexDir, index.IndexPolicyFile), bytes.Repeat([]byte{'x'}, len(policy)), 0o600))
	}

	if class == "private" {
		// Decision 0010 adds envelopes, which the open index layout refuses.
		must(os.Mkdir(filepath.Join(indexDir, "envelopes"), 0o700))
		must(os.WriteFile(filepath.Join(indexDir, "envelopes", "000001.age"), []byte("envelope"), 0o600))
		written.Files = append(written.Files, "envelopes/000001.age")
	}

	h.serve(root, address, statement, operator, feedKey, indexDir, written.Files)
	return h
}

// serve seeds a feed's index and puts its DHT items.
func (h *followHarness) serve(root keys.RootStatement, address keys.FeedAddress, statement keys.Statement, operator, feedKey keys.Key, indexDir string, files []string) {
	h.t.Helper()
	must := func(err error) {
		h.t.Helper()
		if err != nil {
			h.t.Fatal(err)
		}
	}
	h.root, h.statement, h.feedKey, h.indexDir = root, statement, feedKey, indexDir
	h.recordSalt = feed.RecordSalt(address.RootHash)
	ctx := context.Background()
	built, err := swarm.BuildOrderedTorrent(ctx, indexDir, "trumpet-index-"+root.StatementID(), index.IndexPieceSize, files)
	must(err)
	torrent, err := h.source.SeedTorrent(ctx, built.Metadata, indexDir)
	must(err)
	h.index = torrent.InfoHash

	h.putRoot = func() {
		rootItem, err := feed.SignRootItem(address, root, feedKey)
		must(err)
		must(feed.PutRootItem(ctx, h.swarm.DHT, rootItem))
	}
	h.putStatement = func() {
		salt, err := feed.StatementSalt(address.RootHash, keys.KindNewFeedKey)
		must(err)
		value := feed.EncodeStatementValue(statement.Encode())
		item := feed.Item{Salt: salt, Sequence: 1, Value: value}
		copy(item.Key[:], operator.PublicKey())
		copy(item.Signature[:], operator.Sign(swarm.SigningBytes(salt, 1, value)))
		must(feed.PutStatementItem(ctx, h.swarm.DHT, item))
	}
	h.putRecord = func() {
		record, err := feed.SignRecord(address.RootHash, torrent.InfoHash, 1, feedKey)
		must(err)
		must(feed.PutRecord(ctx, h.swarm.DHT, record.Item))
	}
	h.publish = func() {
		h.putRoot()
		h.putStatement()
		h.putRecord()
	}
	h.publish()
}

// run runs `trumpet follow` until it stops by itself or reaches the feed
// loop's wait, where it is interrupted.
func (h *followHarness) run(args ...string) (int, string, string) {
	h.t.Helper()
	h.stdout, h.stderr = lockedBuffer{}, lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var once sync.Once
	oldOpen, oldClock, oldContext := openFollowClient, followClock, retrieveSignalContext
	defer func() {
		openFollowClient, followClock, retrieveSignalContext = oldOpen, oldClock, oldContext
	}()
	retrieveSignalContext = func() (context.Context, context.CancelFunc) { return ctx, func() {} }
	openFollowClient = func(dataDir string, port int) (swarm.Client, error) {
		h.opened++
		h.port = port
		fake := h.swarm.NewClient(swarm.FakeClientConfig{DataDir: dataDir, Port: port, IP: "10.0.0.2"})
		return &followTestClient{FakeClient: fake, harness: h, interrupt: cancel}, nil
	}
	followClock = follow.ClockFunc{
		NowFunc: func() time.Time { return h.now },
		AfterFunc: func(d time.Duration) <-chan time.Time {
			h.mu.Lock()
			defer h.mu.Unlock()
			if d == follow.DropCheckInterval || d == dropPollInterval {
				if h.during != nil {
					return time.After(time.Millisecond)
				}
				return nil
			}
			// A wait is announced before its timer is set, so the count of
			// announcements tells it from a DHT timeout.
			if h.waits < 5 && strings.Count(h.stderr.String(), "waiting for the feed") > h.waits {
				h.waits++
				if h.onWait != nil {
					// Unlocked, because onWait may run a command that waits too.
					func(n int) {
						h.mu.Unlock()
						defer h.mu.Lock()
						h.onWait(n, d)
					}(h.waits)
				}
				fired := make(chan time.Time, 1)
				fired <- time.Time{}
				return fired
			}
			if d == follow.DefaultCheckInterval {
				// Every feed waits for its next check, but during runs once.
				go func() {
					if h.during != nil {
						once.Do(h.during)
					}
					cancel()
				}()
			}
			return nil
		},
	}

	done := make(chan int, 1)
	go func() {
		done <- run(append([]string{"follow", h.address, "--data-dir", h.dataDir}, args...), &h.stdout, &h.stderr)
	}()
	select {
	case code := <-done:
		return code, h.stdout.String(), h.stderr.String()
	case <-time.After(20 * time.Second):
		h.t.Fatalf("follow did not stop\nstdout:\n%s\nstderr:\n%s", h.stdout.String(), h.stderr.String())
		return 0, "", ""
	}
}

func (h *followHarness) feedState() string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dataDir, "feeds", h.address, "state"))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func wantText(t *testing.T, name, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", name, want, got)
		}
	}
}

func testFeedAddress(t *testing.T) string {
	t.Helper()
	trustees := make([]ed25519.PublicKey, keys.RootTrusteeCount)
	for i := range trustees {
		trustees[i] = ed25519.PublicKey(bytes.Repeat([]byte{byte(i + 1)}, ed25519.PublicKeySize))
	}
	operator := ed25519.PublicKey(bytes.Repeat([]byte{9}, ed25519.PublicKeySize))
	feedKey := ed25519.PublicKey(bytes.Repeat([]byte{10}, ed25519.PublicKeySize))
	policy := sha256.Sum256([]byte("policy"))
	root, err := keys.NewRootStatement(trustees, operator, "open", policy[:])
	if err != nil {
		t.Fatalf("NewRootStatement: %v", err)
	}
	address, err := keys.NewFeedAddress(root.Bytes(), feedKey)
	if err != nil {
		t.Fatalf("NewFeedAddress: %v", err)
	}
	text, err := address.Text()
	if err != nil {
		t.Fatalf("address text: %v", err)
	}
	return text
}

func TestFollowRefusesBadArguments(t *testing.T) {
	address := testFeedAddress(t)
	const minimum = "10000000000 bytes"
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"no address", []string{"--space", "200G"}, "a feed address is required"},
		{"bad address", []string{"nonsense", "--space", "200G"}, "check for a typing error"},
		{"two addresses", []string{address, address, "--space", "200G"}, "unexpected argument"},
		{"no space", []string{address}, minimum},
		{"zero", []string{address, "--space", "0G"}, minimum},
		{"negative", []string{address, "--space", "-200G"}, minimum},
		{"no unit", []string{address, "--space", "200000000000"}, minimum},
		{"binary unit", []string{address, "--space", "200GiB"}, minimum},
		{"fraction", []string{address, "--space", "10.5G"}, minimum},
		{"unit only", []string{address, "--space", "G"}, minimum},
		{"under the minimum", []string{address, "--space", "9G"}, minimum},
		{"overflow", []string{address, "--space", "9223372036854775807T"}, "too large"},
		{"unknown flag", []string{address, "--space", "200G", "--fast"}, "-fast"},
		{"bad collection", []string{address, "--space", "200G", "--only", "a b"}, "--only or --skip"},
		{"bad port", []string{address, "--space", "200G", "--port", "0"}, "--port 0"},
		{"empty data directory", []string{address, "--space", "200G", "--data-dir", ""}, "--data-dir"},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			oldOpen := openFollowClient
			defer func() { openFollowClient = oldOpen }()
			openFollowClient = func(string, int) (swarm.Client, error) {
				t.Error("bad arguments reached the network")
				return nil, errors.New("no network")
			}
			var stdout, stderr bytes.Buffer
			if code := run(append([]string{"follow"}, test.args...), &stdout, &stderr); code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			wantText(t, "stderr", stderr.String(), test.want)
			if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
				t.Errorf("bad arguments touched the disk: %v, %v", entries, err)
			}
		})
	}
}

func TestParseFollowArgs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	address := testFeedAddress(t)
	cfg, _, ok := parseFollowArgs("trumpet follow", []string{strings.ToUpper(address), "--space", "200G"}, os.Stderr)
	if !ok {
		t.Fatal("the two-line setup was refused")
	}
	if cfg.address != address || cfg.budget != 200_000_000_000 || cfg.port != swarm.DefaultPort || cfg.dataDir != filepath.Join(home, "trumpet-data") {
		t.Errorf("defaults = %+v", cfg)
	}
	for text, want := range map[string]int64{"10G": 10_000_000_000, "10GB": 10_000_000_000, "2T": 2_000_000_000_000, "2TB": 2_000_000_000_000} {
		if got, err := parseSpace(text); err != nil || got != want {
			t.Errorf("parseSpace(%q) = %d, %v; want %d", text, got, err, want)
		}
	}
}

func TestFollowOpenFeed(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	code, stdout, stderr := h.run("--space", "200G", "--port", "4300")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr)
	}
	wantText(t, "stdout", stdout,
		"feed: "+h.address+"\nclass: open\n",
		// The policy is shown byte for byte.
		" bytes):\n"+testPolicy+"\nend of content policy\n",
		"Your IP address is visible to every peer",
		"You carry the responsibility for what this feed lists",
		`"trumpet drop <dataset>" removes any dataset`,
		"following the feed with a budget of 200000000000 bytes",
		"datasets held: 0; using ",
		" of 200000000000 bytes; datasets waiting for space: 0; with a holder estimate: 0, below 3 holders: 0; rescues not this client's turn yet: 0, without room: 0\n",
		"stopped",
	)
	if h.port != 4300 {
		t.Errorf("port = %d, want 4300", h.port)
	}
	entries, err := os.ReadDir(filepath.Dir(h.dataDir))
	if err != nil || len(entries) != 1 {
		t.Errorf("follow wrote outside its data directory: %v, %v", entries, err)
	}
}

func TestFollowClassGate(t *testing.T) {
	const unsupported = `this feed's class is "other", which this release does not support`
	const needsFlag = "add --accept-class other"
	for _, test := range []struct {
		name        string
		implemented bool
		args        []string
		want        string
	}{
		{"unimplemented", false, nil, unsupported},
		{"unimplemented, accepted", false, []string{"--accept-class", "other"}, unsupported},
		{"implemented, no flag", true, nil, needsFlag},
		{"implemented, another class accepted", true, []string{"--accept-class", "open"}, needsFlag},
		{"implemented, accepted", true, []string{"--accept-class", "other"}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.implemented {
				old := implementedClasses
				defer func() { implementedClasses = old }()
				implementedClasses = append(slices.Clone(old), "other")
			}
			h := newFollowHarness(t, "other", testPolicy, false)
			code, stdout, stderr := h.run(append([]string{"--space", "200G"}, test.args...)...)
			wantText(t, "stdout", stdout, "class: other\n", testPolicy)
			following := strings.Contains(stdout, "following the feed")
			if test.want == "" {
				if code != 0 || !following {
					t.Errorf("exit code = %d, following = %v; stderr:\n%s", code, following, stderr)
				}
				return
			}
			wantText(t, "stderr", stderr, test.want)
			if code != 1 || following {
				t.Errorf("exit code = %d, following = %v; want 1, false", code, following)
			}
			for _, infoHash := range h.fetched {
				if infoHash != h.index {
					t.Errorf("fetched %x before the class gate passed", infoHash)
				}
			}
			if _, err := os.Stat(filepath.Join(h.dataDir, "feeds", h.address, "state")); err == nil {
				t.Error("a refused feed's choices were recorded")
			}
		})
	}
}

// The index of an unimplemented class may not verify at all. The volunteer must
// still be told the class, not that the feed is damaged.
func TestFollowNamesAnUnsupportedClassWhoseIndexIsUnreadable(t *testing.T) {
	h := newFollowHarness(t, "private", testPolicy, false)
	code, stdout, stderr := h.run("--space", "200G", "--accept-class", "private")
	if code != 1 || strings.Contains(stdout, "following the feed") {
		t.Errorf("exit code = %d, want 1; stdout:\n%s", code, stdout)
	}
	wantText(t, "stderr", stderr, `trumpet follow: this feed's class is "private", which this release does not support`)
	if strings.Contains(stderr, "could not be verified") {
		t.Errorf("an unsupported class is reported as a damaged feed:\n%s", stderr)
	}
}

func TestFollowStopsOnPolicyMismatch(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, true)
	code, stdout, stderr := h.run("--space", "200G")
	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	wantText(t, "stderr", stderr, "the feed could not be verified", "content policy does not hash to the root statement's policy field")
	if strings.Contains(stdout, "class:") || strings.Contains(stdout, "following") {
		t.Errorf("follow went on without a verified policy:\n%s", stdout)
	}
}

func TestFollowEscapesPolicyControlCharacters(t *testing.T) {
	h := newFollowHarness(t, "open", "Carry\x1b[2J all\u202e of it\rnow\n", false)
	code, stdout, stderr := h.run("--space", "200G")
	if code != 0 {
		t.Fatalf("exit code = %d; stderr:\n%s", code, stderr)
	}
	wantText(t, "stdout", stdout, `control characters shown as \uNNNN`, `Carry\u001b[2J all\u202e of it\u000dnow`)
	if strings.ContainsAny(stdout, "\x1b\r\u202e") {
		t.Errorf("stdout carries a raw control character: %q", stdout)
	}
}

func TestFollowRefusesForeignFolder(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	if err := os.MkdirAll(h.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dataDir, "photo.jpg"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := h.run("--space", "200G")
	if code != 1 || h.opened != 0 {
		t.Errorf("exit code = %d, swarm clients opened = %d; want 1 and 0", code, h.opened)
	}
	wantText(t, "stderr", stderr, "not a Trumpet data directory")
	if entries, err := os.ReadDir(h.dataDir); err != nil || len(entries) != 1 {
		t.Errorf("the foreign folder changed: %v, %v", entries, err)
	}
}

func TestFollowRestart(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	clientID := func() string {
		data, err := os.ReadFile(filepath.Join(h.dataDir, "client-id"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if code, _, stderr := h.run("--space", "200G", "--only", "data", "--only", "catalog", "--skip", "a,b"); code != 0 {
		t.Fatalf("first run: exit code = %d; stderr:\n%s", code, stderr)
	}
	first := clientID()
	if got, want := h.feedState(), "trumpet-state 1\nbudget\tbytes=200000000000\nonly catalog\nonly data\nskip a,b\n"; got != want {
		t.Errorf("recorded choices = %q, want %q", got, want)
	}

	// A newer release added a field and a record. They must survive.
	statePath := filepath.Join(h.dataDir, "feeds", h.address, "state")
	newer := "trumpet-state 1\nbudget\tbytes=200000000000\tfuture=keep\nfuture x\nonly data\nskip a,b\nskip data\tfuture=keep\n"
	if err := os.WriteFile(statePath, []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}

	// The second run has no DHT. The held index is enough to show the policy
	// and go on, and the new choices replace the old ones.
	h.swarm.DHT.SetFault(errors.New("network down"))
	h.heldIndex = true
	code, stdout, stderr := h.run("--space", "300G", "--skip", "data")
	if code != 0 {
		t.Fatalf("second run: exit code = %d; stderr:\n%s", code, stderr)
	}
	wantText(t, "stdout", stdout, testPolicy, "budget of 300000000000 bytes")
	wantText(t, "stderr", stderr, "trying again at the next check")
	if clientID() != first {
		t.Error("the client ID changed on restart")
	}
	if got, want := h.feedState(), "trumpet-state 1\nbudget\tbytes=300000000000\tfuture=keep\nfuture x\nskip data\tfuture=keep\n"; got != want {
		t.Errorf("recorded choices = %q, want %q", got, want)
	}
}

func TestFollowReportsACorruptStateFile(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	if code, _, stderr := h.run("--space", "200G"); code != 0 {
		t.Fatalf("first run: exit code = %d; stderr:\n%s", code, stderr)
	}
	statePath := filepath.Join(h.dataDir, "feeds", h.address, "state")
	if err := os.WriteFile(statePath, []byte("trumpet-state 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := h.run("--space", "200G")
	if code != 0 {
		t.Fatalf("exit code = %d; stderr:\n%s", code, stderr)
	}
	wantText(t, "stderr", stderr, "state file was corrupt")
	if got, want := h.feedState(), "trumpet-state 1\nbudget\tbytes=200000000000\n"; got != want {
		t.Errorf("recorded choices = %q, want %q", got, want)
	}
}

func TestFollowWaitsForAFeedNotYetInTheDHT(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	h.swarm.DHT.LoseAll()
	h.onWait = func(n int, d time.Duration) {
		if want := time.Duration(n) * time.Minute; d != want {
			t.Errorf("wait %d = %s, want %s", n, d, want)
		}
		if n == 2 {
			h.publish()
		}
	}
	code, stdout, stderr := h.run("--space", "200G")
	if code != 0 || h.waits != 2 {
		t.Fatalf("exit code = %d, waits = %d; want 0 and 2; stderr:\n%s", code, h.waits, stderr)
	}
	wantText(t, "stdout", stdout, testPolicy, "following the feed")
	wantText(t, "stderr", stderr, "next try in 1m0s: feed not found in the DHT yet\n")
	if strings.Contains(stderr, "no feed key named") {
		t.Errorf("the waiting message names a second cause:\n%s", stderr)
	}
}

// An archive puts the root item, then the key statements, then the record. A
// volunteer can start between any two of them.
func TestFollowWaitsForAFeedThatIsStillBeingPublished(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	h.swarm.DHT.LoseAll()
	h.putRoot()
	h.onWait = func(n int, _ time.Duration) {
		switch n {
		case 1:
			h.putStatement()
		case 2:
			h.putRecord()
		}
	}
	code, stdout, stderr := h.run("--space", "200G")
	if code != 0 || h.waits != 2 {
		t.Fatalf("exit code = %d, waits = %d; want 0 and 2; stderr:\n%s", code, h.waits, stderr)
	}
	wantText(t, "stdout", stdout, "following the feed")
}

func TestFollowStopsWaitingWhenTheDataDirectoryIsGone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not move a folder with open files")
	}
	h := newFollowHarness(t, "open", testPolicy, false)
	h.swarm.DHT.LoseAll()
	h.onWait = func(n int, _ time.Duration) {
		if n == 1 {
			if err := os.Rename(h.dataDir, h.dataDir+"-moved"); err != nil {
				t.Error(err)
			}
		}
	}
	code, _, stderr := h.run("--space", "200G")
	if code != 1 || h.waits != 1 {
		t.Errorf("exit code = %d, waits = %d; want 1 and 1", code, h.waits)
	}
	wantText(t, "stderr", stderr, "data directory has disappeared")
	if _, err := os.Stat(h.dataDir); err == nil {
		t.Error("follow recreated the data directory")
	}
}

func TestFollowRestartWithoutTheMetadataCache(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	if code, _, stderr := h.run("--space", "200G"); code != 0 {
		t.Fatalf("first run: exit code = %d; stderr:\n%s", code, stderr)
	}
	feedDir := filepath.Join(h.dataDir, "feeds", h.address)
	for _, pattern := range []string{"index.torrent", "index/*.torrent"} {
		cached, err := filepath.Glob(filepath.Join(feedDir, pattern))
		if err != nil || len(cached) != 1 {
			t.Fatalf("%s = %v, %v; want one file", pattern, cached, err)
		}
		if err := os.Remove(cached[0]); err != nil {
			t.Fatal(err)
		}
	}
	h.fetched = nil
	if code, _, stderr := h.run("--space", "200G"); code != 0 {
		t.Fatalf("second run: exit code = %d; stderr:\n%s", code, stderr)
	}
	// followTestClient checks that the record message was registered first.
	if len(h.fetched) == 0 {
		t.Error("the metadata was not fetched again")
	}
}

func TestFollowWaitsWhenOnlyTheRecordLookupFails(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	h.recordFaults = 1
	code, stdout, stderr := h.run("--space", "200G")
	if code != 0 || h.waits != 1 {
		t.Fatalf("exit code = %d, waits = %d; want 0 and 1; stderr:\n%s", code, h.waits, stderr)
	}
	wantText(t, "stdout", stdout, "following the feed")
}

func TestFollowDoesNotHideALocalErrorBehindAWait(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	if code, _, stderr := h.run("--space", "200G"); code != 0 {
		t.Fatalf("first run: exit code = %d; stderr:\n%s", code, stderr)
	}
	// The pointer to the held index cannot be read, and the DHT is down.
	pointer := filepath.Join(h.dataDir, "feeds", h.address, "index", "current")
	if err := os.Remove(pointer); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(pointer, 0o700); err != nil {
		t.Fatal(err)
	}
	h.swarm.DHT.SetFault(errors.New("network down"))
	code, stdout, stderr := h.run("--space", "200G")
	if code != 1 || h.waits != 0 || strings.Contains(stdout, "class:") {
		t.Errorf("exit code = %d, waits = %d; want 1 and 0; stdout:\n%s\nstderr:\n%s", code, h.waits, stdout, stderr)
	}
	wantText(t, "stderr", stderr, "current")
}

func TestFollowInterruptDuringTheFirstFetch(t *testing.T) {
	h := newFollowHarness(t, "open", testPolicy, false)
	h.blockFetch = true
	code, stdout, stderr := h.run("--space", "200G")
	if code != 130 {
		t.Errorf("exit code = %d, want 130; stderr:\n%s", code, stderr)
	}
	if strings.Contains(stdout, "class:") {
		t.Errorf("an interrupted start went on:\n%s", stdout)
	}
	reopened, err := store.Open(h.dataDir)
	if err != nil {
		t.Fatalf("the data directory does not reopen: %v", err)
	}
	reopened.Close()
	h.blockFetch = false
	if code, _, stderr := h.run("--space", "200G"); code != 0 {
		t.Errorf("run after an interrupt: exit code = %d; stderr:\n%s", code, stderr)
	}
}

func TestFollowSummaryNamesTheWorstHeld(t *testing.T) {
	var stdout, stderr strings.Builder
	hold := follow.HoldSummary{Held: 2, Used: 30, Budget: 100, Waiting: 1}
	printFollowEvent(follow.Event{Kind: follow.EventHoldSummary, Hold: hold}, &stdout, &stderr)
	hold.WorstHeld = "abc"
	printFollowEvent(follow.Event{Kind: follow.EventHoldSummary, Hold: hold}, &stdout, &stderr)
	hold.VerifiedHolders, hold.Audited = 4, true
	printFollowEvent(follow.Event{Kind: follow.EventHoldSummary, Hold: hold}, &stdout, &stderr)
	const line = "datasets held: 2; using 30 of 100 bytes; datasets waiting for space: 1; with a holder estimate: 0, below 3 holders: 0; rescues not this client's turn yet: 0, without room: 0"
	if want := line + "\n" + line + "; verified holders of the worst-scoring dataset held, abc: unknown\n" + line + "; verified holders of the worst-scoring dataset held, abc: 4\n"; stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("stdout = %q, want %q; stderr = %q", stdout.String(), want, stderr.String())
	}
}

func TestFollowReportsEvictions(t *testing.T) {
	var stdout, stderr strings.Builder
	printFollowEvent(follow.Event{Kind: follow.EventEviction, DatasetID: "abc", Reason: "replaced dataset abc"}, &stdout, &stderr)
	printFollowEvent(follow.Event{Kind: follow.EventEvictionWaits, DatasetID: "abc", Reason: "dataset abc stays"}, &stdout, &stderr)
	if want := "eviction: replaced dataset abc\neviction waits: dataset abc stays\n"; stdout.String() != want || stderr.Len() != 0 {
		t.Errorf("stdout = %q, want %q; stderr = %q", stdout.String(), want, stderr.String())
	}
}
