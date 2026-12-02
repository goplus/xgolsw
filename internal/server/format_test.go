package server

import (
	"bytes"
	"encoding/json"
	gotypes "go/types"
	"io/fs"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/format"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/testframework"
	"github.com/goplus/xgolsw/jsonrpc2"
	"github.com/goplus/xgolsw/xgo/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerTextDocumentFormatting(t *testing.T) {
	t.Run("ForPhrase", func(t *testing.T) {
		for _, tt := range []struct {
			name   string
			source string
			want   string
		}{
			{
				name:   "OneLine",
				source: "func run() { for value <- [1] { println value } }\n",
				want:   "func run() {\n\tfor value in [1] {\n\t\tprintln value\n\t}\n}\n",
			},
			{
				name: "Multiline",
				source: `func run() {
for value <- [1] {
println value
}
}
`,
				want: "func run() {\n\tfor value in [1] {\n\t\tprintln value\n\t}\n}\n",
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				s := newImportTestServer(t, map[string][]byte{"main.xgo": []byte(tt.source)})
				t.Cleanup(s.Close)
				params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"}}
				edits, err := s.textDocumentFormatting(params)
				require.NoError(t, err)
				require.Len(t, edits, 1)
				assert.Equal(t, tt.want, edits[0].NewText)

				s.ModifyFiles([]FileChange{{Path: "main.xgo", Content: []byte(edits[0].NewText), Version: 1}})
				requireNoDiagnostics(t, s)
				edits, err = s.textDocumentFormatting(params)
				require.NoError(t, err)
				assert.Empty(t, edits)
			})
		}
	})

	t.Run("ConcurrentRequests", func(t *testing.T) {
		const source = `var value int
func Work() { value = measure(1) }
`
		s := newFrameworkTestServer(t, map[string][]byte{"main_fixture.gox": []byte(source)})
		proj := s.getProj()
		fallback := proj.Importer
		var activeImports, concurrentImports atomic.Int32
		proj.Importer = testImporterFunc(func(path string) (*gotypes.Package, error) {
			if activeImports.Add(1) > 1 {
				concurrentImports.Add(1)
			}
			defer activeImports.Add(-1)
			runtime.Gosched()
			return fallback.Import(path)
		})
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 16)
		for i := range errs {
			wg.Go(func() {
				<-start
				if i%2 == 0 {
					_, errs[i] = formatSource(proj, "main_fixture.gox", []byte(source))
				} else {
					_, errs[i] = s.textDocumentDocumentHighlight(&DocumentHighlightParams{
						TextDocumentPositionParams: TextDocumentPositionParams{
							TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
							Position:     Position{Character: 5},
						},
					})
				}
			})
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
		assert.Zero(t, concurrentImports.Load())
	})

	t.Run("CallbackOverloads", func(t *testing.T) {
		for _, tt := range []struct {
			name         string
			filename     string
			declarations string
			call         string
			newServer    testServerFactory
			wantUnused   int
			tuple        bool
		}{
			{
				name: "Function", filename: "main.xgo", call: "handle", newServer: newTestServer,
				declarations: `func handleEmpty(name string, callback func()) {}
func handleValue(name string, callback func(int)) {}
func handle = (
	handleEmpty
	handleValue
)
`,
			},
			{
				name: "TupleOverload", filename: "main.xgo", call: "handle", newServer: newTestServer, tuple: true,
				declarations: `func handleEmpty(name string, callback func()) {}
func handleValue(name string, callback func(int)) {}
func handle = (
handleEmpty
handleValue
)
`,
			},
			{
				name: "TupleOtherArgumentMismatch", filename: "main.xgo", call: "handle", newServer: newTestServer, tuple: true, wantUnused: 1,
				declarations: `func handleEmpty(name int, callback func()) {}
func handleValue(name string, callback func(int)) {}
func handle = (
handleEmpty
handleValue
)
`,
			},
			{
				name: "OtherArgumentMismatch", filename: "main.xgo", call: "handle", newServer: newTestServer, wantUnused: 1,
				declarations: `func handleEmpty(name int, callback func()) {}
func handleValue(name string, callback func(int)) {}
func handle = (
	handleEmpty
	handleValue
)
`,
			},
			{
				name: "NoOverload", filename: "main.xgo", call: "handle", newServer: newTestServer, wantUnused: 1,
				declarations: "func handle(name string, callback func(int)) {}\n",
			},
			{
				name: "FunctionValue", filename: "main.xgo", call: "handle", newServer: newTestServer, wantUnused: 1,
				declarations: "var handle = func(name string, callback func(int)) {}\n",
			},
			{name: "ProjectMethod", filename: "main_fixture.gox", call: "onEvent", newServer: newFrameworkTestServer},
			{name: "WorkMethod", filename: "Worker_fixture.gox", call: "onEvent", newServer: newFrameworkTestServer},
			{
				name: "ImportedMethod", filename: "main.xgo", call: "item.onEvent", newServer: newFrameworkTestServer,
				declarations: `import f "example.com/framework"
var item f.Item
`,
			},
			{
				name: "EmbeddedMethod", filename: "main.xgo", call: "item.onEvent", newServer: newFrameworkTestServer,
				declarations: `import "example.com/framework"
type Record struct { framework.Item }
var item Record
`,
			},
			{
				name: "WorkInstance", filename: "main_fixture.gox", call: "Worker.onEvent", newServer: newFrameworkTestServer,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				call := func(body string) string {
					args := "\"event\", (value) => { println " + body + " }"
					if tt.tuple {
						return tt.call + "((" + args + "))"
					}
					return tt.call + " " + args
				}
				source := tt.declarations + "func run() {\n\t" + call("\"unused\"") + "\n\t" + call("value") + "\n}\n"
				files := map[string][]byte{tt.filename: []byte(source)}
				if tt.name == "WorkMethod" {
					files["main_fixture.gox"] = nil
				}
				if tt.name == "WorkInstance" {
					files["Worker_fixture.gox"] = nil
				}
				s := tt.newServer(t, files)
				_, err := s.getProj().TypeInfo()
				require.NoError(t, err)
				params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(tt.filename)}}
				edits, err := s.textDocumentFormatting(params)
				require.NoError(t, err)
				require.Len(t, edits, 1)
				s.ModifyFiles([]FileChange{{Path: tt.filename, Content: []byte(edits[0].NewText), Version: 1}})
				_, err = s.getProj().TypeInfo()
				require.NoError(t, err)
				file, err := s.getProj().ASTFile(tt.filename)
				require.NoError(t, err)
				var paramsCount []int
				ast.Inspect(file, func(node ast.Node) bool {
					if lambda, ok := node.(*ast.LambdaExpr); ok {
						paramsCount = append(paramsCount, len(lambda.Lhs))
					}
					return true
				})
				assert.Equal(t, []int{tt.wantUnused, 1}, paramsCount)
				edits, err = s.textDocumentFormatting(params)
				require.NoError(t, err)
				assert.Empty(t, edits)
			})
		}
	})

	t.Run("CallbackOverloadArity", func(t *testing.T) {
		const integerOverloads = `const limit = 1 << 8
func withValue(count int, callback func(int)) {}
func withoutValue(count uint8, callback func()) {}
`
		for _, tt := range []struct {
			name         string
			filename     string
			declarations string
			call         string
			methods      string
			wantParams   int
			wantResult   string
		}{
			{
				name: "Function", filename: "main.xgo",
				declarations: `func withValue(callback func(int)) {}
func withoutValue(callback func(), required int) {}
`,
				call:       "use value => {}",
				wantParams: 1,
			},
			{
				name: "DifferentResultTypes", filename: "main.xgo",
				declarations: `func withValue(callback func(int)) int { return 1 }
func withoutValue(callback func()) string { return "text" }
`,
				call:       "var result = use(value => {})",
				wantParams: 1,
				wantResult: "int",
			},
			{
				name: "MatchingResultTypes", filename: "main.xgo",
				declarations: `type Result int
func withValue(callback func(int)) Result { return 1 }
func withoutValue(callback func()) Result { return 1 }
`,
				call:       "var result = use(value => {})",
				wantResult: "main.Result",
			},
			{
				name: "MatchingCallbackResultTypes", filename: "main.xgo",
				declarations: `func withValue(callback func(int) (original *int)) {}
func withoutValue(callback func() (replacement *int)) {}
`,
				call: "use value => { return nil }",
			},
			{
				name: "UnusedParameterChain", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\n",
				methods: `func Use__0(callback func()) {}
func Use__1(callback func(int)) {}
func Use__2(callback func(int, int)) {}
`,
				call: "f.use((first, second) => {})",
			},
			{
				name: "UnusedParameterChainChangesResult", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\n",
				methods: `func Use__0(callback func()) string { return "text" }
func Use__1(callback func(int)) int { return 1 }
func Use__2(callback func(int, int)) int { return 1 }
`,
				call:       "var result = f.use((first, second) => {})",
				wantParams: 1,
				wantResult: "int",
			},
			{
				name: "LeadingArgument", filename: "main.xgo",
				declarations: `func withValue(name string, callback func(int)) {}
func withoutValue(name string, callback func(), required int) {}
`,
				call:       `use "event", value => {}`,
				wantParams: 1,
			},
			{
				name: "OutOfRangeConstant", filename: "main.xgo",
				declarations: integerOverloads,
				call:         "use limit, value => {}",
				wantParams:   1,
			},
			{
				name: "RepresentableConstant", filename: "main.xgo",
				declarations: integerOverloads,
				call:         "use 255, value => {}",
			},
			{
				name: "OutOfRangeFloat", filename: "main.xgo",
				declarations: `const limit = 1e40
func withValue(count float64, callback func(int)) {}
func withoutValue(count float32, callback func()) {}
`,
				call:       "use limit, value => {}",
				wantParams: 1,
			},
			{
				name: "UninferableGenericOverload", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\n",
				methods: `func Use__0[T any](callback func()) {}
func Use__1(callback func(int)) {}
`,
				call:       "f.use value => {}",
				wantParams: 1,
			},
			{
				name: "TupleExpansion", filename: "main.xgo",
				declarations: `func withValue(name string, callback func(int)) {}
func withoutValue(name string, callback func(), required int) {}
`,
				call:       `use(("event", value => {}))`,
				wantParams: 1,
			},
			{
				name: "ProjectMethod", filename: "main_fixture.gox",
				call: "onEvent value => {}",
				methods: `func (app *App) OnEvent__0(callback func(), required int) {}
func (app *App) OnEvent__1(callback func(int)) {}
`,
				wantParams: 1,
			},
			{
				name: "ImportedMethod", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\nvar item f.Item\n",
				call:         "item.onEvent value => {}",
				methods: `func (item *Item) OnEvent__0(callback func(), required int) {}
func (item *Item) OnEvent__1(callback func(int)) {}
`,
				wantParams: 1,
			},
			{
				name: "RequiredBeforeOptionalTail", filename: "main.xgo",
				declarations: `func withValue(callback func(int)) {}
func withoutValue(callback func(), required int, count int?) {}
`,
				call:       "use value => {}",
				wantParams: 1,
			},
			{
				name: "RequiredBeforeVariadicTail", filename: "main.xgo",
				declarations: `func withValue(callback func(int)) {}
func withoutValue(callback func(), required int, values ...int) {}
`,
				call:       "use value => {}",
				wantParams: 1,
			},
			{
				name: "OptionalTail", filename: "main.xgo",
				declarations: `func withValue(callback func(int)) {}
func withoutValue(callback func(), count int?) {}
`,
				call: "use value => {}",
			},
			{
				name: "MultipleOptionalTails", filename: "main.xgo",
				declarations: `func withValue(callback func(int)) {}
func withoutValue(callback func(), count int?, name string?) {}
`,
				call: "use value => {}",
			},
			{
				name: "TupleOptionalTail", filename: "main.xgo",
				declarations: `func withValue(name string, callback func(int)) {}
func withoutValue(name string, callback func(), count int?) {}
`,
				call: `use(("event", value => {}))`,
			},
			{
				name: "VariadicTail", filename: "main.xgo",
				declarations: `func withValue(callback func(int)) {}
func withoutValue(callback func(), values ...int) {}
`,
				call: "use value => {}",
			},
			{
				name: "VariadicEllipsis", filename: "main.xgo",
				declarations: `var values []int
func withValue(callback func(int), values ...int) {}
func withoutValue(callback func(), values ...int) {}
`,
				call: "use value => {}, values...",
			},
			{
				name: "NonVariadicEllipsis", filename: "main.xgo",
				declarations: `var values []int
func withValue(callback func(int), values ...int) {}
func withoutValue(callback func(), values []int) {}
`,
				call:       "use value => {}, values...",
				wantParams: 1,
			},
			{
				name: "MissingEllipsisSlot", filename: "main.xgo",
				declarations: `var values []int
func withValue(callback func(int), values ...int) {}
func withoutValue(callback func(), values []int?, rest ...string) {}
`,
				call:       "use value => {}, values...",
				wantParams: 1,
			},
			{
				name: "OptionalAndVariadicTail", filename: "main.xgo",
				declarations: `func withValue(callback func(int)) {}
func withoutValue(callback func(), count int?, values ...int) {}
`,
				call: "use value => {}",
			},
			{
				name: "ProvidedRequiredTail", filename: "main.xgo",
				declarations: `func withValue(callback func(int), required int) {}
func withoutValue(callback func(), required int) {}
`,
				call: "use value => {}, 1",
			},
			{
				name: "Keyword", filename: "main.xgo",
				declarations: `type First struct { Handler func() }
type Second struct { Handler func(int) }
func withValue(opts Second?) {}
func withoutValue(required int, opts First?) {}
`,
				call:       "use handler = value => {}",
				wantParams: 1,
			},
			{
				name: "KeywordAndOptionalTail", filename: "main.xgo",
				declarations: `type First struct { Handler func() }
type Second struct { Handler func(int) }
func withValue(opts Second?) {}
func withoutValue(opts First?, count int?) {}
`,
				call: "use handler = value => {}",
			},
			{
				name: "TemplateMethod", filename: "main_fixture.gox",
				call: "onEvent value => {}",
				methods: `func XGot_App_OnEvent__0(app *App, callback func(), required int) {}
func XGot_App_OnEvent__1(app *App, callback func(int)) {}
`,
				wantParams: 1,
			},
			{
				name: "TemplateMethodOptionalTail", filename: "main_fixture.gox",
				call: "onEvent value => {}",
				methods: `func XGot_App_OnEvent__0(app *App, callback func(), __xgo_optional_count int) {}
func XGot_App_OnEvent__1(app *App, callback func(int)) {}
`,
			},
			{
				name: "ImportedOptionalTail", filename: "main_fixture.gox",
				call: "onEvent value => {}",
				methods: `func (app *App) OnEvent__0(callback func(), __xgo_optional_count int) {}
func (app *App) OnEvent__1(callback func(int)) {}
`,
			},
			{
				name: "GenericOptional", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\n",
				call:         "f.use 1, value => {}",
				methods: `func Use__0[T any](name T, callback func(), __xgo_optional_count int) {}
func Use__1[T any](name T, callback func(int)) {}
`,
				wantParams: 1,
			},
			{
				name: "GenericOptionalSupplied", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\n",
				call:         "f.use 1, value => {}, 0",
				methods: `func Use__0[T any](name T, callback func(), __xgo_optional_count int) {}
func Use__1[T any](name T, callback func(int), count int) {}
`,
			},
			{
				name: "GenericVariadic", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\n",
				call:         "f.use 1, value => {}",
				methods: `func Use__0[T any](name T, callback func(), values ...int) {}
func Use__1[T any](name T, callback func(int)) {}
`,
			},
			{
				name: "GenericVariadicTypeParam", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\n",
				call:         "f.use 1, value => {}",
				methods: `func Use__0[T any](name T, callback func(), values ...T) {}
func Use__1[T any](name T, callback func(int)) {}
`,
				wantParams: 1,
			},
			{
				name: "GenericVariadicTypeParamSupplied", filename: "main.xgo",
				declarations: "import f \"example.com/framework\"\n",
				call:         "f.use 1, value => {}, 2",
				methods: `func Use__0[T any](name T, callback func(), values ...T) {}
func Use__1[T any](name T, callback func(int), values ...T) {}
`,
			},
			{
				name: "PartialXGoxOptional", filename: "main_fixture.gox",
				call: "onEvent int, 1, \"event\", value => {}",
				methods: `func XGot_App_XGox_OnEvent__0[T, U any](app *App, name T, other U, callback func(), __xgo_optional_count int) {}
func XGot_App_XGox_OnEvent__1[T, U any](app *App, name T, other U, callback func(int)) {}
`,
				wantParams: 1,
			},
			{
				name: "PartialXGoxOptionalSupplied", filename: "main_fixture.gox",
				call: "onEvent int, 1, \"event\", value => {}, 0",
				methods: `func XGot_App_XGox_OnEvent__0[T, U any](app *App, name T, other U, callback func(), __xgo_optional_count int) {}
func XGot_App_XGox_OnEvent__1[T, U any](app *App, name T, other U, callback func(int), count int) {}
`,
			},
			{
				name: "PartialXGoxVariadicTypeParam", filename: "main_fixture.gox",
				call: "onEvent int, 1, \"event\", value => {}",
				methods: `func XGot_App_XGox_OnEvent__0[T, U any](app *App, name T, other U, callback func(), values ...T) {}
func XGot_App_XGox_OnEvent__1[T, U any](app *App, name T, other U, callback func(int)) {}
`,
				wantParams: 1,
			},
			{
				name: "FullXGoxOptional", filename: "main_fixture.gox",
				call: "onEvent int, string, 1, \"event\", value => {}",
				methods: `func XGot_App_XGox_OnEvent__0[T, U any](app *App, name T, other U, callback func(), __xgo_optional_count int) {}
func XGot_App_XGox_OnEvent__1[T, U any](app *App, name T, other U, callback func(int)) {}
`,
			},
			{
				name: "FullXGoxVariadicTypeParam", filename: "main_fixture.gox",
				call: "onEvent int, 1, value => {}",
				methods: `func XGot_App_XGox_OnEvent__0[T any](app *App, name T, callback func(), values ...T) {}
func XGot_App_XGox_OnEvent__1[T any](app *App, name T, callback func(int)) {}
`,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				source := tt.declarations
				if tt.methods == "" {
					source += "func use = (\nwithoutValue\nwithValue\n)\n"
				}
				source += tt.call + "\n"
				s := newImportTestServer(t, map[string][]byte{tt.filename: []byte(source)})
				if tt.methods != "" {
					setImportTestFrameworkMethods(t, s, tt.methods)
				}
				t.Cleanup(s.Close)
				requireNoDiagnostics(t, s)
				replier, ok := s.replier.(*mockReplier)
				require.True(t, ok)
				initializeServerForTest(t, s, replier)
				params := DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(tt.filename)}}
				call, err := jsonrpc2.NewCall(jsonrpc2.NewStringID("format"), "textDocument/formatting", params)
				require.NoError(t, err)
				require.NoError(t, s.HandleMessage(call))
				response := replier.waitForResponse(call.ID(), 5*time.Second)
				require.NotNil(t, response)
				require.NoError(t, response.Err())
				var edits []TextEdit
				require.NoError(t, json.Unmarshal(response.Result(), &edits))
				require.Len(t, edits, 1)
				s.ModifyFiles([]FileChange{{Path: tt.filename, Content: []byte(edits[0].NewText), Version: 1}})
				requireNoDiagnostics(t, s)
				if tt.wantResult != "" {
					info, err := s.getProj().TypeInfo()
					require.NoError(t, err)
					obj := info.Pkg.Scope().Lookup("result")
					require.NotNil(t, obj)
					assert.Equal(t, tt.wantResult, obj.Type().String())
				}
				file, err := s.getProj().ASTFile(tt.filename)
				require.NoError(t, err)
				var paramCounts []int
				ast.Inspect(file, func(node ast.Node) bool {
					if lambda, ok := node.(*ast.LambdaExpr); ok {
						paramCounts = append(paramCounts, len(lambda.Lhs))
					}
					return true
				})
				assert.Equal(t, []int{tt.wantParams}, paramCounts)
				edits, err = s.textDocumentFormatting(&params)
				require.NoError(t, err)
				assert.Empty(t, edits)
			})
		}
	})

	t.Run("IndependentLambdaShortenings", func(t *testing.T) {
		const filename = "main.xgo"
		const count = 8
		const declarations = `func keepOne(callback func(int)) int { return 1 }
func keepZero(callback func()) string { return "text" }
func keep = (keepZero; keepOne)
func dropOne(callback func(int)) int { return 1 }
func dropZero(callback func()) int { return 1 }
func drop = (dropZero; dropOne)
`
		source := declarations + strings.Repeat("echo keep(value => {})\n", count) +
			strings.Repeat("echo drop(value => {})\n", count)
		s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		proj := s.requestProject()
		_, err := proj.TypeInfo()
		require.NoError(t, err)

		original := proj.Importer
		checks := 0
		proj.Importer = testImporterFunc(func(path string) (*gotypes.Package, error) {
			// Each checked preview imports fmt for its builtins.
			if path == "fmt" {
				checks++
			}
			return original.Import(path)
		})
		content, err := formatLambda(proj, filename)
		require.NoError(t, err)
		assert.Equal(t, count, strings.Count(string(content), "keep(value =>"))
		assert.Equal(t, count, strings.Count(string(content), "drop(=>"))
		assert.Positive(t, checks)
		assert.LessOrEqual(t, checks, 4*count)
	})

	t.Run("CallbackTypes", func(t *testing.T) {
		for _, tt := range []struct {
			name, withValue, withoutValue, call string
		}{
			{
				name: "BlockParameter", withValue: "func(int)", withoutValue: "func(string)",
				call: "use unused => {}, value => { log value }",
			},
			{
				name: "ArrowParameter", withValue: "func(int) int", withoutValue: "func(string) int",
				call: "use unused => {}, value => log(value)",
			},
			{
				name: "Result", withValue: "func() *int", withoutValue: "func() *string",
				call: "use unused => {}, () => nil",
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				const filename = "main.xgo"
				source := `func logInt(value int) int { return value }
func logString(value string) int { return len(value) }
func log = (
	logInt
	logString
)
` + "func withValue(callback func(int), other " + tt.withValue + ") {}\n" +
					"func withoutValue(callback func(), other " + tt.withoutValue + ") {}\n" +
					"func use = (\n\twithoutValue\n\twithValue\n)\n" + `
func withParam(callback func(int)) {}
func withoutParam(callback func()) {}
func independent = (
	withoutParam
	withParam
)
` + tt.call + "\nindependent discard => {}\n"
				s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
				t.Cleanup(s.Close)
				requireNoDiagnostics(t, s)

				params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)}}
				edits, err := s.textDocumentFormatting(params)
				require.NoError(t, err)
				require.Len(t, edits, 1)
				formatted := edits[0].NewText
				assert.Contains(t, formatted, "unused =>")
				assert.NotContains(t, formatted, "discard =>")
				s.ModifyFiles([]FileChange{{Path: filename, Content: []byte(formatted), Version: 1}})
				requireNoDiagnostics(t, s)
				edits, err = s.textDocumentFormatting(params)
				require.NoError(t, err)
				assert.Empty(t, edits)
			})
		}
	})

	t.Run("MismatchedLambdaArity", func(t *testing.T) {
		const filename = "main.xgo"
		const source = `import f "example.com/framework"
func run() { f.handle(_ => { println "event" }) }
`
		s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		setImportTestFrameworkMethods(t, s, `var HandleCallback = func(callback func()) {}
const XGoo_Handle = "HandleCallback"
`)
		proj := s.requestProject()
		_, err := proj.TypeInfo()
		require.ErrorContains(t, err, "too many arguments in lambda expression")

		edits, err := s.textDocumentFormatting(&DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
		})
		require.NoError(t, err)
		require.Len(t, edits, 1)
		s.ModifyFiles([]FileChange{{Path: filename, Content: []byte(edits[0].NewText), Version: 1}})
		formatted, err := s.requestProject().ASTFile(filename)
		require.NoError(t, err)
		var parameters []string
		ast.Inspect(formatted, func(node ast.Node) bool {
			if lambda, ok := node.(*ast.LambdaExpr); ok {
				for _, param := range lambda.Lhs {
					parameters = append(parameters, param.Name)
				}
			}
			return true
		})
		assert.Equal(t, []string{"_"}, parameters)
	})

	t.Run("IncompleteProjectCallback", func(t *testing.T) {
		const filename = "main.xgo"
		s := newImportTestServer(t, map[string][]byte{
			filename:     []byte("import f \"example.com/framework\"\nf.use value=>{}\n"),
			"broken.xgo": []byte("var broken = missingValue\n"),
		})
		t.Cleanup(s.Close)
		setImportTestFrameworkMethods(t, s, `func Use__0[T any](callback func()) {}
func Use__1(callback func(int)) {}
`)
		_, before := s.getProj().TypeInfo()
		require.ErrorContains(t, before, "undefined: missingValue")

		params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)}}
		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Contains(t, edits[0].NewText, "value =>")

		s.ModifyFiles([]FileChange{{Path: filename, Content: []byte(edits[0].NewText), Version: 1}})
		_, err = s.getProj().TypeInfo()
		require.Error(t, err)
		assert.Equal(t, before.Error(), err.Error())
	})

	t.Run("CallbackBindings", func(t *testing.T) {
		for _, kind := range []struct {
			name         string
			filename     string
			call         string
			declarations string
		}{
			{
				name: "Function", filename: "main.xgo", call: "handle",
				declarations: `func handleEmpty(name string, callback func()) {}
func handleValue(name string, callback func(int)) {}
func handle = (
	handleEmpty
	handleValue
)
`,
			},
			{name: "ProjectMethod", filename: "main_fixture.gox", call: "onEvent"},
		} {
			t.Run(kind.name, func(t *testing.T) {
				for _, tt := range []struct {
					name       string
					body       string
					argument   string
					param      string
					repair     string
					wantParams int
				}{
					{name: "UnknownCallee", body: "missing(value)", repair: "func missing(value int) {}\n", wantParams: 1},
					{
						name: "UnknownReceiver", body: "missing.call(value)",
						repair:     "type Receiver struct{}\nfunc (Receiver) call(value int) {}\nvar missing Receiver\n",
						wantParams: 1,
					},
					{
						name: "UnknownSelectorBase", body: "echo missing(value).Value",
						repair:     "func missing(value int) Options { return Options{Value: value} }\n",
						wantParams: 1,
					},
					{name: "UnknownOperand", body: "echo missing + value", repair: "const missing = 1\n", wantParams: 1},
					{name: "NestedClosure", body: "func() { missing(value) }()", repair: "func missing(value int) {}\n", wantParams: 1},
					{name: "UnknownKwargValue", body: "configure value = missing + value", repair: "const missing = 1\n", wantParams: 1},
					{name: "MissingParameterDefinition", body: "echo \"unused\"", argument: "missing", repair: "const missing = \"event\"\n", wantParams: 1},
					{name: "UsedParameter", body: "echo value", wantParams: 1},
					{name: "UnusedParameter", body: "echo \"value\""},
					{name: "BlankParameter", body: "echo \"unused\"", param: "_"},
					{name: "ShadowedLocal", body: "func() { value := 1; echo value }()"},
					{name: "SelectorMember", body: "var record struct { value int }; echo record.value"},
					{name: "StructField", body: "_ = struct { value int }{value: 1}"},
					{name: "KwargName", body: "configure value = 1"},
					{name: "Label", body: "value:\nfor {\n\tbreak value\n}"},
				} {
					t.Run(tt.name, func(t *testing.T) {
						argument := tt.argument
						if argument == "" {
							argument = "\"event\""
						}
						param := tt.param
						if param == "" {
							param = "value"
						}
						const declarations = "type Options struct { Value int }\nfunc configure(opts Options?) {}\n"
						source := kind.declarations + kind.call + " " + argument + ", (" + param + ") => {\n" + tt.body + "\n}\n" +
							kind.call + " \"event\", value => { echo \"unused\" }\n"
						s := newImportTestServer(t, map[string][]byte{
							kind.filename:   []byte(source),
							"functions.xgo": []byte(declarations),
						})
						t.Cleanup(s.Close)
						_, err := s.getProj().TypeInfo()
						if tt.repair != "" {
							require.Error(t, err)
						} else {
							require.NoError(t, err)
						}
						params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(kind.filename)}}
						edits, err := s.textDocumentFormatting(params)
						require.NoError(t, err)
						require.Len(t, edits, 1)
						s.ModifyFiles([]FileChange{{Path: kind.filename, Content: []byte(edits[0].NewText), Version: 1}})
						file, err := s.getProj().ASTFile(kind.filename)
						require.NoError(t, err)
						var paramsCount []int
						ast.Inspect(file, func(node ast.Node) bool {
							if lambda, ok := node.(*ast.LambdaExpr); ok {
								paramsCount = append(paramsCount, len(lambda.Lhs))
							}
							return true
						})
						assert.Equal(t, []int{tt.wantParams, 0}, paramsCount)
						edits, err = s.textDocumentFormatting(params)
						require.NoError(t, err)
						assert.Empty(t, edits)

						// Defining the missing symbol must repair the formatted source too.
						s.ModifyFiles([]FileChange{{Path: "functions.xgo", Content: []byte(declarations + tt.repair), Version: 1}})
						requireNoDiagnostics(t, s)
					})
				}
			})
		}
	})

	t.Run("VariadicCallbacks", func(t *testing.T) {
		for _, tt := range []struct {
			name         string
			lambda       string
			wantParams   int
			invalid      bool
			declarations string
		}{
			{
				name: "VariadicOnly", lambda: "values => {}", invalid: true,
				declarations: "func handleMany(callback func(...int)) {}\nfunc handleShort(callback func()) {}\n",
			},
			{
				name: "FixedAndVariadic", lambda: "(first, rest) => { echo first }", wantParams: 1, invalid: true,
				declarations: "func handleMany(callback func(int, ...string)) {}\nfunc handleShort(callback func(int)) {}\n",
			},
			{
				name: "SliceAndVariadic", lambda: "(values, rest) => { echo values }", wantParams: 1, invalid: true,
				declarations: "func handleMany(callback func([]int, ...string)) {}\nfunc handleShort(callback func([]int)) {}\n",
			},
			{
				name: "SliceOverload", lambda: "values => {}", wantParams: 1,
				declarations: "func handleMany(callback func(...int)) {}\nfunc handleShort(callback func([]int)) {}\n",
			},
			{
				name: "UsedSliceOverload", lambda: "values => { echo values }", wantParams: 1,
				declarations: "func handleMany(callback func(...int)) {}\nfunc handleShort(callback func([]int)) {}\n",
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				source := tt.declarations + "func handle = (\nhandleMany\nhandleShort\n)\nhandle " + tt.lambda + "\n"
				s := newImportTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
				t.Cleanup(s.Close)
				_, err := s.getProj().TypeInfo()
				if tt.invalid {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"}}
				edits, err := s.textDocumentFormatting(params)
				require.NoError(t, err)
				require.Len(t, edits, 1)
				s.ModifyFiles([]FileChange{{Path: "main.xgo", Content: []byte(edits[0].NewText), Version: 1}})
				requireNoDiagnostics(t, s)
				file, err := s.getProj().ASTFile("main.xgo")
				require.NoError(t, err)
				var paramsCount []int
				ast.Inspect(file, func(node ast.Node) bool {
					if lambda, ok := node.(*ast.LambdaExpr); ok {
						paramsCount = append(paramsCount, len(lambda.Lhs))
					}
					return true
				})
				assert.Equal(t, []int{tt.wantParams}, paramsCount)
				edits, err = s.textDocumentFormatting(params)
				require.NoError(t, err)
				assert.Empty(t, edits)
			})
		}
	})

	t.Run("SourceKinds", func(t *testing.T) {
		for _, tt := range []struct {
			name      string
			filename  string
			source    string
			want      string
			newServer testServerFactory
		}{
			{
				name: "XGo", filename: "main.xgo",
				source: `var first=1
var second=2
type Count int
echo first,second
`,
				want: `var first = 1
var second = 2

type Count int

echo first, second
`,
				newServer: newTestServer,
			},
			{
				name: "LegacyXGo", filename: "main.gop",
				source: `var first=1
var second=2
type Count int
echo first,second
`,
				want: `var first = 1
var second = 2

type Count int

echo first, second
`,
				newServer: newTestServer,
			},
			{
				name: "StandaloneClass", filename: "Record.gox",
				source: `var count Count
type Count int
`,
				want: `type Count int

var (
	count Count
)
`,
				newServer: newTestServer,
			},
			{
				name: "ProjectClass", filename: "main_fixture.gox",
				source: `var count Count
type Count int
`,
				want: `type Count int

var (
	count Count
)
`,
				newServer: newFrameworkTestServer,
			},
			{
				name: "WorkClass", filename: "Worker_fixture.gox",
				source: `var count Count
type Count int
`,
				want: `type Count int

var (
	count Count
)
`,
				newServer: newFrameworkTestServer,
			},
			{
				name: "RegisteredProjectExtension", filename: "First.first",
				source: `var count Count
type Count int
`,
				want: `type Count int

var (
	count Count
)
`,
				newServer: newMultiFrameworkTestServer,
			},
			{
				name: "RegisteredWorkExtension", filename: "Worker.firstwork",
				source: `var count Count
type Count int
`,
				want: `type Count int

var (
	count Count
)
`,
				newServer: newMultiFrameworkTestServer,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				s := tt.newServer(t, map[string][]byte{tt.filename: []byte(tt.source)})
				params := &DocumentFormattingParams{
					TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(tt.filename)},
				}
				edits, err := s.textDocumentFormatting(params)
				require.NoError(t, err)
				require.Len(t, edits, 1)
				assert.Equal(t, tt.want, edits[0].NewText)

				s.ModifyFiles([]FileChange{{Path: tt.filename, Content: []byte(edits[0].NewText), Version: 1}})
				edits, err = s.textDocumentFormatting(params)
				require.NoError(t, err)
				assert.Empty(t, edits)
			})
		}
	})

	t.Run("ClassFrameworkRegistration", func(t *testing.T) {
		s := newFrameworkTestServer(t, map[string][]byte{"main.unit": []byte(`var count Count
type Count int
`)})
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main.unit"},
		}
		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		assert.Nil(t, edits)

		mod := testframework.NewModule(t)
		framework, ok := mod.LookupClass("_fixture.gox")
		require.True(t, ok)
		framework.Ext = ".unit"
		framework.FullExt = "main.unit"
		framework.Works[0].Ext = ".unit"
		s.getProj().SetModule(newTestModule(t, mod.Module))
		edits, err = s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `type Count int

var (
	count Count
)
`, edits[0].NewText)
	})

	t.Run("AutoLambda", func(t *testing.T) {
		mod := testframework.NewModule(t)
		framework, ok := mod.LookupClass("_fixture.gox")
		require.True(t, ok)
		framework.AutoLambdas = map[string]int{"onStart": 0}
		s := newFrameworkTestServerWithModule(t, map[string][]byte{
			"main_fixture.gox": []byte(`onStart {echo "ready"}
onEvent "value", (value)=>{echo "value"}
`),
		}, mod)
		_, err := s.workspaceRootFS.TypeInfo()
		require.NoError(t, err)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}
		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `onStart {
	echo "ready"
}
onEvent "value", () => {
	echo "value"
}
`, edits[0].NewText)

		s.ModifyFiles([]FileChange{{Path: "main_fixture.gox", Content: []byte(edits[0].NewText), Version: 1}})
		edits, err = s.textDocumentFormatting(params)
		require.NoError(t, err)
		assert.Empty(t, edits)
	})

	t.Run("FileUpdates", func(t *testing.T) {
		s := newFrameworkTestServer(t, map[string][]byte{
			"main_fixture.gox": []byte(`onStart => {
	echo "old"
}
`),
			"Worker_fixture.gox": nil,
		})
		_, err := s.workspaceRootFS.TypeInfo()
		require.NoError(t, err)

		s.ModifyFiles([]FileChange{
			{Path: "main_fixture.gox", Content: []byte("var limit int = 2\n"), Version: 1},
			{Path: "Worker_fixture.gox", Content: []byte(`onEvent "value", (value)=>{echo limit}
onValue (value)=>{echo "ready"}
`), Version: 1},
		})
		_, err = s.workspaceRootFS.TypeInfo()
		require.NoError(t, err)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///Worker_fixture.gox"},
		}
		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `onEvent "value", () => {
	echo limit
}
onValue (value) => {
	echo "ready"
}
`, edits[0].NewText)
	})

	t.Run("FileSetIsolation", func(t *testing.T) {
		for _, tt := range []struct {
			name   string
			source string
			want   string
		}{
			{
				name: "NoChangesNeeded",
				source: `onStart => {
	echo "ready"
}
`,
				want: `onStart => {
	echo "ready"
}
`,
			},
			{
				name: "WithChanges",
				source: `var count int
onEvent "value", (value)=>{echo count}
`,
				want: `var (
	count int
)

onEvent "value", () => {
	echo count
}
`,
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				s := newFrameworkTestServer(t, map[string][]byte{
					"main_fixture.gox":   []byte(tt.source),
					"Worker_fixture.gox": []byte("var count int\n"),
				})
				proj := s.workspaceRootFS
				// Populate the importer before measuring the project's file set.
				_, err := proj.TypeInfo()
				require.NoError(t, err)
				countFiles := func() int {
					count := 0
					proj.Fset.Iterate(func(*token.File) bool {
						count++
						return true
					})
					return count
				}
				wantCount := countFiles()
				wantBase := proj.Fset.Base()
				params := &DocumentFormattingParams{
					TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
				}

				for range 3 {
					edits, err := s.textDocumentFormatting(params)
					require.NoError(t, err)
					if tt.want == tt.source {
						assert.Empty(t, edits)
					} else {
						require.Len(t, edits, 1)
						assert.Equal(t, tt.want, edits[0].NewText)
					}
					assert.Equal(t, wantCount, countFiles())
					assert.Equal(t, wantBase, proj.Fset.Base())
				}
			})
		}
	})

	t.Run("OtherFileASTIsolation", func(t *testing.T) {
		s := newFrameworkTestServer(t, map[string][]byte{
			"main_fixture.gox": []byte(`onEvent "value", (value) => {
	echo "ready"
}
`),
			"Worker_fixture.gox": []byte("var count int\n"),
		})
		proj := s.workspaceRootFS
		workerAST, err := proj.ASTFile("Worker_fixture.gox")
		require.NoError(t, err)
		declCount := len(workerAST.Decls)
		edits, err := s.textDocumentFormatting(&DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		})
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `onEvent "value", () => {
	echo "ready"
}
`, edits[0].NewText)
		assert.Len(t, workerAST.Decls, declCount)
		cachedAST, err := proj.ASTFile("Worker_fixture.gox")
		require.NoError(t, err)
		assert.Same(t, workerAST, cachedAST)
	})

	t.Run("PlainXGoLambda", func(t *testing.T) {
		s := newFrameworkTestServer(t, map[string][]byte{
			"main.xgo": []byte(`import "example.com/framework"
var app framework.App
app.onEvent "value", (value)=>{echo "ready"}
`),
		})
		_, err := s.workspaceRootFS.TypeInfo()
		require.NoError(t, err)
		edits, err := s.textDocumentFormatting(&DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"},
		})
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `import "example.com/framework"

var app framework.App

app.onEvent "value", () => {
	echo "ready"
}
`, edits[0].NewText)
	})

	t.Run("LineEndingsAndUTF16", func(t *testing.T) {
		for _, tt := range []struct {
			name   string
			source string
			want   string
			end    Position
		}{
			{
				name: "UTF16LastLine", source: "echo   \"\U0001f680\"", want: "echo \"\U0001f680\"\n",
				end: Position{Line: 0, Character: 11},
			},
			{
				name: "CRLFOnly", source: "echo \"ready\"\r\n", want: "echo \"ready\"\n",
				end: Position{Line: 1, Character: 0},
			},
			{
				name: "CRLFWithUTF16LastLine", source: "echo \"ready\"\r\necho   \"\U0001f680\"", want: "echo \"ready\"\necho \"\U0001f680\"\n",
				end: Position{Line: 1, Character: 11},
			},
			{
				name: "CROnly", source: "echo \"ready\";\r", want: "echo \"ready\"\n",
				end: Position{Line: 1},
			},
			{
				name: "CRWithUTF16LastLine", source: "echo \"ready\";\recho   \"\U0001f680\"", want: "echo \"ready\"\necho \"\U0001f680\"\n",
				end: Position{Line: 1, Character: 11},
			},
			{
				name: "Mixed", source: "echo \"ready\";\r\necho \"\U0001f680\";\recho \"done\";\n", want: "echo \"ready\"\necho \"\U0001f680\"\necho \"done\"\n",
				end: Position{Line: 3},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				s := newTestServer(t, map[string][]byte{"main.xgo": []byte(tt.source)})
				edits, err := s.textDocumentFormatting(&DocumentFormattingParams{
					TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"},
				})
				require.NoError(t, err)
				assert.Equal(t, []TextEdit{{Range: Range{End: tt.end}, NewText: tt.want}}, edits)
			})
		}
	})

	t.Run("InvalidSyntax", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte("func {\n")})
		edits, err := s.textDocumentFormatting(&DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main.xgo"},
		})
		assert.ErrorContains(t, err, "failed to format source file")
		assert.Nil(t, edits)
	})

	t.Run("Normal", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`
// A classfile project.

var (
  title string
  count int
)
type Score int
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, TextEdit{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: 8, Character: 0},
			},
			NewText: `// A classfile project.

type Score int

var (
	title string
	count int
)
`,
		}, edits[0])
	})

	t.Run("EnumAndFuncDecorator", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`import "time"

@retry(time.Second)
func run() {
}

type Color const (
	Red = iota
)

func retry(delay time.Duration, fn func()) {
	fn()
}
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `import "time"

type Color const (
	Red = iota
)

@retry(time.Second)
func run() {
}

func retry(delay time.Duration, fn func()) {
	fn()
}
`, edits[0].NewText)
	})

	t.Run("StaticValues", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`const .kind, Rect.name = "shape", "rect"

var (
.count int=1
Rect.total, .extra int=2,3
width int
)

type Rect int
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `type Rect int

const .kind, Rect.name = "shape", "rect"

var (
	.count             int = 1
	Rect.total, .extra int = 2, 3
	width              int
)
`, edits[0].NewText)
	})

	t.Run("UnsupportedFile", func(t *testing.T) {
		m := map[string][]byte{
			"notes.txt": []byte(`echo "Hello, XGo!"`),
		}
		s := newTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///notes.txt"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Nil(t, edits)
	})

	t.Run("FileNotFound", func(t *testing.T) {
		s := newFrameworkTestServer(t, nil)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///notexist_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.ErrorIs(t, err, fs.ErrNotExist)
		require.Nil(t, edits)
	})

	t.Run("NoChangesNeeded", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`onStart => {
	echo "ready"
}
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Nil(t, edits)
	})

	t.Run("AcceptableFormatError", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.

var title string
!InvalidSyntax
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, TextEdit{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: 4, Character: 0},
			},
			NewText: `// A classfile project.

var (
	title string
)

!InvalidSyntax
`,
		}, edits[0])
	})

	t.Run("ClassFieldsDeclarationWithComments", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.

// Class fields.
var (
    // The title.
    title string // The project title.

    count int // The first counter.
    // The second counter.
    count2 int
    // The third counter.
    count3 int
    count4 int // The fourth counter.
    // The fifth counter.
    count5 int

    count6 int // The sixth counter.
)
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `// A classfile project.

// Class fields.
var (
	// The title.
	title string // The project title.

	count int // The first counter.
	// The second counter.
	count2 int
	// The third counter.
	count3 int
	count4 int // The fourth counter.
	// The fifth counter.
	count5 int

	count6 int // The sixth counter.
)
`, edits[0].NewText)
	})

	t.Run("ClassFieldsDeclarationWithClosingComment", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`var (
    score int
) // Class fields.
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `var (
	score int
) // Class fields.
`, edits[0].NewText)
	})

	t.Run("ClassFieldsDeclarationWithoutDoc", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.

	var (
		// The title.
		title string // The project title.
		count int
	)
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `// A classfile project.

var (
	// The title.
	title string // The project title.
	count int
)
`, edits[0].NewText)
	})

	t.Run("EmbeddedClassField", func(t *testing.T) {
		m := map[string][]byte{
			"Worker_fixture.gox": {},
			"main_fixture.gox": []byte(`// A classfile project.

var (
	Worker
)
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Nil(t, edits)
	})

	t.Run("WithImportStmt", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.
import "math"

onStart => {
	println math.floor(2.5)
}
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Nil(t, edits)
	})

	t.Run("WithUnusedLambdaParams", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.
onEvent "value", (value) => {
	println "value"
}

onEvent "value", (value) => {
	println value
}
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		proj := s.workspaceRootFS
		astFile, err := proj.ASTFile("main_fixture.gox")
		require.NoError(t, err)
		typeInfo, err := proj.TypeInfo()
		require.NoError(t, err)
		var before bytes.Buffer
		require.NoError(t, format.Node(&before, proj.Fset, astFile))
		require.Equal(t, string(m["main_fixture.gox"]), before.String())

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, TextEdit{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: 8, Character: 0},
			},
			NewText: `// A classfile project.
onEvent "value", () => {
	println "value"
}

onEvent "value", (value) => {
	println value
}
`,
		}, edits[0])

		// Formatting must not change the cached AST or the pending document.
		var after bytes.Buffer
		require.NoError(t, format.Node(&after, proj.Fset, astFile))
		assert.Equal(t, before.String(), after.String())
		cachedAST, err := proj.ASTFile("main_fixture.gox")
		require.NoError(t, err)
		assert.Same(t, astFile, cachedAST)
		cachedTypeInfo, err := proj.TypeInfo()
		require.NoError(t, err)
		assert.Same(t, typeInfo, cachedTypeInfo)
		file, ok := proj.File("main_fixture.gox")
		require.True(t, ok)
		assert.Equal(t, m["main_fixture.gox"], file.Content)

		repeatedEdits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		assert.Equal(t, edits, repeatedEdits)

		s.ModifyFiles([]FileChange{{Path: "main_fixture.gox", Content: []byte(edits[0].NewText), Version: 1}})
		edits, err = s.textDocumentFormatting(params)
		require.NoError(t, err)
		assert.Empty(t, edits)
	})

	t.Run("WithUnusedLambdaParamsInKwarg", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`type Worker struct{}

type Options0 struct {
	Handler func()
}

type Options1 struct {
	Handler func(int)
}

var worker Worker

func (w *Worker) handle0(opts Options0?) {}
func (w *Worker) handle1(opts Options1?) {}

func (Worker).handle = (
	(Worker).handle0
	(Worker).handle1
)

onStart => {
	worker.handle handler = (n) => {
		echo "hi"
	}
	worker.handle handler = (n) => {
		echo n
	}
}
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, TextEdit{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: 28, Character: 0},
			},
			NewText: `type Worker struct{}

type Options0 struct {
	Handler func()
}

type Options1 struct {
	Handler func(int)
}

var (
	worker Worker
)

func (w *Worker) handle0(opts Options0?) {}

func (w *Worker) handle1(opts Options1?) {}

func (Worker).handle = (
	(Worker).handle0
	(Worker).handle1
)

onStart => {
	worker.handle handler = () => {
		echo "hi"
	}
	worker.handle handler = (n) => {
		echo n
	}
}
`,
		}, edits[0])
	})

	t.Run("EmptyFile", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(``),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Nil(t, edits)
	})

	t.Run("WhitespaceOnlyFile", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(` `),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, TextEdit{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: 0, Character: 1},
			},
			NewText: ``,
		}, edits[0])
	})

	t.Run("WithFloatingComments", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`import "fmt"

// floating comment1

// comment for var a
var a int

// floating comment2

// comment for func test
func test() {
	// comment inside func test
}

// floating comment3

// comment for const b
const b = "123"

// floating comment4


// floating comment5
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, TextEdit{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: 23, Character: 0},
			},
			NewText: `import "fmt"

// floating comment1

// floating comment2

// floating comment3

// comment for const b
const b = "123"

var (
	// comment for var a
	a int
)

// comment for func test
func test() {
	// comment inside func test
}

// floating comment4

// floating comment5
`,
		}, edits[0])
	})

	t.Run("WithTrailingComments", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`import "fmt" // trailing comment for import "fmt"

const foo = "bar" // trailing comment for const foo

var a int // trailing comment for var a

func test() {} // trailing comment for func test
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, TextEdit{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: 7, Character: 0},
			},
			NewText: `import "fmt" // trailing comment for import "fmt"

const foo = "bar" // trailing comment for const foo

var (
	a int // trailing comment for var a
)

func test() {} // trailing comment for func test
`,
		}, edits[0])
	})

	t.Run("WithMethods", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.

type Foo struct{}

var (
	flag    bool
)

func (Foo) Bar() {}

func Bar() {}
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, TextEdit{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   Position{Line: 11, Character: 0},
			},
			NewText: `// A classfile project.

type Foo struct{}

var (
	flag bool
)

func (Foo) Bar() {}

func Bar() {}
`,
		}, edits[0])
	})

	t.Run("ClassFieldsBeforeExplicitReceiverMethods", func(t *testing.T) {
		const filename = "main_fixture.gox"
		const source = "type Marker int\nvar score int\nfunc (Marker) Run() {}\n"
		s := newFrameworkTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		requireNoDiagnostics(t, s)
		params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"}}
		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, "type Marker int\n\nvar (\n\tscore int\n)\n\nfunc (Marker) Run() {}\n", edits[0].NewText)
		s.ModifyFiles([]FileChange{{Path: filename, Content: []byte(edits[0].NewText), Version: 1}})
		requireNoDiagnostics(t, s)
		edits, err = s.textDocumentFormatting(params)
		require.NoError(t, err)
		assert.Empty(t, edits)
	})

	t.Run("SingleClassFieldTags", func(t *testing.T) {
		for _, tt := range []struct {
			name      string
			source    string
			want      string
			wantValue string
		}{
			{name: "Quoted", source: "var score int \"score\"\n", want: "\"score\""},
			{name: "Raw", source: "var score int `json:\"score\"`\n", want: "`json:\"score\"`"},
			{name: "Multiline", source: "var score int `first\nsecond` // Closing.\n", want: "`first\nsecond`"},
			{name: "CRLF", source: "var score int `first\r\nsecond` // Closing.\r\n", want: "`first\nsecond`"},
			{name: "Initialized", source: "var score int = 1 \"score\"\n", want: "\"score\"", wantValue: "1"},
			{name: "GroupedInitialized", source: "var (\n score int = 1 \"score\"\n)\n", want: "\"score\"", wantValue: "1"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				const filename = "main_fixture.gox"
				s := newFrameworkTestServer(t, map[string][]byte{filename: []byte(tt.source)})
				t.Cleanup(s.Close)
				params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"}}
				edits, err := s.textDocumentFormatting(params)
				require.NoError(t, err)
				require.Len(t, edits, 1)
				if strings.Contains(tt.source, "// Closing.") {
					assert.Equal(t, 1, strings.Count(edits[0].NewText, "// Closing."))
				}
				s.ModifyFiles([]FileChange{{Path: filename, Content: []byte(edits[0].NewText), Version: 1}})
				requireNoDiagnostics(t, s)
				file, err := s.getProj().ASTFile(filename)
				require.NoError(t, err)
				require.NotNil(t, file.ClassFields)
				require.Len(t, file.ClassFields.Specs, 1)
				spec := requireValueAs[*ast.ValueSpec](t, file.ClassFields.Specs[0])
				require.NotNil(t, spec.Tag)
				assert.Equal(t, tt.want, spec.Tag.Value)
				if tt.wantValue != "" {
					require.Len(t, spec.Values, 1)
					initializer := requireValueAs[*ast.BasicLit](t, spec.Values[0])
					assert.Equal(t, tt.wantValue, initializer.Value)
				}
				edits, err = s.textDocumentFormatting(params)
				require.NoError(t, err)
				assert.Empty(t, edits)
			})
		}
	})

	t.Run("ClassFieldTagsWithInitializers", func(t *testing.T) {
		const filename = "main_fixture.gox"
		const source = "var (\n score int = 1 \"score\"\n speed int = 2 `json:\"speed\"`\n)\n"
		s := newFrameworkTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		params := &DocumentFormattingParams{TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"}}
		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Contains(t, edits[0].NewText, "score int = 1 \"score\"")
		assert.Contains(t, edits[0].NewText, "speed int = 2 `json:\"speed\"`")
		s.ModifyFiles([]FileChange{{Path: filename, Content: []byte(edits[0].NewText), Version: 1}})
		requireNoDiagnostics(t, s)
		edits, err = s.textDocumentFormatting(params)
		require.NoError(t, err)
		assert.Empty(t, edits)
	})

	t.Run("ClassFieldsDeclarationWithAndWithoutInit", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.

var (
	dir int
	values []int

	moveStep int = 20
)

`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `// A classfile project.

var (
	dir    int
	values []int

	moveStep int = 20
)
`, edits[0].NewText)
	})

	t.Run("EmptyClassFieldsDeclaration", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte("var ( )\n"),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, "var ()\n", edits[0].NewText)
	})

	t.Run("DuplicateClassFieldsDeclaration", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.

var (
	score int
)

var (
	playerName string = "Player1"
)

`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		assert.ErrorContains(t, err, "multiple top-level var declarations in classfile")
		assert.Nil(t, edits)
	})

	t.Run("ClassFieldsDeclarationWithMixedComments", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.

var (
	// Score for the player
	playerScore int
	// Lives remaining
	livesRemaining int

	// Variables with initialization
	// Game speed setting
	speed int = 10
	// Player name
	name string = "DefaultPlayer"
)

`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Len(t, edits, 1)
		assert.Equal(t, `// A classfile project.

var (
	// Score for the player
	playerScore int
	// Lives remaining
	livesRemaining int

	// Variables with initialization
	// Game speed setting
	speed int = 10
	// Player name
	name string = "DefaultPlayer"
)
`, edits[0].NewText)
	})

	t.Run("DuplicateClassFieldsDeclarationWithoutParens", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.

var x int
var y int = 10
var z string
var name string = "Player"

`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		assert.ErrorContains(t, err, "multiple top-level var declarations in classfile")
		assert.Nil(t, edits)
	})

	t.Run("WithShadowEntryComments", func(t *testing.T) {
		m := map[string][]byte{
			"main_fixture.gox": []byte(`// A classfile project.
var (
	count int
)

// onStart comment
onStart => {
	count++
	echo count
}
`),
		}
		s := newFrameworkTestServer(t, m)
		params := &DocumentFormattingParams{
			TextDocument: TextDocumentIdentifier{URI: "file:///main_fixture.gox"},
		}

		edits, err := s.textDocumentFormatting(params)
		require.NoError(t, err)
		require.Empty(t, edits)
	})
}

