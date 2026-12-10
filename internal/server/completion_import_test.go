package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	gotypes "go/types"
	"io/fs"
	"testing"

	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/config"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/internal/testframework"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/gcexportdata"
)

func TestServerTextDocumentCompletionImportBindings(t *testing.T) {
	for _, tt := range []struct {
		name   string
		source string
		want   []string
		absent []string
	}{
		{name: "DeclaredName", source: `import "example.com/version/v2"
println versioned.Value
|
`, want: []string{"versioned"}, absent: []string{"v2"}},
		{name: "Alias", source: `import custom "example.com/version/v2"
println custom.Value
|
`, want: []string{"custom"}, absent: []string{"versioned", "v2"}},
		{name: "Dot", source: `import . "example.com/framework"
println Limit
|
`, want: []string{"Limit", "runWhen"}, absent: []string{".", "framework"}},
		{name: "Blank", source: "import _ \"fmt\"\n|\n", absent: []string{"_", "fmt"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, position := typeDisplayTestSource(t, tt.source)
			s := newFrameworkTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			proj := s.getProj()
			fallback := proj.Importer
			pkg := gotypes.NewPackage("example.com/version/v2", "versioned")
			pkg.Scope().Insert(gotypes.NewVar(token.NoPos, pkg, "Value", gotypes.Typ[gotypes.Int]))
			pkg.MarkComplete()
			proj.Importer = testImporterFunc(func(pkgPath string) (*gotypes.Package, error) {
				if pkgPath == pkg.Path() {
					return pkg, nil
				}
				return fallback.Import(pkgPath)
			})
			_, err := s.requestProject().TypeInfo()
			require.NoError(t, err)
			items := completionItemsAt(t, s, "main.xgo", position)
			labels := completionItemLabels(items)
			for _, label := range tt.want {
				assert.Contains(t, labels, label)
			}
			for _, label := range tt.absent {
				assert.NotContains(t, labels, label)
			}
		})
	}
}

func TestServerTextDocumentCompletionImports(t *testing.T) {
	for _, tt := range []struct {
		name     string
		source   string
		position Position
	}{
		{name: "InImportStringLit", source: "\nimport \"f\n", position: Position{Line: 1, Character: 9}},
		{name: "InImportGroupStringLit", source: `
import (
	"f
`, position: Position{Line: 2, Character: 3}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newFrameworkTestServer(t, map[string][]byte{"main.xgo": []byte(tt.source)})
			s.listPkgs = func() ([]string, error) {
				return []string{"fmt", testframework.PkgPath, "example.com/undocumented"}, nil
			}
			lookup := s.lookupImportDoc
			s.lookupImportDoc = func(pkgPath string) (name, detail string) {
				if pkgPath == "fmt" {
					return "", "Package fmt formats values."
				}
				return lookup(pkgPath)
			}

			items := completionItemsAt(t, s, "main.xgo", tt.position)
			assert.ElementsMatch(t, []string{"fmt", testframework.PkgPath, "example.com/undocumented"}, completionItemLabels(items))
			item := completionItemByLabel(items, "fmt")
			require.NotNil(t, item)
			assert.Equal(t, ModuleCompletion, item.Kind)
			assert.Equal(t, "fmt", item.InsertText)
			assert.Equal(t, new(PlainTextTextFormat), item.InsertTextFormat)
			data := requireValueAs[*CompletionItemData](t, item.Data)
			assert.Equal(t, new("fmt"), data.Definition.Package)
			require.NotNil(t, item.Documentation)
			doc := requireValueAs[MarkupContent](t, item.Documentation.Value)
			assert.Contains(t, doc.Value, `overview="package fmt"`)
			assert.Contains(t, doc.Value, "Package fmt formats values.")
		})
	}

	t.Run("DeclaredPackageName", func(t *testing.T) {
		const pkgPath = "example.com/version/v2"
		source, position := typeDisplayTestSource(t, "import \"|"+pkgPath+"\"\n")
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
		s.listPkgs = func() ([]string, error) { return []string{pkgPath}, nil }
		s.lookupImportDoc = func(string) (name, detail string) {
			return "versioned", ""
		}

		item := completionItemByLabel(completionItemsAt(t, s, "main.xgo", position), pkgPath)
		require.NotNil(t, item)
		assert.Equal(t, pkgPath, item.InsertText)
		require.NotNil(t, item.Documentation)
		doc := requireValueAs[MarkupContent](t, item.Documentation.Value)
		assert.Contains(t, doc.Value, `overview="package versioned"`)
	})

	t.Run("EmptyPackageList", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte("import \"f\n")})
		s.listPkgs = func() ([]string, error) { return nil, nil }
		assert.Empty(t, completionItemsAt(t, s, "main.xgo", Position{Character: 9}))
	})

	t.Run("PackageListError", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte("import \"f\n")})
		s.listPkgs = func() ([]string, error) { return nil, fs.ErrPermission }
		_, err := s.textDocumentCompletion(&CompletionParams{
			TextDocumentPositionParams: TextDocumentPositionParams{
				TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"},
				Position:     Position{Character: 9},
			},
		})
		assert.ErrorIs(t, err, fs.ErrPermission)
		assert.ErrorContains(t, err, "failed to list packages")
	})
}

