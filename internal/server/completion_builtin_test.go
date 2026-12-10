//go:build !test_no_pkgdata

package server

import (
	"fmt"
	gotypes "go/types"
	"io/fs"
	"testing"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/config"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newBuiltinMethodTestServer(t *testing.T, files map[string][]byte) *Server {
	t.Helper()

	proj, data, err := config.NewProject(newFileMap(files), config.Options{})
	require.NoError(t, err)
	s := New(proj, nil, fileMapGetter(files), &MockScheduler{}, data.ListPkgs, data.GetPkgDoc, nil)
	t.Cleanup(s.Close)
	return s
}

func TestServerTextDocumentCompletionBuiltinMethods(t *testing.T) {
	probes, err := pkgdata.BuiltinMethodSource()
	require.NoError(t, err)
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "builtin_methods.xgo", probes, 0)
	require.NoError(t, err)
	positions := fset.File(file.Pos())
	wantMethods := make(map[string][]string)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		typ := fn.Type.Params.List[0].Type
		receiver := probes[positions.Offset(typ.Pos()):positions.Offset(typ.End())]
		stmt := requireValueAs[*ast.ReturnStmt](t, fn.Body.List[0])
		call := requireValueAs[*ast.CallExpr](t, stmt.Results[0])
		sel := requireValueAs[*ast.SelectorExpr](t, call.Fun)
		wantMethods[receiver] = append(wantMethods[receiver], sel.Sel.Name)
	}
	require.NotEmpty(t, wantMethods)
	for receiver, want := range wantMethods {
		t.Run(receiver, func(t *testing.T) {
			prefix := ""
			if receiver == "*os.File" {
				prefix = "import \"os\"\n"
			}
			source, pos := typeDisplayTestSource(t, prefix+"var value "+receiver+"\nvalue.|\n")
			s := newBuiltinMethodTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			items := completionItemsAt(t, s, "main.xgo", pos)
			var got []string
			for _, item := range items {
				data := requireValueAs[*CompletionItemData](t, item.Data)
				if data.Definition.Package != nil && *data.Definition.Package == "builtin" {
					assert.Equal(t, FunctionCompletion, item.Kind)
					assert.Equal(t, item.Label, item.InsertText)
					got = append(got, item.Label)
				}
			}
			assert.ElementsMatch(t, want, got)
		})
	}
}

