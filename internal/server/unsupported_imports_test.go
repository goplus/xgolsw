package server

import (
	"go/constant"
	gotypes "go/types"
	"testing"

	"github.com/goplus/xgolsw/pkgdoc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerImportPolicy(t *testing.T) {
	const path = importTestPkgPath
	const source = "import (\n\tblocked \"" + path + "\"\n\t\"fmt\"\n)\nfmt.Println(1)\nprintln blocked.Value\n"
	const message = "import \"" + path + "\" is not supported in this environment"
	s := newImportTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
	s.supportedImports = []string{"fmt"}
	packagePaths := []string{path, "fmt"}
	s.listPkgs = func() ([]string, error) { return packagePaths, nil }
	s.lookupPkgDoc = func(path string) (*pkgdoc.PkgDoc, error) {
		return &pkgdoc.PkgDoc{Doc: "Package " + path + " provides test functions."}, nil
	}

	report, err := s.diagnosticsAt(s.requestProject())
	require.NoError(t, err)
	require.Len(t, report.diagnostics["file:///main.xgo"], 1)
	assert.Equal(t, Diagnostic{
		Severity: SeverityError,
		Message:  message,
		Range:    Range{Start: Position{Line: 1, Character: 9}, End: Position{Line: 1, Character: uint32(9 + len(path) + 2)}},
	}, report.diagnostics["file:///main.xgo"][0])
	_, err = s.requestProject().TypeInfo()
	require.NoError(t, err)
	assert.Contains(t, completionItemLabels(completionItemsAt(t, s, "main.xgo", Position{Line: 5, Character: 16})), "Value")
	assert.Contains(t, completionItemLabels(completionItemsAt(t, s, "main.xgo", Position{Line: 4, Character: 4})), "println")
	for _, pos := range []Position{{Line: 1, Character: 12}, {Line: 5, Character: 17}} {
		hover, err := s.textDocumentHover(&HoverParams{TextDocumentPositionParams: TextDocumentPositionParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"},
			Position:     pos,
		}})
		require.NoError(t, err)
		assert.NotNil(t, hover)
	}

	s.ModifyFiles([]FileChange{{Path: "main.xgo", Version: 1, Content: []byte("import \"f\n")}})
	assert.Equal(t, []string{"fmt"}, completionItemLabels(completionItemsAt(t, s, "main.xgo", Position{Character: 9})))
	assert.Equal(t, []string{path, "fmt"}, packagePaths)
	s.ModifyFiles([]FileChange{{Path: "main.xgo", Version: 2, Content: []byte("import _ \"" + path + "\"\n")}})
	report, err = s.diagnosticsAt(s.requestProject())
	require.NoError(t, err)
	require.Len(t, report.diagnostics["file:///main.xgo"], 1)
	assert.Equal(t, message, report.diagnostics["file:///main.xgo"][0].Message)

	s.ModifyFiles([]FileChange{{Path: "main.xgo", Version: 3, Content: []byte("import _ \"fmt\"\n")}})
	requireNoDiagnostics(t, s)

	s.supportedImports = []string{}
	s.ModifyFiles([]FileChange{{Path: "main.xgo", Version: 4, Content: []byte("import _ \"fmt\"\n")}})
	report, err = s.diagnosticsAt(s.requestProject())
	require.NoError(t, err)
	require.Len(t, report.diagnostics["file:///main.xgo"], 1)
	assert.Equal(t, `import "fmt" is not supported in this environment`, report.diagnostics["file:///main.xgo"][0].Message)

	s.ModifyFiles([]FileChange{{Path: "main.xgo", Version: 5, Content: []byte("import \"f\n")}})
	assert.Empty(t, completionItemLabels(completionItemsAt(t, s, "main.xgo", Position{Character: 9})))
	s.supportedImports = nil
	assert.ElementsMatch(t, packagePaths, completionItemLabels(completionItemsAt(t, s, "main.xgo", Position{Character: 9})))

	unrestricted := newImportTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
	requireNoDiagnostics(t, unrestricted)
}

// A package can require a restricted path while initializing its XGo declarations.
func TestServerImportPolicyPreserveDependencies(t *testing.T) {
	const blockedPath = importTestPkgPath
	const allowedPath = "example.com/allowed"
	s := newImportTestServer(t, map[string][]byte{"main.xgo": []byte(`import allowed "example.com/allowed"
println allowed.Name
`)})
	s.supportedImports = []string{allowedPath}
	proj := s.getProj()
	base := proj.Importer
	dependency, err := base.Import(blockedPath)
	require.NoError(t, err)
	allowed := gotypes.NewPackage(allowedPath, "allowed")
	allowed.Scope().Insert(gotypes.NewConst(0, allowed, "XGoPackage",
		gotypes.Typ[gotypes.String], constant.MakeString(blockedPath)))
	name := dependency.Scope().Lookup("Name")
	require.NotNil(t, name)
	allowed.Scope().Insert(gotypes.NewVar(0, allowed, "Name", name.Type()))
	allowed.MarkComplete()
	loads := 0
	proj.Importer = testImporterFunc(func(path string) (*gotypes.Package, error) {
		switch path {
		case allowedPath:
			return allowed, nil
		case blockedPath:
			loads++
		}
		return base.Import(path)
	})

	info, err := s.requestProject().TypeInfo()
	require.NoError(t, err)
	require.Greater(t, loads, 0)
	require.NotNil(t, info)
	s.ModifyFiles([]FileChange{{Path: "main.xgo", Version: 1, Content: []byte(`import (
	allowed "example.com/allowed"
	_ "example.com/support/v2"
)
println allowed.Name
`)}})
	report, err := s.diagnosticsAt(s.requestProject())
	require.NoError(t, err)
	require.Len(t, report.diagnostics["file:///main.xgo"], 1)
	assert.Contains(t, report.diagnostics["file:///main.xgo"][0].Message, "not supported")
	assert.Contains(t, completionItemLabels(completionItemsAt(t, s, "main.xgo", Position{Line: 4, Character: 16})), "Name")
}