func TestFormatClassDecls(t *testing.T) {
	t.Run("DeclarationsBeforeSyntaxError", func(t *testing.T) {
		const filename = "main_fixture.gox"
		const source = `func update() {}

const Limit=1

@track
var broken int

// A trailing declaration after the parse error.
func trailing() {}
`
		s := newFrameworkTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		proj := s.getProj()
		file, err := proj.ASTFile(filename)
		require.Error(t, err)
		require.NotNil(t, file)
		require.NotEmpty(t, file.Decls)
		trailing := requireValueAs[*ast.FuncDecl](t, file.Decls[len(file.Decls)-1])
		require.Equal(t, "trailing", trailing.Name.Name)

		formatted, err := formatClassDecls(proj, filename)
		require.NoError(t, err)
		assert.Equal(t, `const Limit = 1

func update() {}
`, string(formatted))
	})

	t.Run("LineDirectives", func(t *testing.T) {
		s := newFrameworkTestServer(t, map[string][]byte{
			"main_fixture.gox": []byte(`func run() {
// Inside.
_ = 1
//line virtual.xgo:1
}
`),
		})
		formatted, err := formatClassDecls(s.getProj(), "main_fixture.gox")
		require.NoError(t, err)
		assert.Equal(t, `func run() {
	// Inside.
	_ = 1
//line virtual.xgo:1
}
`, string(formatted))
	})
}

