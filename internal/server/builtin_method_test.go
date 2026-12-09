//go:build !test_no_pkgdata

package server

import (
	"testing"

	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadBuiltinMethods(t *testing.T) {
	t.Run("BundledProbes", func(t *testing.T) {
		s := newBuiltinMethodTestServer(t, nil)
		source, err := pkgdata.BuiltinMethodSource()
		require.NoError(t, err)
		methods, err := loadBuiltinMethods(s.getProj(), source)
		require.NoError(t, err)
		assert.Contains(t, methods["string"].methods, "toUpper")
		assert.Contains(t, methods[builtinFileReceiverGroup].methods, "_Enum")
	})

	const validProbe = "func Upper(s string) string { return s.toUpper() }\n"
	for _, tt := range []struct {
		name      string
		probe     string
		wantError string
	}{
		{"MissingBody", "func Broken(s string) string", "invalid builtin method probe Broken"},
		{"EmptyBody", "func Broken(s string) (out string) {}", "invalid builtin method probe Broken"},
		{"DifferentStatement", "func Broken(s string) { echo s }", "invalid builtin method probe Broken"},
		{"EmptyReturn", "func Broken(s string) (out string) { return }", "invalid builtin method probe Broken"},
		{"NonCallReturn", "func Broken(s string) string { return s }", "invalid builtin method probe Broken"},
		{"NonSelectorCall", "func Broken(s, arg string) int { return len(arg) }", "invalid builtin method probe Broken"},
		{"NoReceiver", `func Broken() string { return "x".toLower() }`, "invalid builtin method probe Broken"},
		{"WrongReceiver", "func Broken(s, other string) bool { return other.contains(other) }", "invalid builtin method probe Broken"},
		{"MissingArgument", "func Broken(s string, v int) string { return s.toLower() }", "invalid builtin method probe Broken"},
		{"WrongArgument", "func Broken(s string, v bool) string { return s.repeat(2) }", "invalid builtin method probe Broken"},
		{"VariadicReceiver", "func Broken(s ...string) int { return s.len() }", "signature mismatch in builtin method probe Broken"},
		{"WrongResultType", "func Broken(s string) int { return s.toLower() }", "signature mismatch in builtin method probe Broken"},
		{"WrongResultCount", "func Broken(s string) int { return s.int64() }", "signature mismatch in builtin method probe Broken"},
		{"UnknownMethod", "func Broken(s string) string { return s.unknown() }", "has no field or method unknown"},
		{"UnresolvedSelector", "func Broken(m map[string]func() int) int { return m.foo() }", "unresolved builtin method probe Broken"},
		{"DuplicateMethod", "func Broken(s string) string { return s.toUpper() }", "duplicate builtin method string.toUpper"},
		{
			name: "UnsupportedReceiver",
			probe: `type Record struct{}
func (r Record) Number() int { return 0 }
func Broken(r Record) int { return r.number() }
`,
			wantError: "unsupported builtin method receiver",
		},
		{
			name: "FileWithOrdinaryMethod",
			probe: `import "os"

type Other struct{}
func (o Other) XGo_Enum() int { return 0 }
type File struct { Other; *os.File }
func Broken(f File) int { return f._Enum() }
`,
			wantError: "invalid file builtin implementation",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newBuiltinMethodTestServer(t, nil)
			source := "package builtin\n" + tt.probe + "\n" + validProbe
			methods, err := loadBuiltinMethods(s.getProj(), source)
			require.ErrorContains(t, err, tt.wantError)
			require.Len(t, methods, 1)
			assert.Len(t, methods["string"].methods, 1)
			assert.Contains(t, methods["string"].methods, "toUpper")
		})
	}

	for _, tt := range []struct {
		name      string
		source    string
		wantError string
	}{
		{"InvalidSource", "package", "expected"},
		{"NoProbes", "package builtin\n", "no builtin method probes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newBuiltinMethodTestServer(t, nil)
			methods, err := loadBuiltinMethods(s.getProj(), tt.source)
			assert.ErrorContains(t, err, tt.wantError)
			assert.Empty(t, methods)
		})
	}
}
