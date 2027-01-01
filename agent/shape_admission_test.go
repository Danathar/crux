package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These baselines are frozen: do not bump them and do not add to this comment.
// A PR that intentionally grows a count adds its own file under
// testdata/shape_admission.d instead (format: shape_growth_test.go), so two
// growing PRs never edit the same lines.
//
// Baselines for TestAdmissionAgentShapeDoesNotGrow, measured at main
// 76b7905 (110 / 597 / 233 — the branch that introduces the test adds only
// _test.go files, nothing the walker counts). When main grows, the growing PR's
// entry file under testdata/shape_admission.d merges with it, so these
// constants plus the entries stay correct on their own: never re-pin them, or
// the growth is counted twice.
const (
	baselineManagerFields  = 110
	baselineManagerMethods = 597
	baselineRootGoFiles    = 233
)

// agentShape is what the walker measures for the package root.
type agentShape struct {
	rootGoFiles  int // non-test .go files directly in the package root
	managerField int // fields on `type Manager struct` (each name in a, b int counts)
	managerMeth  int // methods with a Manager receiver in non-test root files
}

// TestAdmissionAgentShapeDoesNotGrow is the admission test asked for by
// hivecommons/crux#708, modelled on hivecommons/hive's
// pkg/github/shape_admission_test.go and pkg/dashboard/shape_admission_test.go:
// every agent subsystem used to land as new fields and methods on the one
// Manager type in this package root, with no internal boundary left to grow
// into. The test pins the package's current shape to the baselines above and
// fails when any count grows:
//
//   - fields on `type Manager struct`;
//   - methods with a Manager receiver (pointer or value) in non-test files of
//     the package root;
//   - non-test .go files directly in the package root.
//
// Subpackages (agent/tmux, agent/sessionbackend, agent/resumehandle,
// agent/copilottoken, …) are the intended home for new subsystems and are not
// counted, so moving code out always improves the numbers and adding a
// subpackage costs nothing. Shrinking a count passes; add an entry with a
// negative count in the same PR so the ratchet only tightens. An intentional
// bump must add an entry to testdata/shape_admission.d, which makes the
// growth visible in review.
func TestAdmissionAgentShapeDoesNotGrow(t *testing.T) {
	root := agentPkgDir(t)
	shape := measureAgentShape(t, root)
	admitted := admittedAgentShape(t, root)
	if shape.managerField > admitted.managerField {
		t.Errorf(
			"agent: Manager grew to %d fields (admitted %d). New subsystem state "+
				"belongs in a subpackage of agent (see agent/tmux, agent/sessionbackend, "+
				"agent/resumehandle or agent/copilottoken for the pattern), wired into "+
				"Manager through a small interface — not more fields on the monolith. "+
				"If the growth is intentional and reviewed, %s\n\nRefs hivecommons/crux#708.",
			shape.managerField, admitted.managerField, shapeGrowthFormat)
	}
	if shape.managerMeth > admitted.managerMeth {
		t.Errorf(
			"agent: %d methods now have a Manager receiver (admitted %d). New "+
				"behaviour belongs in a subpackage of agent (see agent/tmux, "+
				"agent/sessionbackend, agent/resumehandle or agent/copilottoken for the "+
				"pattern), reached from Manager through a small interface — not more "+
				"methods on the monolith. If the growth is intentional and reviewed, "+
				"%s\n\nRefs hivecommons/crux#708.",
			shape.managerMeth, admitted.managerMeth, shapeGrowthFormat)
	}
	if shape.rootGoFiles > admitted.rootGoFiles {
		t.Errorf(
			"agent: %d non-test .go files now sit directly in the package root "+
				"(admitted %d). Place new subsystems in a subpackage of agent (see "+
				"agent/tmux, agent/sessionbackend, agent/resumehandle or "+
				"agent/copilottoken for the pattern) instead of a new file in the "+
				"package root. If the growth is intentional and reviewed, %s\n\nRefs hivecommons/crux#708.",
			shape.rootGoFiles, admitted.rootGoFiles, shapeGrowthFormat)
	}
	if shape.managerField < admitted.managerField || shape.managerMeth < admitted.managerMeth || shape.rootGoFiles < admitted.rootGoFiles {
		t.Logf(
			"agent shrank below the admitted shape (fields %d/%d, methods %d/%d, "+
				"root files %d/%d): add an entry with negative counts to %s in the "+
				"same PR so the ratchet only tightens.",
			shape.managerField, admitted.managerField, shape.managerMeth, admitted.managerMeth,
			shape.rootGoFiles, admitted.rootGoFiles, shapeGrowthDir)
	}
}

