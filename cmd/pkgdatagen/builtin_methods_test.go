package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/format"
	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/xgo/xgoutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assertBuiltinMethodCoverage(t *testing.T, source string) {
	t.Helper()

	dir, err := execGo("list", "-mod=readonly", "-m", "-f", "{{.Dir}}", "github.com/goplus/xgo")
	require.NoError(t, err)
	fset := token.NewFileSet()
	doc, err := parser.ParseFile(fset, filepath.Join(strings.TrimSpace(string(dir)), "builtin", "doc.xgo"), nil, 0)
	require.NoError(t, err)
	probes, err := parser.ParseFile(fset, "builtin_methods.xgo", source, 0)
	require.NoError(t, err)

	ioName := "io"
	for _, spec := range doc.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		require.NoError(t, err)
		if path == "io" && spec.Name != nil {
			ioName = spec.Name.Name
		}
	}
	receiverName := func(expr ast.Expr) string {
		t.Helper()
		var name strings.Builder
		require.NoError(t, format.Node(&name, fset, expr))
		return name.String()
	}

	var want []string
	for _, decl := range doc.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil {
			continue
		}
		receiver := receiverName(fn.Recv.List[0].Type)
		switch receiver + "." + fn.Name.Name {
		case ioName + ".Reader.XGo_Enum":
			want = append(want, "*os.File._Enum")
		case "[]string.Len":
			want = append(want, "[]string.len", "[]int.len", "chan int.len")
		case "[]string.Cap":
			want = append(want, "[]string.cap", "[]int.cap")
		default:
			want = append(want, receiver+"."+xgoutil.MemberAliasName(fn.Name.Name))
		}
	}
	require.NotEmpty(t, want)

	var got []string
	for _, decl := range probes.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		require.NotEmpty(t, fn.Type.Params.List)
		require.NotNil(t, fn.Body)
		require.Len(t, fn.Body.List, 1)
		ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
		require.True(t, ok)
		require.Len(t, ret.Results, 1)
		call, ok := ret.Results[0].(*ast.CallExpr)
		require.True(t, ok)
		sel, ok := call.Fun.(*ast.SelectorExpr)
		require.True(t, ok)
		got = append(got, receiverName(fn.Type.Params.List[0].Type)+"."+sel.Sel.Name)
	}
	assert.ElementsMatch(t, want, got)
}

func TestBuiltinMethodCalls(t *testing.T) {
	t.Run("MethodDeclarations", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "doc.xgo")
		require.NoError(t, os.WriteFile(filename, []byte(`package builtin

import (
	reader "io"
	"reflect"
	lines "example.com/lines"
)

func Type(v any) reflect.Type

// XGo_Enum iterates over the reader.
func (r reader.Reader) XGo_Enum() lines.Iterator
func (v [] string) Len() int
func (v []string) Cap() int
func (s string) ContainsAll(parts ...string) bool
`), 0o644))
		source, err := builtinMethodCalls(filename)
		require.NoError(t, err)
		for _, want := range []string{
			`import "os"`,
			`import lines "example.com/lines"`,
			"// XGo_Enum iterates over the reader.",
			"(r *os.File) lines.Iterator { return r._Enum() }",
			"(v [] string) int { return v.len() }",
			"(v []int) int { return v.len() }",
			"(v chan int) int { return v.len() }",
			"(v []string) int { return v.cap() }",
			"(v []int) int { return v.cap() }",
			"(s string, parts ...string) bool { return s.containsAll(parts...) }",
		} {
			assert.Contains(t, source, want)
		}
		for _, unwanted := range []string{`"io"`, `import "reflect"`, "func Type", "(v chan int) int { return v.cap() }"} {
			assert.NotContains(t, source, unwanted)
		}
		_, err = parser.ParseFile(token.NewFileSet(), "builtin_methods.xgo", source, 0)
		require.NoError(t, err)
	})

	t.Run("DeclaredPackageName", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "doc.xgo")
		require.NoError(t, os.WriteFile(filename, []byte(`package builtin

import "math/rand/v2"

func (s string) Pick(source rand.Source) string
`), 0o644))
		source, err := builtinMethodCalls(filename)
		require.NoError(t, err)
		assert.Contains(t, source, `import "math/rand/v2"`)
		assert.Contains(t, source, "source rand.Source")
	})

	for _, tt := range []struct {
		name, source, wantError string
	}{
		{name: "InvalidSource", source: "package", wantError: "failed to parse XGo builtin documentation"},
		{
			name:      "UnresolvedImport",
			source:    "package builtin\nimport \"xgolswtestmissing\"\nfunc (s string) Len() int\n",
			wantError: `failed to resolve XGo builtin documentation import "xgolswtestmissing"`,
		},
		{name: "NoMethods", source: "package builtin\nfunc Echo(v any)\n", wantError: "no builtin methods"},
		{
			name: "UnnamedReceiver", source: "package builtin\nfunc (string) ToUpper() string\n",
			wantError: "builtin method \"ToUpper\" requires one named receiver",
		},
		{
			name: "UnnamedParameter", source: "package builtin\nfunc (s string) Contains(string) bool\n",
			wantError: "builtin method \"Contains\" has an unnamed parameter",
		},
		{
			name: "BlankParameter", source: "package builtin\nfunc (s string) Contains(_ string) bool\n",
			wantError: "builtin method \"Contains\" has a blank parameter",
		},
		{
			name: "NoResult", source: "package builtin\nfunc (s string) ToUpper()\n",
			wantError: "builtin method \"ToUpper\" requires a result",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "doc.xgo")
			require.NoError(t, os.WriteFile(filename, []byte(tt.source), 0o644))
			_, err := builtinMethodCalls(filename)
			require.ErrorContains(t, err, tt.wantError)
		})
	}
}