func TestServerTextDocumentCompletionBuiltinMethodReceivers(t *testing.T) {
	for _, tt := range []struct {
		name           string
		source         string
		want           []string
		unwantedLabels []string
		exact          bool
	}{
		{
			name: "NamedBasic",
			source: `type Word string
var value Word
value.|
`,
			want: []string{"toUpper", "trimSpace", "len"},
		},
		{
			name: "Alias",
			source: `type Word = string
var value Word
value.|
`,
			want: []string{"toUpper", "len"},
		},
		{name: "UntypedLiteral", source: "\"abc\".|\n", want: []string{"toUpper", "len"}},
		{
			name: "NamedSlice",
			source: `type Names []string
var value Names
value.|
`,
			want: []string{"join", "len", "cap"},
		},
		{name: "GenericSlice", source: "nums := [1, 2]\nnums.|\n", want: []string{"len", "cap"}, exact: true},
		{name: "Channel", source: "var value <-chan string\nvalue.|\n", want: []string{"len"}, exact: true},
		{
			name: "Shadowed",
			source: `type Word string
func (w Word) ToUpper() int { return 1 }
var value Word
value.|
`,
			want:           []string{"ToUpper", "toLower"},
			unwantedLabels: []string{"toUpper"},
		},
		{name: "Pointer", source: "var value *string\nvalue.|\n", unwantedLabels: []string{"toUpper", "len"}},
		{
			name:           "TypeExpression",
			source:         "echo string.|ToUpper(\"abc\")\n",
			unwantedLabels: []string{"toUpper", "len"},
		},
		{
			name: "ReaderProtocol",
			source: `import "io"
var value io.Reader
value.|
`,
			want:           []string{"read"},
			unwantedLabels: []string{"_Enum"},
		},
		{
			name: "PromotedFileProtocol",
			source: `import "os"
var value struct { *os.File }
value.|
`,
			want: []string{"_Enum", "read"},
		},
		{
			name: "PromotedFileWithShadowedField",
			source: `import "os"
type Wrapper struct { *os.File }
var value struct {
	Wrapper
	File int
}
value.|
`,
			want: []string{"_Enum", "read"},
		},
		{
			name: "ReaderWithoutFile",
			source: `type Reader struct { *Reader }
func (Reader) Read(p []byte) (int, error) { return 0, nil }
var value Reader
value.|
`,
			want:           []string{"Read"},
			unwantedLabels: []string{"_Enum"},
		},
		{
			name: "PromotedFileWithIncompatibleRead",
			source: `import "os"
type Other struct{}
func (Other) XGo_Enum() int { return 0 }
type Wrapper struct { *os.File; Other }
func (w Wrapper) Read() {}
var value Wrapper
value.|_Enum()
`,
			unwantedLabels: []string{"_Enum", "XGo_Enum"},
		},
		{
			name: "PromotedFileWithReadField",
			source: `import "os"
type Other struct{}
func (Other) XGo_Enum() int { return 0 }
var value struct {
	*os.File
	Other
	Read int
}
value.|_Enum()
`,
			unwantedLabels: []string{"_Enum", "XGo_Enum"},
		},
		{
			name: "PromotedBuiltinFirst",
			source: `import "os"
type Other struct{}
func (Other) XGo_Enum() int { return 0 }
var value struct { *os.File; Other }
value.|_Enum()
`,
			want:           []string{"_Enum"},
			unwantedLabels: []string{"XGo_Enum"},
		},
		{
			name: "PromotedMethodFirst",
			source: `import "os"
type Other struct{}
func (Other) XGo_Enum() int { return 0 }
var value struct { Other; *os.File }
value.|_Enum()
`,
			want:           []string{"XGo_Enum"},
			unwantedLabels: []string{"_Enum"},
		},
		{
			name:           "FunctionValue",
			source:         "var value string\nvar f func() string = value.|\n",
			unwantedLabels: []string{"toUpper", "trimSpace"},
		},
		{
			name:           "ExpectedResult",
			source:         "value := \"abc\"\nvar n int = value.|\n",
			want:           []string{"len", "index"},
			unwantedLabels: []string{"toUpper", "contains"},
		},
		{name: "ChainedCall", source: "value := \"abc\"\nvalue.toUpper().|\n", want: []string{"toLower"}},
		{name: "ChainedProperty", source: "value := \"abc\"\n(value.toUpper).trimSpace.|\n", want: []string{"toLower"}},
		{name: "ChainedSliceProperty", source: "value := \"abc\"\nvalue.fields.|\n", want: []string{"join", "len", "cap"}},
		{name: "ChainedNativeBuiltin", source: "value := \"abc\"\nvalue.len.|\n", want: []string{"string"}},
		{name: "FieldReceiver", source: "var value struct { Name string }\nvalue.Name.|\n", want: []string{"toUpper"}},
		{
			name:           "PackageFunction",
			source:         "import \"strings\"\nstrings.ToUpper.|\n",
			unwantedLabels: []string{"toLower"},
		},
		{
			name: "MethodValueReceiver",
			source: `type Word string
func (w Word) ToUpper() int { return 1 }
var value Word
value.ToUpper.|
`,
			unwantedLabels: []string{"string"},
		},
		{
			name:           "ChainWithMissingArguments",
			source:         "value := \"abc\"\nvalue.replace.|\n",
			unwantedLabels: []string{"toLower"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, pos := typeDisplayTestSource(t, tt.source)
			s := newBuiltinMethodTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			items := completionItemLabels(completionItemsAt(t, s, "main.xgo", pos))
			if tt.exact {
				assert.ElementsMatch(t, tt.want, items)
				return
			}
			for _, label := range tt.want {
				assert.Contains(t, items, label)
			}
			for _, label := range tt.unwantedLabels {
				assert.NotContains(t, items, label)
			}
		})
	}
}

func TestServerTextDocumentCompletionBuiltinMethodReferences(t *testing.T) {
	for _, tt := range []struct {
		name       string
		expression string
		label      string
		want       bool
	}{
		{name: "Assignment", expression: `value.|toUpper = "abc"`, label: "toUpper"},
		{name: "Increment", expression: `value.|len++`, label: "len"},
		{name: "RangeAssignment", expression: `for value.|len = range [1, 2] {}`, label: "len"},
		{name: "AddressOf", expression: `_ = &value.|len`, label: "len"},
		{name: "IndexedAssignment", expression: `value.|fields[0] = "abc"`, label: "fields", want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, "value := \"abc\"\n"+tt.expression+"\n")
			s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
			items := completionItemsAt(t, s, filename, pos)
			assert.Equal(t, tt.want, containsCompletionItemLabel(items, tt.label))
		})
	}
}

