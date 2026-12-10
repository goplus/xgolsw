package server

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerNestedCallMemberCompletion(t *testing.T) {
	const declarations = `type Options struct{}
func (Options) Count() int { return 2 }
func (Options) Label() string { return "text" }
func (Options) Flag() bool { return true }
func (Options) Pair() (int, string) { return 2, "text" }
func (Options) Counts() (int, int) { return 2, 3 }
var options Options
`
	const fraction = "func (Options) Fraction() float64 { return 1.5 }\n"
	const sliceOverloads = `func numbers(prefix []int, value int) {}
func text(prefix []string, value string) {}
func use = (numbers; text)
`
	const distinctTupleOverloads = `type PairValue (first string, second int)
func packed(value PairValue) {}
func expanded(first int, second bool) {}
func use = (packed; expanded)
`
	for _, tt := range []struct {
		name, declarations, call string
		want                     []string
	}{
		{name: "SingleArgument", declarations: "func use(int) {}\n", call: "use(options.|count())", want: []string{"Count"}},
		{name: "StringArgument", declarations: "func use(string) {}\n", call: "use(options.|label())", want: []string{"Label"}},
		{name: "LaterArgument", declarations: "func use(string, int) {}\n", call: "use(\"text\", options.co|unt())", want: []string{"Count"}},
		{name: "ParenthesizedArgument", declarations: "func use(int) {}\n", call: "use((options.|count()))", want: []string{"Count"}},
		{name: "ArgumentLeftOperand", declarations: fraction + "func use(int) {}\n", call: "use(options.|count() + 1)", want: []string{"Count"}},
		{name: "ArgumentRightOperand", declarations: fraction + "func use(int) {}\n", call: "use(1 + options.|count())", want: []string{"Count"}},
		{name: "KeywordArgument", declarations: "type Config struct { Count int }\nfunc use(Config) {}\n", call: "use(count = options.|count())", want: []string{"Count"}},
		{name: "Conversion", call: "_ = string(options.|label())", want: []string{"Count", "Counts", "Flag", "Label", "Pair"}},
		{name: "StandaloneGoCall", call: "go options.|count()", want: []string{"Count", "Counts", "Flag", "Label", "Pair"}},
		{name: "MultipleResults", declarations: "func use(int, string) {}\n", call: "use(options.|pair())", want: []string{"Pair"}},
		{
			name: "RepeatedAndLongerResultLists",
			declarations: `func (Options) MoreCounts() (int, int) { return 2, 3 }
func (Options) ThreeCounts() (int, int, int) { return 2, 3, 4 }
func (Options) MixedCounts() (int, int, string) { return 2, 3, "" }
func use(values ...int) {}
`,
			call: "use(options.|counts())",
			want: []string{"Count", "Counts", "MoreCounts", "ThreeCounts"},
		},
		{name: "VariadicResults", declarations: "func use(values ...int) {}\n", call: "use(options.|counts())", want: []string{"Count", "Counts"}},
		{
			name:         "VariadicSlice",
			declarations: "func use(values ...int) {}\nfunc (Options) Values() []int { return nil }\n",
			call:         "use(options.|values()...)",
			want:         []string{"Values"},
		},
		{
			name: "Overloads",
			declarations: `func numbers(value int) {}
func text(value string) {}
func use = (numbers; text)
`,
			call: "use(options.|count())",
			want: []string{"Count", "Label"},
		},
		{
			name: "OverloadedLaterArgument",
			declarations: `func numbers(prefix string, value int) {}
func text(prefix string, value string) {}
func flags(prefix int, value bool) {}
func use = (numbers; text; flags)
`,
			call: "use(\"text\", options.|count())",
			want: []string{"Count", "Label"},
		},
		{
			name: "OverloadedResultCounts",
			declarations: `func one(value int) {}
func two(value int, label string) {}
func use = (one; two)
`,
			call: "use(options.|pair())",
			want: []string{"Count", "Pair"},
		},
		{
			name: "PackedTupleArgument",
			declarations: `type PairValue (first string, second int)
func use(value PairValue) {}
`,
			call: "use((\"text\", options.|count()))",
			want: []string{"Count"},
		},
		{
			name: "PackedAndExpandedTupleOverloads",
			declarations: `type PairValue (first int, second int)
func packed(value PairValue) {}
func expanded(first int, second string) {}
func use = (packed; expanded)
`,
			call: "use((1, options.|count()))",
			want: []string{"Count", "Label"},
		},
		{name: "IncompatiblePackedTupleSibling", declarations: distinctTupleOverloads, call: "use((1, options.|flag()))", want: []string{"Flag"}},
		{name: "IncompatibleExpandedTupleSibling", declarations: distinctTupleOverloads, call: "use((\"text\", options.|count()))", want: []string{"Count"}},
		{name: "EmptySliceOverload", declarations: sliceOverloads, call: "use([], options.|count())", want: []string{"Count", "Label"}},
		{name: "IncompatibleSliceElement", declarations: sliceOverloads, call: "use([1], options.|count())", want: []string{"Count"}},
		{name: "ExplicitSliceType", declarations: sliceOverloads, call: "use([]int{}, options.|count())", want: []string{"Count"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, declarations+tt.declarations+tt.call+"\n")
			s := newTestServer(t, map[string][]byte{filename: []byte(source)})
			t.Cleanup(s.Close)
			requireNoDiagnostics(t, s)

			items := completionItemsAt(t, s, filename, pos)
			assert.ElementsMatch(t, tt.want, completionItemLabels(items))
		})
	}

	completeImported := func(t *testing.T, source, wantError string) []string {
		t.Helper()
		source, pos := typeDisplayTestSource(t, source)
		s := newNotRecommendedImportServer(t, source)
		t.Cleanup(s.Close)
		if wantError == "" {
			requireNoDiagnostics(t, s)
		} else {
			_, err := s.requestProject().TypeInfo()
			require.ErrorContains(t, err, wantError)
		}
		return completionItemLabels(completionItemsAt(t, s, "main.xgo", pos))
	}

	t.Run("OverloadedGenericAndMultipleResults", func(t *testing.T) {
		labels := completeImported(t, `import dep "example.com/dependency"
type Options struct{}
func (Options) Pair() (string, int) { return "", 0 }
func (Options) Slice() []int { return nil }
func (Options) Count() int { return 0 }
var options Options
dep.applyPairOrSlice(options.|pair())
dep.applyPairOrSlice(options.slice())
`, "")
		assert.ElementsMatch(t, []string{"Pair", "Slice"}, labels)
	})

	t.Run("GenericCallee", func(t *testing.T) {
		labels := completeImported(t, `import dep "example.com/dependency"
func use(int) {}
use(dep.|applySamePair(1, 2))
`, "")
		assert.Contains(t, labels, "applySamePair")
		assert.NotContains(t, labels, "provideSingle")
		assert.NotContains(t, labels, "providePair")
	})

	for _, tt := range []struct {
		name, call, wantError, present, absent string
	}{
		{name: "GenericCalleeIncompatibleArguments", call: "use(dep.|takeNumber(1))", present: "takeNumber", absent: "takeText"},
		{name: "GenericCalleeUnknownArgument", call: "use(dep.|takeNumber(missing))", wantError: "undefined: missing", present: "takeText"},
		{
			name:      "SelectedOverloadResult",
			call:      "func useText(string) {}\nuseText(dep.|pickResult(1))",
			wantError: "cannot use dep.pickResult(1)",
			present:   "pickText",
			absent:    "pickResult",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			labels := completeImported(t, "import dep \"example.com/dependency\"\nfunc use(int) {}\n"+tt.call+"\n", tt.wantError)
			assert.Contains(t, labels, tt.present)
			if tt.absent != "" {
				assert.NotContains(t, labels, tt.absent)
			}
		})
	}

	t.Run("GenericTemplateCallee", func(t *testing.T) {
		labels := completeImported(t, `import dep "example.com/dependency"
func use(int) {}
var record dep.Record
use(record.|valueOf(1))
`, "")
		assert.Contains(t, labels, "valueOf")
	})

	t.Run("InferredWithEmbeddedPointer", func(t *testing.T) {
		labels := completeImported(t, `import dep "example.com/dependency"
type Parent struct{}
type Child struct { Parent }
type Options struct{}
func (Options) Parent() *Parent { return nil }
func (Options) Child() *Child { return nil }
func (Options) Label() string { return "" }
var options Options
var base *Parent
_ = dep.applySamePair(base, options.|parent())
_ = dep.applySamePair(base, options.child())
`, "")
		assert.ElementsMatch(t, []string{"Child", "Parent"}, labels)
	})

	for _, tt := range []struct {
		name, call string
		want       []string
	}{
		{name: "InstantiatedGeneric", call: "_ = dep.applySamePair[int](1, options.|count())", want: []string{"Count"}},
		{name: "InferredWithTypedArgument", call: "_ = dep.applySamePair(int(1), options.|count())", want: []string{"Count"}},
		{name: "InferredWithBinaryArgument", call: "_ = dep.applySamePair(int(1), options.|count()+1)", want: []string{"Count"}},
		{
			name: "OverloadWithTypedSliceArgument",
			call: `dep.applySliceOrText([]int{1}, options.|label())
dep.applySliceOrText([]int{1}, options.count())`,
			want: []string{"Count", "Label"},
		},
		{name: "InferredWithUntypedArgument", call: "_ = dep.applySamePair(1, options.|count())", want: []string{"Count", "Fraction"}},
		{name: "PartialBracketWithTypedArgument", call: "_ = dep.XGox_KeepSame[string](int(1), options.|count())", want: []string{"Count"}},
		{name: "PartialBracketWithUntypedArgument", call: "_ = dep.XGox_KeepSame[string](1, options.|count())", want: []string{"Count", "Fraction"}},
		{name: "PartialXGoxWithUntypedArgument", call: "_ = dep.keepSame(string, 1, options.|count())", want: []string{"Count", "Fraction"}},
		{name: "PartialXGoxWithKeyword", call: "_ = dep.keepWithOptions(string, 1, label = options.|count())", want: []string{"Count", "Fraction"}},
		{name: "InferredWithLambda", call: "_ = dep.applyCallbackValue(options.|count(), value => value)", want: []string{"Count", "Flag", "Fraction", "Label"}},
		{name: "InferredWithLambdaConstant", call: "_ = dep.applyCallbackValue(options.|count(), value => 1)", want: []string{"Count", "Fraction"}},
		{name: "InferredWithContextualLambdaBody", call: "_ = dep.applyCallbackValue(options.|count(), value => value+int(1))", want: []string{"Count"}},
		{name: "XGoxMultipleResults", call: "_ = dep.applyTypedPair(int, options.|counts())", want: []string{"Counts"}},
		{name: "XGoxVariadicResults", call: "_ = dep.applyTypedValues(int, options.|counts())", want: []string{"Count", "Counts"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			labels := completeImported(t, "import dep \"example.com/dependency\"\n"+declarations+fraction+tt.call+"\n", "")
			assert.ElementsMatch(t, tt.want, labels)
		})
	}

	for _, tt := range []struct{ name, params, converter, wantError string }{
		{name: "ConversionCallee", params: "dep.Record", converter: "Re|cord"},
		{name: "VariadicConversionCallee", params: "...dep.Record", converter: "Re|cord"},
		{name: "IncompleteConversionCallee", params: "dep.Record", converter: "Re|cor", wantError: "undefined: dep.Recor"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			labels := completeImported(t, `import dep "example.com/dependency"
var record dep.Record
`+"func use("+tt.params+") {}\nuse(dep."+tt.converter+"(record))\n", tt.wantError)
			assert.Contains(t, labels, "Record")
		})
	}

	t.Run("IncompleteConversionCalleeChecksOperandAndCastResult", func(t *testing.T) {
		const filename = "main.xgo"
		source, pos := typeDisplayTestSource(t, `import dep "example.com/framework"
func use(value interface{ Mark() }) {}
use(dep.|Missing(256))
`)
		s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		setImportTestFrameworkMethods(t, s, `
type Narrow uint8
func (Narrow) Mark() {}
type Wide uint16
func (Wide) Mark() {}
type Other uint32
type Converted struct{}
func (Converted) Mark() {}
type CustomCast struct{}
func CustomCast_Cast(int) Converted { return Converted{} }
`)
		labels := completionItemLabels(completionItemsAt(t, s, filename, pos))
		assert.Contains(t, labels, "Wide")
		assert.Contains(t, labels, "CustomCast")
		assert.NotContains(t, labels, "Narrow")
		assert.NotContains(t, labels, "Other")
	})

	for _, tt := range []struct {
		name, call string
		want       []string
	}{
		{name: "ErrorWrappedOverloads", call: "use(options.|readCount()!)\nuse(options.readLabel()!)\n", want: []string{"ReadCount", "ReadLabel"}},
		{name: "ErrorDefault", call: "use(options.|readCount()?:0)\n", want: []string{"ReadCount"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, pos := typeDisplayTestSource(t, declarations+`func (Options) ReadCount() (int, error) { return 2, nil }
func (Options) ReadLabel() (string, error) { return "text", nil }
func useCount(int) {}
func useLabel(string) {}
func use = (useCount; useLabel)
`+tt.call)
			s := newErrorWrapTestServer(t, source)
			t.Cleanup(s.Close)
			requireNoDiagnostics(t, s)

			assert.ElementsMatch(t, tt.want, completionItemLabels(completionItemsAt(t, s, "main.xgo", pos)))
		})
	}
}

