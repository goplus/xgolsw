//go:build !test_no_pkgdata

package server

import (
	gotypes "go/types"
	"html/template"
	"strings"
	"testing"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/xgo/xgoutil"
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

func TestServerBuiltinMethodArgumentCompletion(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup string
		call  string
	}{
		{name: "MissingArgument", setup: "value := \"text\"\n", call: "value.repeat(|)"},
		{name: "ExistingArgument", setup: "value := \"text\"\n", call: "(value.Repeat)(|number)"},
		{name: "LaterArgument", setup: "value := \"text\"\n", call: "value.replace(\"a\", \"b\", |number)"},
		{name: "TupleLiteral", setup: "value := \"text\"\n", call: "value.replace((\"a\", \"b\", |number))"},
		{name: "SliceReceiver", setup: "value := [\"text\"]\n", call: "value.repeat(|number)"},
		{
			name:  "ArgumentMember",
			setup: "var options struct { number int; label string }\nvalue := \"text\"\n",
			call:  "value.repeat(options.|number)",
		},
		{
			name: "ArgumentCallMember",
			setup: `type Options struct{}
func (Options) number() int { return 2 }
func (Options) label() string { return "text" }
var options Options
value := "text"
`,
			call: "value.replace(\"a\", \"b\", options.|number())",
		},
		{name: "PackageFunction", setup: "import \"strings\"\n", call: "strings.Repeat(label, |number)"},
		{
			name:  "Shadowed",
			setup: "type Text string\nfunc (v Text) Contains(index int) bool { return index < len(v) }\nvar value Text\n",
			call:  "value.contains(|number)",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, tt.setup+"number := 2\nlabel := \"text\"\necho number, label\n_ = "+tt.call+"\n")
			s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
			items := completionItemsAt(t, s, filename, pos)
			assert.True(t, containsCompletionItemLabel(items, "number"))
			assert.False(t, containsCompletionItemLabel(items, "label"))
		})
	}

	t.Run("NestedCallResult", func(t *testing.T) {
		const filename = "main.xgo"
		source, pos := typeDisplayTestSource(t, `func Pair() (string, string) { return "a", "b" }
func Word() string { return "word" }
value := "text"
_ = value.replaceAll(pa|ir())
`)
		s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
		items := completionItemsAt(t, s, filename, pos)
		assert.True(t, containsCompletionItemLabel(items, "Word"))
		assert.False(t, containsCompletionItemLabel(items, "Pair"))
	})
}

func TestServerBuiltinMethodInputSlots(t *testing.T) {
	const filename = "main.xgo"
	const source = `import "strings"
func Number() int { return 2 }
func Label() string { return "text" }
value := "text"
values := ["text"]
echo value.repeat(5), values.repeat(6), strings.Repeat(value, 7)
`
	s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
	requireNoDiagnostics(t, s)
	slots, err := s.xgoGetInputSlots([]XGoGetInputSlotsParams{{TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)}}})
	require.NoError(t, err)
	var arguments []string
	for _, slot := range slots {
		if slot.Range.Start.Line != 5 || slot.Input.Type != XGoInputTypeInteger {
			continue
		}
		start := PositionOffset([]byte(source), slot.Range.Start)
		end := PositionOffset([]byte(source), slot.Range.End)
		arguments = append(arguments, source[start:end])
		assert.Equal(t, XGoInputTypeInteger, slot.Accept.Type)
		assert.Contains(t, slot.PredefinedNames, "number")
		assert.NotContains(t, slot.PredefinedNames, "label")
	}
	assert.Equal(t, []string{"5", "6", "7"}, arguments)
}

func TestServerBuiltinMethodSignatures(t *testing.T) {
	const filename = "main.xgo"
	probes, err := pkgdata.BuiltinMethodSource()
	require.NoError(t, err)
	source := strings.Replace(probes, "package builtin", "package main", 1)
	s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
	proj := s.requestProject()
	file, err := proj.ASTFile(filename)
	require.NoError(t, err)
	info, err := expressionTypeInfo(proj)
	require.NoError(t, err)
	require.NotNil(t, info)

	var wantHints []InlayHint
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		call, sel := builtinMethodProbeCall(fn)
		require.NotNil(t, call)
		_, sig, params := xgoutil.ResolveCallExprSignature(info, call)
		require.NotNil(t, sig, fn.Name.Name)
		probe := requireValueAs[*gotypes.Func](t, info.Defs[fn.Name]).Signature()
		assert.True(t, gotypes.Identical(probe.Results(), sig.Results()), fn.Name.Name)
		require.Equal(t, len(call.Args), params.Len(), fn.Name.Name)
		for i, arg := range call.Args {
			name := requireValueAs[*ast.Ident](t, arg).Name
			assert.Equal(t, name, params.At(i).Name(), fn.Name.Name)
			assert.True(t, gotypes.Identical(probe.Params().At(i+1).Type(), params.At(i).Type()), fn.Name.Name)
			wantHints = append(wantHints, InlayHint{
				Position: FromPosition(proj, file, proj.Fset.PositionFor(arg.Pos(), false)),
				Label:    name,
				Kind:     Parameter,
			})
		}
		pos := FromPosition(proj, file, proj.Fset.PositionFor(sel.Sel.Pos(), false))
		hover, err := s.textDocumentHover(&HoverParams{TextDocumentPositionParams: TextDocumentPositionParams{
			TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
			Position:     pos,
		}})
		require.NoError(t, err)
		require.NotNil(t, hover, fn.Name.Name)
		display := newTypeDisplay(proj, file, sel.Pos())
		overview := display.functionOverview(sel.Sel.Name, sig, params, 0)
		assert.Contains(t, hover.Contents.Value, `overview="`+template.HTMLEscapeString(overview)+`"`, fn.Name.Name)
		assert.Contains(t, hover.Contents.Value, fn.Doc.Text(), fn.Name.Name)
		assert.Equal(t, RangeForNode(proj, sel.Sel), hover.Range)
	}
	require.NotEmpty(t, wantHints)
	hints, err := s.textDocumentInlayHint(&InlayHintParams{
		TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
		Range:        Range{End: Position{Line: uint32(strings.Count(source, "\n"))}},
	})
	require.NoError(t, err)
	assert.Equal(t, wantHints, hints)
}

func TestServerBuiltinMethodHover(t *testing.T) {
	for _, tt := range []struct {
		name, source, want string
	}{
		{
			name:   "ImplicitIndexedResult",
			source: "words := [\"text\"]\n_ = words.toU|pper[0]\n",
			want:   "func toUpper() []string",
		},
		{
			name:   "PromotedFile",
			source: "import \"os\"\nvar r struct{ *os.File }\n_ = r._E|num()\n",
			want:   "func _Enum() osx.LineIter",
		},
		{
			name:   "PackageFunction",
			source: "import \"strings\"\n_ = strings.Rep|eat(\"text\", 2)\n",
			want:   "func repeat(s string, count int) string",
		},
		{
			name:   "Shadowed",
			source: "type Text string\nfunc (v Text) Repeat(times int) string { return string(v) }\nvar v Text\n_ = v.rep|eat(2)\n",
			want:   "func Repeat(times int) string",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, tt.source)
			s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
			requireNoDiagnostics(t, s)
			hover, err := s.textDocumentHover(&HoverParams{TextDocumentPositionParams: TextDocumentPositionParams{
				TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
				Position:     pos,
			}})
			require.NoError(t, err)
			require.NotNil(t, hover)
			assert.Contains(t, hover.Contents.Value, `overview="`+tt.want+`"`)
		})
	}
}