// agentPkgDir returns this package's directory: the test binary runs with the
// package root as its working directory, and walking up to the module's go.mod
// keeps that assumption checkable rather than silent.
func agentPkgDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			pkg := filepath.Join(dir, "agent")
			if _, err := os.Stat(filepath.Join(pkg, "manager.go")); err != nil {
				t.Fatalf("agent package not found at %s: %v", pkg, err)
			}
			return pkg
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above " + dir)
		}
		dir = parent
	}
}

// measureAgentShape walks the non-test .go files directly inside root (no
// subdirectories — those are separate packages and the escape valve the
// admission test leaves open) and counts the Manager shape.
func measureAgentShape(t *testing.T, root string) agentShape {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var shape agentShape
	managerDecls := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(root, e.Name())
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		shape.rootGoFiles++
		for _, decl := range f.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok && gd.Tok == token.TYPE {
				for _, spec := range gd.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.Name.Name != "Manager" {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					managerDecls++
					for _, fld := range st.Fields.List {
						n := len(fld.Names)
						if n == 0 {
							n = 1 // embedded field
						}
						shape.managerField += n
					}
				}
			}
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 {
				continue
			}
			if receiverIsManager(fd.Recv.List[0].Type) {
				shape.managerMeth++
			}
		}
	}
	if managerDecls != 1 {
		t.Fatalf("found %d 'type Manager struct' declarations under %s, want exactly 1", managerDecls, root)
	}
	return shape
}

// receiverIsManager reports whether a method receiver's base type is Manager,
// for both `func (m *Manager)` and `func (m Manager)` forms.
func receiverIsManager(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.StarExpr:
		id, ok := e.X.(*ast.Ident)
		return ok && id.Name == "Manager"
	case *ast.Ident:
		return e.Name == "Manager"
	}
	return false
}

// TestAgentShapeAdmissionWalkerCounts pins the walker itself: a synthetic
// package must produce the expected counts, and the escapes that would
// quietly grow the real Manager (a test file, a subpackage, a method on
// another type, a multi-name or embedded field) must be classified the way the
// admission test assumes.
func TestAgentShapeAdmissionWalkerCounts(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("mgr.go", "package agent\n"+
		"type Manager struct {\n"+
		"	A, B string\n"+ // 2 fields
		"	mu syncMutex\n"+ // 1 field
		"	*C\n"+ // embedded, 1 field
		"}\n"+
		"func (m *Manager) Foo() {}\n"+
		"func (m Manager) Bar() {}\n"+
		"func (o other) Baz() {}\n")
	write("extra.go", "package agent\n"+
		"func (m *Manager) Qux() {}\n"+
		"type unrelated struct{ X int }\n")
	write("mgr_test.go", "package agent\n"+
		"func (m *Manager) InTestFile() {}\n"+
		"type Manager struct{ Y int }\n") // test files never count
	write("sub/inner.go", "package sub\n"+
		"func (m *Manager) InSubpackage() {}\n"+
		"type Manager struct{ Z int }\n") // subpackages never count
	write("notes.txt", "not go\n")

	shape := measureAgentShape(t, root)
	if shape.rootGoFiles != 2 {
		t.Errorf("rootGoFiles = %d, want 2 (non-test .go files in the package root only)", shape.rootGoFiles)
	}
	if shape.managerField != 4 {
		t.Errorf("managerField = %d, want 4 (A, B, mu and the embedded C)", shape.managerField)
	}
	if shape.managerMeth != 3 {
		t.Errorf("managerMeth = %d, want 3 (Foo, Bar, Qux)", shape.managerMeth)
	}
}