func TestServerTextDocumentCompletionImportDocumentation(t *testing.T) {
	const pkgPath = "example.com/versioned/v2"
	for _, tt := range []struct {
		name    string
		kind    MarkupKind
		resolve bool
	}{
		{name: "Inline", kind: Markdown},
		{name: "ResolveMarkdown", kind: Markdown, resolve: true},
		{name: "ResolvePlainText", kind: PlainText, resolve: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, pos := typeDisplayTestSource(t, "import \"example.com/ver|\"\n")
			s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			t.Cleanup(s.Close)
			s.listPkgs = func() ([]string, error) { return []string{pkgPath}, nil }
			var lookups []string
			s.lookupImportDoc = func(path string) (name, detail string) {
				lookups = append(lookups, path)
				return "versioned", "Exports a value."
			}

			properties := []string{"detail"}
			if tt.resolve {
				properties = []string{"documentation"}
			}
			call := initializeCompletionClient(t, s, tt.kind, properties, tt.resolve)
			response := call("textDocument/completion", CompletionParams{TextDocumentPositionParams: TextDocumentPositionParams{
				TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"},
				Position:     pos,
			}})
			require.NoError(t, response.Err())
			var items []map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Result(), &items))
			require.Len(t, items, 1)
			item := items[0]
			if tt.resolve {
				assert.Empty(t, lookups)
				assert.NotContains(t, item, "documentation")
				response := call("completionItem/resolve", item)
				require.NoError(t, response.Err())
				require.NoError(t, json.Unmarshal(response.Result(), &item))
			}
			assert.Equal(t, []string{pkgPath}, lookups)
			var documentation Or_CompletionItem_documentation
			require.NoError(t, json.Unmarshal(item["documentation"], &documentation))
			var value string
			if tt.kind == PlainText {
				value = requireValueAs[string](t, documentation.Value)
			} else {
				markup := requireValueAs[MarkupContent](t, documentation.Value)
				assert.Equal(t, tt.kind, markup.Kind)
				value = markup.Value
			}
			assert.Contains(t, value, "package versioned")
			assert.Contains(t, value, "Exports a value.")
		})
	}
}

func TestServerTextDocumentCompletionImportWithoutDocumentation(t *testing.T) {
	const pkgPath = "example.com/versioned/v2"
	for _, tt := range []struct {
		name                string
		documentation       string
		wantDoc             string
		addUnusedDependency bool
	}{
		{name: "Missing"},
		{name: "Invalid", documentation: "{"},
		{name: "MissingName", documentation: `{"Doc":"Exports a value."}`, wantDoc: "Exports a value."},
		{name: "InvalidName", documentation: `{"Name":"bad name","Doc":"Exports a value."}`, wantDoc: "Exports a value."},
		{name: "StaleName", documentation: `{"Path":"example.com/versioned/v2","Name":"legacy","Doc":"Old synopsis."}`},
		{name: "ConflictingDependency", addUnusedDependency: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fset := token.NewFileSet()
			pkg := gotypes.NewPackage(pkgPath, "versioned")
			pkg.Scope().Insert(gotypes.NewVar(token.NoPos, pkg, "Value", gotypes.Typ[gotypes.Int]))
			pkg.MarkComplete()

			packages := []*gotypes.Package{testframework.NewFmtPackage(t, fset), pkg}
			if tt.addUnusedDependency {
				legacy := gotypes.NewPackage(pkgPath, "v2")
				legacyObj := gotypes.NewTypeName(token.NoPos, legacy, "Value", nil)
				legacyType := gotypes.NewNamed(legacyObj, gotypes.Typ[gotypes.Int], nil)
				legacy.Scope().Insert(legacyObj)
				legacy.MarkComplete()

				unused := gotypes.NewPackage("example.com/unused", "unused")
				unused.Scope().Insert(gotypes.NewVar(token.NoPos, unused, "Legacy", legacyType))
				unused.MarkComplete()
				packages = append([]*gotypes.Package{unused}, packages...)
			}
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			for _, exported := range packages {
				w, err := zw.Create(exported.Path() + ".pkgexport")
				require.NoError(t, err)
				require.NoError(t, gcexportdata.Write(w, fset, exported))
			}
			if tt.documentation != "" {
				w, err := zw.Create(pkgPath + ".pkgdoc")
				require.NoError(t, err)
				_, err = w.Write([]byte(tt.documentation))
				require.NoError(t, err)
			}
			require.NoError(t, zw.Close())
			data, err := pkgdata.New(buf.Bytes())
			require.NoError(t, err)
			source, pos := typeDisplayTestSource(t, "import \"example.com/ver|\"\n")
			files := map[string][]byte{"main.xgo": []byte(source)}
			proj, _, err := config.NewProject(newFileMap(files), config.Options{PkgData: data})
			require.NoError(t, err)
			s := New(proj, nil, fileMapGetter(files), &MockScheduler{}, data, nil)
			t.Cleanup(s.Close)
			item := completionItemByLabel(completionItemsAt(t, s, "main.xgo", pos), pkgPath)
			require.NotNil(t, item)
			assert.Equal(t, ModuleCompletion, item.Kind)
			assert.Equal(t, pkgPath, item.InsertText)
			require.NotNil(t, item.Documentation)
			doc := requireValueAs[MarkupContent](t, item.Documentation.Value)
			assert.Contains(t, doc.Value, `overview="package versioned"`)
			if tt.wantDoc != "" {
				assert.Contains(t, doc.Value, tt.wantDoc)
			}

			s.ModifyFiles([]FileChange{{
				Path:    "main.xgo",
				Content: []byte("import \"" + item.InsertText + "\"\nvar value = versioned.Value\n"),
				Version: 1,
			}})
			_, err = s.requestProject().TypeInfo()
			require.NoError(t, err)
			requireNoDiagnostics(t, s)
		})
	}
}
