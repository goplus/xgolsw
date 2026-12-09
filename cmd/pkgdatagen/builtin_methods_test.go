package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

	for _, tt := range []struct {
		name, source, wantError string
	}{
		{name: "InvalidSource", source: "package", wantError: "failed to parse XGo builtin documentation"},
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
