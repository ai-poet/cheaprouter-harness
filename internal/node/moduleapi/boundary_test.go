package moduleapi

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestModuleImportBoundary(t *testing.T) {
	const internalPrefix = "github.com/ai-poet/cheaprouter-harness/internal/"

	// go test runs in this package's source directory. Parse the source tree
	// so test files and files excluded by build constraints are checked too.
	repo := os.DirFS("../../..")
	err := fs.WalkDir(repo, "modules", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		source, err := fs.ReadFile(repo, path)
		if err != nil {
			return err
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, source, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			pkg, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Errorf("%s: invalid import %s: %v", files.Position(spec.Pos()), spec.Path.Value, err)
				continue
			}
			leaf, internal := strings.CutPrefix(pkg, internalPrefix)
			if !internal {
				continue
			}
			switch leaf {
			case "protocol", "node/moduleapi", "node/store",
				"node/agent/canonical", "node/agent/engine", "node/agent/operations", "node/agent/prompt":
				// These packages expose the types and helpers used by the module contract.
			default:
				t.Errorf("%s: forbidden module import %q (see docs/module-boundary.md)", files.Position(spec.Pos()), pkg)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan module imports: %v", err)
	}
}

func TestHostMethodFreeze(t *testing.T) {
	// Keep this list in sync with docs/module-boundary.md. Adding a method
	// requires a product milestone and an identified caller.
	want := []string{
		"CheckProjectAccess",
		"CheckSessionAccess",
		"CurrentUser",
		"ListProjectSessions",
		"ListRoles",
		"ListTeams",
		"LocalNodeID",
		"Now",
		"ProjectExists",
		"PublishNotification",
		"PutRole",
		"PutTeam",
		"ReadProjectCatalog",
		"ReadSession",
		"ResolveModel",
		"ScopedTool",
		"WorkspaceTool",
	}
	host := reflect.TypeFor[Host]()
	got := make([]string, host.NumMethod())
	for i := range got {
		got[i] = host.Method(i).Name
	}
	if !slices.Equal(got, want) {
		t.Errorf("Host methods changed:\n got (%d): %v\nwant (%d): %v\nsee docs/module-boundary.md", len(got), got, len(want), want)
	}
}
