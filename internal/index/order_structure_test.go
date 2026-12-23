package index

import (
	"testing"

	"github.com/TheHRP/trumpet/internal/keys"
)

func TestDirectoryOrderStructureAllowsSameSequenceStatements(t *testing.T) {
	root := dir29ImplRoot(t)
	statements := dir29ImplStatements(t)
	duplicate, err := keys.NewTrusteeStatement(
		root.StatementID(),
		2,
		statements[0].StatementID(),
		root.OperatorKey,
		root.TrusteeKeys[0],
	)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate.StatementID() == statements[1].StatementID() {
		t.Fatal("duplicate statement has the same ID as the fixture statement")
	}
	sequence10, err := keys.NewTrusteeStatement(
		root.StatementID(),
		10,
		statements[1].StatementID(),
		root.OperatorKey,
		root.TrusteeKeys[1],
	)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	written, err := WriteDirectoryResult(dir, root, []keys.Statement{statements[0], statements[1], duplicate, sequence10}, dir29ImplPolicy, Log{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateDirectoryFileOrderStructure(dir, written.Files); err != nil {
		t.Fatalf("writer order is not structurally valid: %v\norder: %v", err, written.Files)
	}
}
