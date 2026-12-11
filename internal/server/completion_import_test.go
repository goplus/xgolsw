package server

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/json"
	gotypes "go/types"
	"io/fs"
	"testing"

	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/config"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/internal/testframework"
	"github.com/goplus/xgolsw/xgo"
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

func TestServerTextDocumentCompletionImportTextEdit(t *testing.T) {
	const defaultPkgPath = "math/rand/v2"
	for _, tt := range []struct {
		name       string
		source     string
		pkgPath    string
		want       string
		wantFilter string
	}{
		{name: "EmptyPath", source: "import \"|\"\n", want: "import \"math/rand/v2\"\n"},
		{name: "PartialPath", source: "import \"math/ra|\"\n", want: "import \"math/rand/v2\"\n"},
		{name: "PathWithSuffix", source: "import \"math/ra|nd/v2\"\n", want: "import \"math/rand/v2\"\n"},
		{
			name:   "PaddedPath",
			source: "import \" \tmath/ra| \t\"; var count = 1\n",
			want:   "import \"math/rand/v2\"; var count = 1\n",
		},
		{name: "UnterminatedAlias", source: "import r \"math/ra|\n", want: "import r \"math/rand/v2\"\n"},
		{name: "UnterminatedAtEOF", source: "import \"math/ra|", want: "import \"math/rand/v2\""},
		{name: "UnterminatedEmptyPathAtEOF", source: "import \"|", want: "import \"math/rand/v2\""},
		{name: "UnterminatedCRLF", source: "import \"math/ra|\r\n", want: "import \"math/rand/v2\"\r\n"},
		{name: "EscapedQuote", source: "import \"math/ra\\\"|\n", want: "import \"math/rand/v2\"\n"},
		{name: "UnterminatedWithGroupEnd", source: "import (\"math/ra|)\n", want: "import (\"math/rand/v2\")\n"},
		{
			name:   "UnterminatedWithFollowingDeclaration",
			source: "import \"math/ra|nd/v3; var count = 1\n",
			want:   "import \"math/rand/v2\"; var count = 1\n",
		},
		{
			name:   "UnterminatedWithComment",
			source: "import \"math/ra| // keep this\n",
			want:   "import \"math/rand/v2\" // keep this\n",
		},
		{name: "CommentAfterUnterminatedPath", source: "import \"math/ra // keep| this\n"},
		{name: "UnterminatedWithAdjacentLineComment", source: "import \"math/ra|//keep\n", want: "import \"math/rand/v2\"//keep\n"},
		{name: "UnterminatedWithAdjacentBlockComment", source: "import \"math/ra|/*keep*/\n", want: "import \"math/rand/v2\"/*keep*/\n"},
		{name: "UnterminatedWithHashComment", source: "import \"math/ra|#keep\n", want: "import \"math/rand/v2\"#keep\n"},
		{name: "AmbiguousQuoteBeforeString", source: "import (\"math/ra|); var message = \"keep\"\n"},
		{name: "AmbiguousQuoteInComment", source: "import \"math/ra| // keep \"this\"\n"},
		{
			name:   "ClosedBeforeString",
			source: "import \"math/ra|nd/v3\"; var message = \"keep\"\n",
			want:   "import \"math/rand/v2\"; var message = \"keep\"\n",
		},
		{
			name:       "EscapedPathPrefix",
			source:     "import \"math\\x2fra|\"\n",
			want:       "import \"math/rand/v2\"\n",
			wantFilter: `math\x2frand/v2`,
		},
		{
			name:       "PaddedEscapedPathPrefix",
			source:     "import \" \tmath\\x2fra |\"\n",
			want:       "import \"math/rand/v2\"\n",
			wantFilter: " \tmath\\x2fra nd/v2",
		},
		{
			name:       "FuzzyAfterEscape",
			source:     "import \"math\\x2fRn|\"\n",
			want:       "import \"math/rand/v2\"\n",
			wantFilter: `math\x2frand/v2`,
		},
		{
			name:       "CaseBeforeEscape",
			source:     "import \"Math\\x2frn|\"\n",
			want:       "import \"math/rand/v2\"\n",
			wantFilter: `Math\x2frand/v2`,
		},
		{
			name:       "EscapedUnicodeBytes",
			source:     "import \"Example.com/caf\\xC3|\\xa9\"\n",
			pkgPath:    "example.com/caf\u00e9",
			want:       "import \"example.com/caf\u00e9\"\n",
			wantFilter: `Example.com/caf\xC3\xa9`,
		},
		{
			name:    "DifferentEscapedUnicodeByte",
			source:  "import \"example.com/caf\\xC3|\"\n",
			pkgPath: "example.com/caf\u0101",
			want:    "import \"example.com/caf\u0101\"\n",
		},
		{
			name:       "CursorInsideEscape",
			source:     "import \"math\\x2|fra\"\n",
			want:       "import \"math/rand/v2\"\n",
			wantFilter: `math\x2frand/v2`,
		},
		{name: "IncompleteEscape", source: "import \"math\\x2|\"\n", want: "import \"math/rand/v2\"\n"},
		{name: "ImportGroup", source: "import (\n\tr \"math/ra|\"\n)\n", want: "import (\n\tr \"math/rand/v2\"\n)\n"},
		{
			name:   "IncompletePreviousImport",
			source: "import (\n\tother\n\t\"math/ra|\"\n)\n",
			want:   "import (\n\tother\n\t\"math/rand/v2\"\n)\n",
		},
		{
			name:   "AfterDeclaration",
			source: "var value = 1\nimport \"math/ra|\"\n",
			want:   "var value = 1\nimport \"math/rand/v2\"\n",
		},
		{
			name:   "AfterFunctionWithAlias",
			source: "func run() {}\nimport r \"math/ra|\"\n",
			want:   "func run() {}\nimport r \"math/rand/v2\"\n",
		},
		{
			name:   "RecoveredGroupWithStrayBracket",
			source: "var value = 1\nimport (\n\t]\n\tr \"math/ra|\"\n)\n",
			want:   "var value = 1\nimport (\n\t]\n\tr \"math/rand/v2\"\n)\n",
		},
		{name: "InsideFunction", source: "func run() {\n\timport r \"math/ra|\"\n}\n"},
		{name: "ImportGroupInsideFunction", source: "func run() {\n\timport (\n\t\tr \"math/ra|\"\n\t)\n}\n"},
		{
			name:   "InsideFunctionWithStrayParen",
			source: "func run() {\n\tprintln len([]int{1})\n\t)\n\timport \"math/ra|\"\n}\n",
		},
		{name: "RawString", source: "import `math/ra|`\n", want: "import `math/rand/v2`\n"},
		{name: "PaddedRawString", source: "import (_ `math/ra| \t`)\n", want: "import (_ `math/rand/v2`)\n"},
		{name: "UnterminatedRawAtEOF", source: "import `math/ra|", want: "import `math/rand/v2`"},
		{name: "UnterminatedRawBeforeLF", source: "import `math/ra|\n", want: "import `math/rand/v2`\n"},
		{
			name:   "UnterminatedRawInGroup",
			source: "import (\r\n\tr `math/ra|\r\n)\r\nvar value = 1\r\n",
			want:   "import (\r\n\tr `math/rand/v2`\r\n)\r\nvar value = 1\r\n",
		},
		{name: "AfterUnterminatedRawPathLine", source: "import `math/ra\nvar va|lue = 1\n"},
		{name: "MultilineRawString", source: "import `math/ra|\nnd`\n"},
		{name: "MultilineRawStringCR", source: "import `math/ra|\rnd`\n"},
		{name: "MultilineInterpretedStringCR", source: "import \"math/ra|\rnd\"\n"},
		{name: "UTF16", source: "/* \U00010400 */ import \"math/ra|\"\n", want: "/* \U00010400 */ import \"math/rand/v2\"\n"},
		{name: "BeforeQuote", source: "import |\"fmt\"\n"},
		{name: "AfterQuote", source: "import \"fmt\"|\n"},
		{name: "MissingPathCRLF", source: "import |\r\n"},
		{name: "Alias", source: "import r| \"fmt\"\n"},
		{name: "StringOutsideImport", source: "var name = \"math/ra|\"\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkgPath := cmp.Or(tt.pkgPath, defaultPkgPath)
			source, pos := typeDisplayTestSource(t, tt.source)
			s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			t.Cleanup(s.Close)
			s.listPkgs = func() ([]string, error) { return []string{pkgPath}, nil }
			item := completionItemByLabel(completionItemsAt(t, s, "main.xgo", pos), pkgPath)
			if tt.want == "" {
				assert.Nil(t, item)
				return
			}

			require.NotNil(t, item)
			require.NotNil(t, item.TextEdit)
			assert.Equal(t, tt.wantFilter, item.FilterText)
			edit := requireValueAs[TextEdit](t, item.TextEdit.Value)
			assert.Equal(t, tt.want, applyCompletionTestEdits(t, source, pos, []TextEdit{edit}))
		})
	}

	t.Run("TypingInClosedLiteral", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": nil})
		t.Cleanup(s.Close)
		s.listPkgs = func() ([]string, error) { return []string{defaultPkgPath}, nil }

		for i, input := range []string{"import \"math/ra|\"\n", "import \"math/ran|\"\n"} {
			source, pos := typeDisplayTestSource(t, input)
			s.ModifyFiles([]FileChange{{Path: "main.xgo", Content: []byte(source), Version: i + 1}})
			result, err := s.textDocumentCompletion(&CompletionParams{TextDocumentPositionParams: TextDocumentPositionParams{
				TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"},
				Position:     pos,
			}})
			require.NoError(t, err)
			list := requireValueAs[CompletionList](t, result)
			assert.True(t, list.IsIncomplete)
			require.Len(t, list.Items, 1)
			require.NotNil(t, list.Items[0].TextEdit)
			edit := requireValueAs[TextEdit](t, list.Items[0].TextEdit.Value)
			assert.Equal(t, "import \"math/rand/v2\"\n", applyCompletionTestEdits(t, source, pos, []TextEdit{edit}))
		}
	})
}