func testCallOverload(fun *gotypes.Func) callOverload {
	sig := fun.Signature()
	return callOverload{object: fun, signature: sig, params: sig.Params()}
}

func TestCallOverloadExpectedArgumentType(t *testing.T) {
	pkg := gotypes.NewPackage("main", "main")
	handlerType := gotypes.NewSignatureType(nil, nil, nil, nil, nil, false)
	handlerField := gotypes.NewField(token.NoPos, pkg, "Handler", handlerType, false)
	optionsType := gotypes.NewNamed(
		gotypes.NewTypeName(token.NoPos, pkg, "Options", nil),
		gotypes.NewStruct([]*gotypes.Var{handlerField}, nil),
		nil,
	)
	overload := gotypes.NewFunc(token.NoPos, pkg, "handle", gotypes.NewSignatureType(
		nil,
		nil,
		nil,
		gotypes.NewTuple(
			gotypes.NewParam(token.NoPos, pkg, "name", gotypes.Typ[gotypes.String]),
			gotypes.NewParam(token.NoPos, pkg, "opts", optionsType),
		),
		nil,
		false,
	))
	kwarg := &ast.KwargExpr{
		Name:  &ast.Ident{Name: "handler"},
		Value: &ast.Ident{Name: "callback"},
	}

	t.Run("Keyword", func(t *testing.T) {
		callExpr := &ast.CallExpr{
			Args:   []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: `"first"`}},
			Kwargs: []*ast.KwargExpr{kwarg},
		}

		_, got, matches := testCallOverload(overload).matchArgs(new(types.Info), callExpr, kwarg.Value)
		require.True(t, matches)
		assert.True(t, gotypes.Identical(handlerType, got))
	})

	t.Run("PositionalAfterVariadicKwargParam", func(t *testing.T) {
		variadicOverload := gotypes.NewFunc(token.NoPos, pkg, "handle", gotypes.NewSignatureType(
			nil,
			nil,
			nil,
			gotypes.NewTuple(
				gotypes.NewParam(token.NoPos, pkg, "opts", optionsType),
				gotypes.NewParam(token.NoPos, pkg, "values", gotypes.NewSlice(gotypes.Typ[gotypes.Int])),
			),
			nil,
			true,
		))
		callExpr := &ast.CallExpr{
			Args:   []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: "1"}},
			Kwargs: []*ast.KwargExpr{kwarg},
		}

		_, got, matches := testCallOverload(variadicOverload).matchArgs(new(types.Info), callExpr, callExpr.Args[0])
		require.True(t, matches)
		assert.True(t, gotypes.Identical(gotypes.Typ[gotypes.Int], got))
	})
}

