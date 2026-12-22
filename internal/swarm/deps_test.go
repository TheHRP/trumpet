package swarm

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const (
	modulePath = "github.com/TheHRP/trumpet"
	dhtModule  = "github.com/anacrolix/dht/v2"
)

// TestOnlySwarmImportsDHTLibrary fails if any package other than
// internal/swarm imports the DHT library. Keeping the library behind the
// swarm interface is what lets it be replaced.
func TestOnlySwarmImportsDHTLibrary(t *testing.T) {
	root := moduleRoot(t)
	allowed := modulePath + "/internal/swarm"

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := modulePath
		if rel != "." {
			pkg += "/" + filepath.ToSlash(rel)
		}
		if pkg == allowed {
			return nil
		}

		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if imported == dhtModule || strings.HasPrefix(imported, dhtModule+"/") {
				t.Errorf("%s imports %s; only %s may import the DHT library", pkg, imported, allowed)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking module: %v", err)
	}
}

// TestDHTInterfaceUsesNoLibraryType checks that the DHT interface can be
// implemented without importing the DHT library.
func TestDHTInterfaceUsesNoLibraryType(t *testing.T) {
	iface := reflect.TypeOf((*DHT)(nil)).Elem()
	for i := range iface.NumMethod() {
		method := iface.Method(i)
		for in := range method.Type.NumIn() {
			checkNoLibraryType(t, method.Name, method.Type.In(in))
		}
		for out := range method.Type.NumOut() {
			checkNoLibraryType(t, method.Name, method.Type.Out(out))
		}
	}
}

func checkNoLibraryType(t *testing.T, method string, typ reflect.Type) {
	t.Helper()
	if typ.PkgPath() == dhtModule || strings.HasPrefix(typ.PkgPath(), dhtModule+"/") {
		t.Errorf("DHT.%s uses library type %s", method, typ)
	}
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map, reflect.Chan:
		checkNoLibraryType(t, method, typ.Elem())
	case reflect.Struct:
		for i := range typ.NumField() {
			checkNoLibraryType(t, method, typ.Field(i).Type)
		}
	case reflect.Func:
		for i := range typ.NumIn() {
			checkNoLibraryType(t, method, typ.In(i))
		}
		for i := range typ.NumOut() {
			checkNoLibraryType(t, method, typ.Out(i))
		}
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test working directory")
		}
		dir = parent
	}
}