func TestServerTextDocumentCompletionImportEscapedShorthand(t *testing.T) {
	const pkgPath = "github.com/goplus/xgo/ast"
	const neighboringPath = "github.com/goplus/xgolsw/xgo"
	const firstImport = "import _ \"unsafe\"\n"
	for _, tt := range []struct {
		name, source, wantFilter string
	}{
		{"Resolved", `import _ "\x6|7op/ast"`, `\x67op/ast`},
		{"FailedImport", `import _ "xgo\x2fas|"`, `xgo\x2fast`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, pos := typeDisplayTestSource(t, firstImport+tt.source+"\n")
			s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			t.Cleanup(s.Close)
			s.listPkgs = func() ([]string, error) { return []string{"fmt", pkgPath, neighboringPath}, nil }
			s.supportedDirectImports = []string{pkgPath, neighboringPath}
			pkg := gotypes.NewPackage(pkgPath, "ast")
			pkg.MarkComplete()
			proj := s.getProj()
			var analysisCalls int
			proj.RegisterSourceCacheBuilder(expressionTypesCacheKind{}, func(*xgo.Project) (any, error) {
				analysisCalls++
				return nil, fs.ErrInvalid
			})
			fallback := proj.Importer
			proj.Importer = testImporterFunc(func(path string) (*gotypes.Package, error) {
				switch path {
				case pkgPath:
					return pkg, nil
				case "github.com/goplus/xgo/as":
					return nil, fs.ErrNotExist
				default:
					return fallback.Import(path)
				}
			})

			items := completionItemsAt(t, s, "main.xgo", pos)
			assert.Zero(t, analysisCalls)
			require.Len(t, items, 2)
			neighbor := completionItemByLabel(items, neighboringPath)
			require.NotNil(t, neighbor)
			assert.Empty(t, neighbor.FilterText)
			item := completionItemByLabel(items, pkgPath)
			require.NotNil(t, item)
			assert.Equal(t, tt.wantFilter, item.FilterText)
			require.NotNil(t, item.TextEdit)
			edit := requireValueAs[TextEdit](t, item.TextEdit.Value)
			assert.Equal(t, firstImport+"import _ \""+pkgPath+"\"\n", applyCompletionTestEdits(t, source, pos, []TextEdit{edit}))
		})
	}
}