func TestCallOverloadMatches(t *testing.T) {
	t.Run("LambdaArity", func(t *testing.T) {
		pkg := gotypes.NewPackage("main", "main")
		handlerType := gotypes.NewSignatureType(nil, nil, nil, nil, nil, false)
		overload := gotypes.NewFunc(token.NoPos, pkg, "handle", gotypes.NewSignatureType(
			nil,
			nil,
			nil,
			gotypes.NewTuple(
				gotypes.NewParam(token.NoPos, pkg, "handler", handlerType),
				gotypes.NewParam(token.NoPos, pkg, "values", gotypes.NewSlice(gotypes.Typ[gotypes.Int])),
			),
			nil,
			true,
		))
		callExpr := &ast.CallExpr{
			Args: []ast.Expr{&ast.LambdaExpr{}},
		}

		_, _, matches := testCallOverload(overload).matchArgs(nil, callExpr, nil)
		assert.True(t, matches)
	})

	t.Run("SkippedUnknownKwarg", func(t *testing.T) {
		pkg := gotypes.NewPackage("main", "main")
		countField := gotypes.NewField(token.NoPos, pkg, "Count", gotypes.Typ[gotypes.Int], false)
		optionsType := gotypes.NewNamed(
			gotypes.NewTypeName(token.NoPos, pkg, "Options", nil),
			gotypes.NewStruct([]*gotypes.Var{countField}, nil),
			nil,
		)
		overload := gotypes.NewFunc(token.NoPos, pkg, "handle", gotypes.NewSignatureType(
			nil,
			nil,
			nil,
			gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "opts", optionsType)),
			nil,
			false,
		))
		callExpr := &ast.CallExpr{
			Kwargs: []*ast.KwargExpr{{
				Name:  &ast.Ident{Name: "unknown"},
				Value: &ast.Ident{Name: "value"},
			}},
		}

		_, _, matches := testCallOverload(overload).matchArgs(nil, callExpr, callExpr.Kwargs[0].Value)
		assert.True(t, matches)
		_, _, matches = testCallOverload(overload).matchArgs(nil, callExpr, nil)
		assert.False(t, matches)
	})
}