func TestServerTextDocumentCompletionBuiltinMethodSignatures(t *testing.T) {
	for _, tt := range []struct {
		name    string
		setup   string
		results string
		label   string
		args    string
		want    string
	}{
		{"Conversion", "value := \"42\"\n", "_, _", "int64", "", "func int64() (i int64, err error)"},
		{"StringArg", "value := \"abc\"\n", "_", "contains", "\"a\"", "func contains(substr string) bool"},
		{"Number", "var value float64 = 1.25\n", "_", "string", "", "func string() string"},
		{"Slice", "value := [\"a\", \"b\"]\n", "_", "join", "\",\"", "func join(sep string) string"},
		{"SliceCap", "value := [1, 2]\n", "_", "cap", "", "func cap() int"},
		{"ChannelLen", "value := make(chan int, 4)\n", "_", "len", "", "func len() int"},
		{"FileEnum", "import \"os\"\nvar value *os.File\n", "_", "_Enum", "", "func _Enum() osx.LineIter"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, tt.setup+"value.|\n")
			s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
			item := completionItemByLabel(completionItemsAt(t, s, filename, pos), tt.label)
			require.NotNil(t, item)
			doc := requireValueAs[MarkupContent](t, item.Documentation.Value)
			assert.Contains(t, doc.Value, tt.want)

			edited := fmt.Sprintf("%s%s = value.%s(%s)\n", tt.setup, tt.results, item.InsertText, tt.args)
			s = newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(edited)})
			_, err := s.getProj().TypeInfo()
			require.NoError(t, err)
		})
	}
}

func TestServerBuiltinMethodCalleeCompletion(t *testing.T) {
	for _, tt := range []struct {
		name, source, present string
		absent                []string
	}{
		{
			name:    "Assignment",
			source:  "var n int\nvalue := \"abc\"\nn = value.|len()\n",
			present: "len",
			absent:  []string{"toUpper", "fields"},
		},
		{
			name:    "WrittenArgument",
			source:  "func use(int) {}\nvalue := \"abc\"\nuse(value.|index(\"a\"))\n",
			present: "index",
			absent:  []string{"len", "indexByte", "toUpper"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, tt.source)
			s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
			_, err := s.requestProject().TypeInfo()
			require.NoError(t, err)

			labels := completionItemLabels(completionItemsAt(t, s, filename, pos))
			assert.Contains(t, labels, tt.present)
			for _, label := range tt.absent {
				assert.NotContains(t, labels, label)
			}
		})
	}
}

func TestServerTextDocumentCompletionBuiltinMethodsWithoutDependencies(t *testing.T) {
	const filename = "main.xgo"
	source, pos := typeDisplayTestSource(t, "value := \"abc\"\nvalue.|\n")
	s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
	proj := s.getProj()
	base := proj.Importer
	proj.Importer = testImporterFunc(func(path string) (*gotypes.Package, error) {
		switch path {
		case "github.com/qiniu/x/stringutil", "github.com/qiniu/x/osx":
			return nil, fs.ErrNotExist
		}
		return base.Import(path)
	})
	items := completionItemLabels(completionItemsAt(t, s, filename, pos))
	assert.Contains(t, items, "toUpper")
	assert.NotContains(t, items, "capitalize")
}

func TestExpressionTypeInfoBuiltinMethodResults(t *testing.T) {
	const filename = "main.xgo"
	s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(`value := "abc"
_ = value.toUpper
_ = value.len
_, _ = value.int64
_ = value.fields
_ = value.toLower()
`)})
	proj := s.requestProject()
	info, err := proj.TypeInfo()
	require.NoError(t, err)
	values, err := expressionTypeInfo(proj)
	require.NoError(t, err)
	file, err := proj.ASTFile(filename)
	require.NoError(t, err)
	want := map[string]string{
		"toUpper": "string",
		"len":     "int",
		"int64":   "(i int64, err error)",
		"fields":  "[]string",
	}
	got := make(map[string]string)
	ast.Inspect(file, func(node ast.Node) bool {
		if sel, ok := node.(*ast.SelectorExpr); ok {
			if typ := values.ImplicitCallTypes[sel]; typ != nil {
				got[sel.Sel.Name] = typ.String()
			}
		}
		return true
	})
	assert.Equal(t, want, got)
	assert.Empty(t, info.ImplicitCallTypes)
	assert.Equal(t, info.Uses, values.Uses)
}

func TestExpressionTypeInfoBuiltinMethodExactSpelling(t *testing.T) {
	const filename = "main.xgo"
	s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(`value := "abc"
_ = value.ToUpper
`)})
	proj := s.requestProject()
	info, err := proj.TypeInfo()
	require.Error(t, err)
	require.NotNil(t, info)
	values, err := expressionTypeInfo(proj)
	require.NoError(t, err)
	file, err := proj.ASTFile(filename)
	require.NoError(t, err)
	var selector *ast.SelectorExpr
	ast.Inspect(file, func(node ast.Node) bool {
		if sel, ok := node.(*ast.SelectorExpr); ok {
			selector = sel
		}
		return true
	})
	require.NotNil(t, selector)
	require.NotNil(t, info.ObjectOf(selector.Sel))
	assert.NotContains(t, values.ImplicitCallTypes, selector)
	assert.NotContains(t, values.ImplicitCallTypes, selector.Sel)
}