func TestServerStructMemberCompletion(t *testing.T) {
	const reader = `type Reader interface {
// Read retrieves a value.
Read(n int) int
}
`
	for _, tt := range []struct {
		name      string
		source    string
		label     string
		overview  string
		doc       string
		id        string
		framework bool
	}{
		{name: "UnnamedStruct", source: `var item struct {
// Value stores the value.
Value int
}
echo item.|Value
`, label: "Value", overview: "field Value int", doc: "Value stores the value.", id: "xgo:main?Value"},
		{name: "UnnamedPointer", source: `var item *struct { Value int }
echo item.|Value
`, label: "Value", overview: "field Value int", id: "xgo:main?Value"},
		{name: "UnnamedAlias", source: `type Item = struct { Value int }
var item Item
echo item.|Value
`, label: "Value", overview: "field Value int", id: "xgo:main?Item.Value"},
		{name: "UnnamedPointerAlias", source: `type Item = *struct { Value int }
var item Item
echo item.|Value
`, label: "Value", overview: "field Value int", id: "xgo:main?Item.Value"},
		{name: "UnnamedCallResult", source: `func item() struct { Value int } { return struct { Value int }{} }
echo item().|Value
`, label: "Value", overview: "field Value int", id: "xgo:main?Value"},
		{name: "NestedStruct", source: `type Item struct { Nested struct { Value int } }
var item Item
echo item.Nested.|Value
`, label: "Value", overview: "field Value int", id: "xgo:main?Value"},
		{name: "EmbeddedInterface", source: reader + `type Item struct { Reader }
var item Item
echo item.|Read(1)
`, label: "Read", overview: "func Read(n int) int", doc: "Read retrieves a value.", id: "xgo:main?Reader.Read"},
		{name: "AliasedStruct", source: reader + `type Item struct { Reader }
type Alias = Item
var item Alias
echo item.|Read(1)
`, label: "Read", overview: "func Read(n int) int", doc: "Read retrieves a value.", id: "xgo:main?Reader.Read"},
		{name: "NestedEmbeddedInterface", source: reader + `type Nested interface { Reader }
type Item struct { Nested }
var item Item
echo item.|Read(1)
`, label: "Read", overview: "func Read(n int) int", doc: "Read retrieves a value.", id: "xgo:main?Reader.Read"},
		{name: "UnnamedEmbeddedInterface", source: reader + "var item struct { Reader }\necho item.|Read(1)\n", label: "Read", overview: "func Read(n int) int", doc: "Read retrieves a value.", id: "xgo:main?Reader.Read"},
		{name: "ImportedInterface", source: `import f "example.com/framework"
type Item struct { f.Reader }
var item Item
echo item.|Read(1)
`, label: "read", overview: "func read(n int) int", doc: "Read retrieves a value.", id: "xgo:example.com/framework?Reader.read", framework: true},
		{name: "EmbeddedScalarMethod", source: `type Value int
// Read retrieves a value.
func (v Value) Read(n int) int { return n }
type Item struct { Value }
var item Item
echo item.|Read(1)
`, label: "Read", overview: "func Read(n int) int", doc: "Read retrieves a value.", id: "xgo:main?Value.Read"},
		{name: "DirectFieldShadowsInterfaceMethod", source: reader + `type Item struct { Reader; Read string }
var item Item
echo item.|Read
`, label: "Read", overview: "field Read string", id: "xgo:main?Item.Read"},
		{name: "DirectMethodShadowsInterfaceMethod", source: reader + `type Item struct { Reader }
// Read returns text.
func (item Item) Read(n int) string { return "value" }
var item Item
echo item.|Read(1)
`, label: "Read", overview: "func Read(n int) string", doc: "Read returns text.", id: "xgo:main?Item.Read"},
		{name: "XGoDepthFirstLookup", source: `type Deep struct { Value string }
type Left struct { Deep }
type Right struct { Value int }
type Item struct { Left; Right }
var item Item
echo item.|Value
`, label: "Value", overview: "field Value string", id: "xgo:main?Deep.Value"},
		{name: "XGoSiblingLookup", source: `type Left struct { Value string }
type Right struct { Value int }
type Item struct { Left; Right }
var item Item
echo item.|Value
`, label: "Value", overview: "field Value string", id: "xgo:main?Left.Value"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, position := typeDisplayTestSource(t, tt.source)
			newServer := newTestServer
			if tt.framework {
				newServer = newFrameworkTestServer
			}
			s := newServer(t, map[string][]byte{"main.xgo": []byte(source)})
			info, err := s.getProj().TypeInfo()
			require.NoError(t, err)
			file, err := s.getProj().ASTFile("main.xgo")
			require.NoError(t, err)
			_, obj, _ := objectAtPosition(s.getProj(), info, file, ToPosition(s.getProj(), file, position))
			require.NotNil(t, obj)
			hover, err := s.textDocumentHover(&HoverParams{TextDocumentPositionParams: TextDocumentPositionParams{
				TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI("main.xgo")}, Position: position,
			}})
			require.NoError(t, err)
			require.NotNil(t, hover)
			assert.Contains(t, hover.Contents.Value, `def-id="`+tt.id+`"`)
			assert.Contains(t, hover.Contents.Value, tt.overview)
			position.Character++
			items := completionItemsAt(t, s, "main.xgo", position)
			var matches []CompletionItem
			for _, item := range items {
				if item.Label == tt.label {
					matches = append(matches, item)
				}
			}
			require.Len(t, matches, 1)
			item := matches[0]
			data := requireValueAs[*CompletionItemData](t, item.Data)
			require.NotNil(t, data.Definition)
			assert.Equal(t, tt.id, data.Definition.String())
			require.NotNil(t, item.Documentation)
			doc := requireValueAs[MarkupContent](t, item.Documentation.Value).Value
			assert.Contains(t, doc, tt.overview)
			if tt.doc != "" {
				assert.Contains(t, doc, tt.doc)
				assert.Contains(t, hover.Contents.Value, tt.doc)
			}
			if strings.HasPrefix(tt.overview, "field ") {
				assert.Equal(t, FieldCompletion, item.Kind)
			} else {
				assert.Equal(t, FunctionCompletion, item.Kind)
				position.Character += uint32(UTF16Len(tt.label))
				help, err := s.textDocumentSignatureHelp(&SignatureHelpParams{TextDocumentPositionParams: TextDocumentPositionParams{
					TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI("main.xgo")}, Position: position,
				}})
				require.NoError(t, err)
				require.NotNil(t, help)
				require.Len(t, help.Signatures, 1)
				require.NotNil(t, help.Signatures[0].Documentation)
				assert.Equal(t, tt.doc, help.Signatures[0].Documentation.Value)
			}
		})
	}
}