func TestCallExprArgType(t *testing.T) {
	t.Run("Variadic", func(t *testing.T) {
		pkg := gotypes.NewPackage("main", "main")
		handlerType := gotypes.NewSignatureType(nil, nil, nil, nil, nil, false)
		sig := gotypes.NewSignatureType(
			nil,
			nil,
			nil,
			gotypes.NewTuple(
				gotypes.NewParam(token.NoPos, pkg, "name", gotypes.Typ[gotypes.String]),
				gotypes.NewParam(token.NoPos, pkg, "handlers", gotypes.NewSlice(handlerType)),
			),
			nil,
			true,
		)
		params := sig.Params()

		assert.Equal(t, gotypes.Typ[gotypes.String], callExprArgType(sig, params, 0))
		assert.True(t, gotypes.Identical(handlerType, callExprArgType(sig, params, 1)))
		assert.True(t, gotypes.Identical(handlerType, callExprArgType(sig, params, 2)))
		assert.Nil(t, callExprArgType(sig, params, -1))
	})

	t.Run("Autoclosure", func(t *testing.T) {
		pkg := gotypes.NewPackage("main", "main")
		autoclosureType := gotypes.NewSignatureType(
			nil,
			nil,
			nil,
			nil,
			gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "", gotypes.Typ[gotypes.Bool])),
			false,
		)
		sig := gotypes.NewSignatureType(
			nil,
			nil,
			nil,
			gotypes.NewTuple(gotypes.NewParam(
				token.NoPos,
				pkg,
				"__xgo_autoclosure_condition",
				autoclosureType,
			)),
			nil,
			false,
		)

		assert.Equal(t, gotypes.Typ[gotypes.Bool], callExprArgType(sig, sig.Params(), 0))
	})
}
