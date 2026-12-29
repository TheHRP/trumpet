//go:build network

// This test publishes a tiny feed to the public BitTorrent DHT and reads it
// back from a second node. It is behind the "network" build tag so make
// check never touches the network. Run it with:
//
//	make network-test
package publish

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/TheHRP/trumpet/internal/feed"
	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

func TestTOOT38PublishPublicDHTAndReadFromSecondNode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	base := t.TempDir()
	source := filepath.Join(base, "demo")
	work := filepath.Join(base, "work")
	makeWorkedSource(t, source)
	id := freshNetworkIdentity(t, base)
	if _, err := Run(ctx, id.options(source, work)); err != nil {
		t.Fatalf("offline publish: %v", err)
	}
	putStatementItem(t, work, id)

	// Not the default port: a seeder may already run on this machine.
	publisher, err := swarm.NewClient(swarm.Config{DataDir: work, Port: freeLoopbackPortForRecovery(t)})
	if err != nil {
		t.Fatalf("starting publisher: %v", err)
	}
	defer publisher.Close()
	online, err := OpenOnline(OnlineOptions{
		WorkDir:     work,
		FeedKeyPath: id.keyPath,
		Client:      publisher,
		Stdout:      testWriter{t},
		Stderr:      testWriter{t},
	})
	if err != nil {
		t.Fatalf("OpenOnline: %v", err)
	}
	defer online.Close()
	if err := online.Start(ctx); err != nil {
		t.Fatalf("start online publish: %v", err)
	}

	second, err := swarm.New(ctx)
	if err != nil {
		t.Fatalf("starting second DHT node: %v", err)
	}
	defer second.Close()

	address := idAddress(t, id)
	deadline := time.Now().Add(4 * time.Minute)
	var rootFound, statementsFound, recordFound bool
	for !(rootFound && statementsFound && recordFound) {
		online.republish(ctx)
		if !rootFound {
			item, found, err := feed.GetRootItem(ctx, second, address)
			if err == nil && found {
				if _, err := feed.VerifyRootItem(item, address); err != nil {
					t.Fatalf("VerifyRootItem: %v", err)
				}
				rootFound = true
			}
		}
		if rootFound && !statementsFound {
			statements, err := feed.GetStatementItems(ctx, second, id.root.RootHash(), id.root.OperatorKey, keys.KindNewFeedKey)
			if err == nil && len(statements) > 0 {
				statementsFound = true
			}
		}
		if rootFound && !recordFound {
			record, found, err := feed.GetRecord(ctx, second, id.root.RootHash(), id.feed.PublicKey(), nil)
			if err == nil && found {
				if record.IndexInfoHash != online.indexInfo {
					t.Fatalf("record index = %x, want %x", record.IndexInfoHash, online.indexInfo)
				}
				recordFound = true
			}
		}
		if rootFound && statementsFound && recordFound {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("public DHT did not return the feed: root=%v statements=%v record=%v", rootFound, statementsFound, recordFound)
		}
		time.Sleep(5 * time.Second)
	}
}

// freshNetworkIdentity gives every network run its own root and DHT
// targets, so concurrent or repeated runs cannot overwrite each other.
func freshNetworkIdentity(t *testing.T, dir string) testIdentity {
	t.Helper()
	trustees := make([]ed25519.PublicKey, keys.RootTrusteeCount)
	for i := range trustees {
		key, err := keys.Generate()
		if err != nil {
			t.Fatal(err)
		}
		trustees[i] = key.PublicKey()
	}
	operator, err := keys.Generate()
	if err != nil {
		t.Fatal(err)
	}
	feedKey, err := keys.Generate()
	if err != nil {
		t.Fatal(err)
	}
	policy := []byte("Carry public-domain and openly licensed works only.\n")
	policyHash := sha256.Sum256(policy)
	root, err := keys.NewRootStatement(trustees, operator.PublicKey(), "open", policyHash[:])
	if err != nil {
		t.Fatal(err)
	}
	statement, err := keys.NewFeedKeyStatement(root.StatementID(), 1, root.StatementID(), feedKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	statement, err = statement.AddSignatureChecked(operator)
	if err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(dir, "root.txt")
	policyPath := filepath.Join(dir, "policy.txt")
	keyPath := filepath.Join(dir, "feed.key")
	stmtPath := filepath.Join(dir, "feed-statement.txt")
	if err := os.WriteFile(rootPath, root.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policyPath, policy, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := feedKey.Save(keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stmtPath, statement.Encode(), 0o644); err != nil {
		t.Fatal(err)
	}
	return testIdentity{
		root:       root,
		rootBytes:  root.Bytes(),
		policy:     policy,
		feed:       feedKey,
		operator:   operator,
		statement:  statement,
		rootPath:   rootPath,
		policyPath: policyPath,
		keyPath:    keyPath,
		stmtPath:   stmtPath,
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(string(p))
	return len(p), nil
}