func TestServerSelectorCalleeCompletion(t *testing.T) {
	const declarations = `type Player struct{}
func (p Player) Send(value string) {}
func (p Player) Reset() {}
var player Player
`
	for _, tt := range []struct {
		name string
		code string
		want []string
	}{
		{name: "AdjacentName", code: `player.|Send("scene")`, want: []string{"Reset", "Send"}},
		{name: "SpaceBeforeName", code: `player.| Send("scene")`, want: []string{"Reset", "Send"}},
		{name: "NewlineBeforeCommandName", code: `player.|
send "scene"`, want: []string{"Reset", "Send"}},
		{name: "ParenthesizedCallee", code: `(player.| Send)("scene")`, want: []string{"Reset", "Send"}},
		{name: "CallbackAssignment", code: `var handler func(string) = player.| Send`, want: []string{"Send"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, position := typeDisplayTestSource(t, declarations+tt.code+"\n")
			s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			items := completionItemsAt(t, s, "main.xgo", position)
			assert.ElementsMatch(t, tt.want, completionItemLabels(items))
		})
	}
}

func TestServerUnnamedStructLiteralCompletion(t *testing.T) {
	for _, tt := range []struct {
		name   string
		source string
		want   []string
	}{
		{name: "Direct", source: `item := struct {
// Value stores the value.
Value int
}{|}
echo item
`, want: []string{"Value"}},
		{name: "Pointer", source: "item := &struct { Value int }{|}\necho item\n", want: []string{"Value"}},
		{name: "Alias", source: `type Item = struct { Value int }
item := Item{|}
echo item
`, want: []string{"Value"}},
		{name: "UsedFields", source: `item := struct { Value int; Other int }{Value: 1, |}
echo item
`, want: []string{"Other"}},
		{name: "EmbeddedFields", source: `type Base struct { Promoted int }
item := struct { Base; Value int }{|}
echo item
`, want: []string{"Base", "Value"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, position := typeDisplayTestSource(t, tt.source)
			s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			_, err := s.getProj().TypeInfo()
			require.NoError(t, err)
			items := completionItemsAt(t, s, "main.xgo", position)
			assert.ElementsMatch(t, tt.want, completionItemLabels(items))
			for _, item := range items {
				assert.Equal(t, FieldCompletion, item.Kind)
				assert.Equal(t, item.Label+": ${1:}", item.InsertText)
				assert.Equal(t, new(SnippetTextFormat), item.InsertTextFormat)
			}
			if tt.name == "Direct" {
				item := completionItemByLabel(items, "Value")
				require.NotNil(t, item)
				require.NotNil(t, item.Documentation)
				assert.Contains(t, requireValueAs[MarkupContent](t, item.Documentation.Value).Value, "Value stores the value.")
			}
		})
	}

	t.Run("FieldValue", func(t *testing.T) {
		source, position := typeDisplayTestSource(t, `value := 1
item := struct { Value int }{Value: |value}
echo item
`)
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
		_, err := s.getProj().TypeInfo()
		require.NoError(t, err)
		items := completionItemsAt(t, s, "main.xgo", position)
		item := completionItemByLabel(items, "value")
		require.NotNil(t, item)
		assert.Equal(t, VariableCompletion, item.Kind)
		assert.Equal(t, "value", item.InsertText)
	})
}