func TestServerTextDocumentCompletionImportWithoutExpressionTypes(t *testing.T) {
	const pkgPath = "math/rand/v2"
	source, pos := typeDisplayTestSource(t, "import r \"math/ra|nd\"\nprintln 1\n")
	s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
	t.Cleanup(s.Close)
	s.listPkgs = func() ([]string, error) { return []string{pkgPath}, nil }

	var analysisCalls int
	s.getProj().RegisterSourceCacheBuilder(expressionTypesCacheKind{}, func(*xgo.Project) (any, error) {
		analysisCalls++
		return nil, fs.ErrInvalid
	})
	item := completionItemByLabel(completionItemsAt(t, s, "main.xgo", pos), pkgPath)
	assert.Zero(t, analysisCalls)
	require.NotNil(t, item)
	require.NotNil(t, item.TextEdit)
	edit := requireValueAs[TextEdit](t, item.TextEdit.Value)
	assert.Equal(t, "import r \"math/rand/v2\"\nprintln 1\n", applyCompletionTestEdits(t, source, pos, []TextEdit{edit}))

	result, err := s.textDocumentCompletion(&CompletionParams{TextDocumentPositionParams: TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"},
		Position:     Position{Line: 1, Character: 3},
	}})
	require.NoError(t, err)
	assert.Nil(t, result)
	assert.Equal(t, 1, analysisCalls)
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
			source, pos := typeDisplayTestSource(t, "import \"example.com\\x2fver|\"\n")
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
			var list struct {
				IsIncomplete bool                         `json:"isIncomplete"`
				Items        []map[string]json.RawMessage `json:"items"`
			}
			require.NoError(t, json.Unmarshal(response.Result(), &list))
			assert.True(t, list.IsIncomplete)
			require.Len(t, list.Items, 1)
			item := list.Items[0]
			var edit TextEdit
			require.NoError(t, json.Unmarshal(item["textEdit"], &edit))
			assert.Equal(t, "import \""+pkgPath+"\"\n", applyCompletionTestEdits(t, source, pos, []TextEdit{edit}))
			assert.JSONEq(t, `"example.com\\x2fversioned/v2"`, string(item["filterText"]))
			if tt.resolve {
				editJSON := item["textEdit"]
				filterJSON := item["filterText"]
				assert.Empty(t, lookups)
				assert.NotContains(t, item, "documentation")
				response := call("completionItem/resolve", item)
				require.NoError(t, response.Err())
				item = nil
				require.NoError(t, json.Unmarshal(response.Result(), &item))
				assert.Equal(t, editJSON, item["textEdit"])
				assert.Equal(t, filterJSON, item["filterText"])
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
		{
			name: "StaleName",
			documentation: `{"Path":"example.com/versioned/v2","Name":"legacy","Doc":"Old synopsis.",` +
				`"Vars":{"Value":"Old value documentation."},"Declarations":{"Value":{"NotRecommended":true}}}`,
		},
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
			source, pos := typeDisplayTestSource(t, "import \"example.com/ver|\n")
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
			assert.NotContains(t, doc.Value, "Old synopsis.")
			if tt.wantDoc != "" {
				assert.Contains(t, doc.Value, tt.wantDoc)
			}

			require.NotNil(t, item.TextEdit)
			edit := requireValueAs[TextEdit](t, item.TextEdit.Value)
			completedImport := applyCompletionTestEdits(t, source, pos, []TextEdit{edit})
			s.ModifyFiles([]FileChange{{
				Path:    "main.xgo",
				Content: []byte(completedImport + "var value = versioned.Value\n"),
				Version: 1,
			}})
			_, err = s.requestProject().TypeInfo()
			require.NoError(t, err)
			requireNoDiagnostics(t, s)

			hoverAt := func(position Position) *Hover {
				t.Helper()
				hover, err := s.textDocumentHover(&HoverParams{TextDocumentPositionParams: TextDocumentPositionParams{
					TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"}, Position: position,
				}})
				require.NoError(t, err)
				return hover
			}
			importHover := hoverAt(Position{Character: 10})
			if tt.wantDoc == "" {
				assert.Nil(t, importHover)
			} else {
				require.NotNil(t, importHover)
				assert.Equal(t, tt.wantDoc, importHover.Contents.Value)
			}
			valueHover := hoverAt(Position{Line: 1, Character: 23})
			require.NotNil(t, valueHover)
			assert.NotContains(t, valueHover.Contents.Value, "Old value documentation.")

			memberSource, memberPos := typeDisplayTestSource(t, "import \""+pkgPath+"\"\nvar value = versioned.|\n")
			s.ModifyFiles([]FileChange{{Path: "main.xgo", Content: []byte(memberSource), Version: 2}})
			assert.Contains(t, completionItemLabels(completionItemsAt(t, s, "main.xgo", memberPos)), "Value")
		})
	}
}
