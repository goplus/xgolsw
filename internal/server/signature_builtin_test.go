//go:build !test_no_pkgdata

package server

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerSignatureHelpBuiltinMethods(t *testing.T) {
	for _, tt := range []struct {
		name, setup, call, want string
		active                  uint32
		wantDoc                 string
	}{
		{
			name:    "Conversion",
			setup:   "v := \"42\"\n",
			call:    "_, _ = v.int64(|)",
			want:    "int64() (i int64, err error)",
			wantDoc: "Int64 is equivalent to strconv.ParseInt(s, 10, 64)",
		},
		{name: "Length", setup: "v := \"42\"\n", call: "echo v.len(|)", want: "len() int"},
		{name: "SliceCapacity", setup: "v := [1, 2]\n", call: "echo v.cap(|)", want: "cap() int"},
		{name: "ImplicitLength", setup: "v := \"42\"\n", call: "_ = v.le|n", want: "len() int"},
		{name: "IndexedGetter", setup: "v := [\"42\"]\n", call: "_ = v.toU|pper[0]", want: "toUpper() []string"},
		{name: "SecondArgument", setup: "v := \"42\"\n", call: "echo v.replaceAll(\"4\", |\"1\")", want: "replaceAll(old string, new string) string", active: 1},
		{name: "Command", setup: "v := \"42\"\n", call: "v.replaceAll \"4\", |\"1\"", want: "replaceAll(old string, new string) string", active: 1},
		{name: "ExcessArgument", setup: "v := \"42\"\n", call: "echo v.replaceAll(\"4\", \"1\", 1|23)", want: "replaceAll(old string, new string) string", active: 1},
		{name: "MissingArgument", setup: "v := \"42\"\n", call: "echo v.contains(|)", want: "contains(substr string) bool"},
		{name: "UnclosedCall", setup: "v := \"42\"\n", call: "echo v.contains(|", want: "contains(substr string) bool"},
		{name: "ExactSpelling", setup: "v := \"42\"\n", call: "echo (v.Contains)(|\"4\")", want: "Contains(substr string) bool"},
		{name: "PromotedFile", setup: "import \"os\"\nvar v struct { *os.File }\n", call: "echo v._Enum(|)", want: "_Enum() osx.LineIter"},
		{
			name:  "Shadowed",
			setup: "type Text string\nfunc (v Text) Contains(n int) int { return n }\nvar v Text\n",
			call:  "echo v.contains(|1)",
			want:  "Contains(n int) int",
		},
		{
			name:   "PackageFunction",
			setup:  "import \"strings\"\n",
			call:   "echo strings.Contains(\"42\", |\"4\")",
			want:   "contains(s string, substr string) bool",
			active: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, tt.setup+tt.call+"\n")
			s := newBuiltinMethodTestServer(t, map[string][]byte{filename: []byte(source)})
			help, err := s.textDocumentSignatureHelp(&SignatureHelpParams{TextDocumentPositionParams: TextDocumentPositionParams{
				TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
				Position:     pos,
			}})
			require.NoError(t, err)
			require.NotNil(t, help)
			require.Len(t, help.Signatures, 1)
			signature := help.Signatures[0]
			assert.Equal(t, tt.want, signature.Label)
			assert.Equal(t, tt.active, help.ActiveParameter)
			if tt.wantDoc != "" {
				require.NotNil(t, signature.Documentation)
				assert.Contains(t, requireValueAs[string](t, signature.Documentation.Value), tt.wantDoc)
			}
		})
	}
}
