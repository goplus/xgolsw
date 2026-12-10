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
		{name: "ChainedOperators", declarations: fraction + "func use(bool) {}\n", call: "use((options.|count() % 2) != 0.0)", want: []string{"Count"}},
		{name: "UnaryAndBinaryOperators", declarations: fraction + "func use(bool) {}\n", call: "use(!(options.|count() % 2 == 0.0))", want: []string{"Count"}},
		{name: "BitwiseOperators", declarations: fraction + "func use(bool) {}\n", call: "use((^options.|count() & 2) != 0.0)", want: []string{"Count"}},
		{
			name: "OverloadedOperator",
			declarations: fraction + `type Number float64
func (Number) XGo_Rem(int) int { return 1 }
func (Options) Number() Number { return 2 }
func use(bool) {}
`,
			call: "use((options.|count() % 2) != 0.0)",
			want: []string{"Count", "Number"},
		},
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
		{name: "ErrorWrapAndOperators", call: "useFlag((options.|readCount()! % 2) != 0.0)\n", want: []string{"ReadCount"}},
		{name: "WrappedMultipleReturn", call: "func readPair() (int, string) { return options.|readPair()! }\n", want: []string{"ReadPair"}},
		{name: "ErrorOnly", call: "options.|check()!\n", want: []string{"Check", "ReadCount", "ReadLabel", "ReadPair"}},
		{
			name: "PropagateErrorOnly",
			call: "func check() error {\noptions.|check()?\nreturn nil\n}\n",
			want: []string{"Check", "ReadCount", "ReadLabel", "ReadPair"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, pos := typeDisplayTestSource(t, declarations+`func (Options) Check() error { return nil }
func (Options) ReadCount() (int, error) { return 2, nil }
func (Options) ReadLabel() (string, error) { return "text", nil }
func (Options) ReadPair() (int, string, error) { return 2, "text", nil }
func useCount(int) {}
func useLabel(string) {}
func useFlag(bool) {}
func use = (useCount; useLabel)
`+tt.call)
			s := newErrorWrapTestServer(t, source)
			t.Cleanup(s.Close)
			requireNoDiagnostics(t, s)

			assert.ElementsMatch(t, tt.want, completionItemLabels(completionItemsAt(t, s, "main.xgo", pos)))
		})
	}
}

func TestServerCallMemberCompletionValueContext(t *testing.T) {
	const declarations = `type Options struct{}
func (Options) Count() int { return 2 }
func (Options) Label() string { return "text" }
func (Options) Pair() (int, string) { return 2, "text" }
func (Options) Reverse() (string, int) { return "text", 2 }
func (Options) Void() {}
var options Options
`
	for _, tt := range []struct {
		name, source string
		want         []string
	}{
		{name: "Assignment", source: "var n int\nn = options.|count()\n", want: []string{"Count"}},
		{name: "TypedDeclaration", source: "var n int = options.|count()\n", want: []string{"Count"}},
		{name: "Return", source: "func count() int { return options.|count() }\n", want: []string{"Count"}},
		{name: "MultipleAssignment", source: "var n int\nvar s string\nn, s = options.|pair()\n", want: []string{"Pair"}},
		{name: "AssignmentToBlank", source: "var n int\nn, _ = options.|pair()\n", want: []string{"Pair"}},
		{
			name: "ShiftAssignment",
			source: `func (Options) Shift() uint { return 1 }
var n int
n <<= options.|shift()
`,
			want: []string{"Count", "Label", "Pair", "Reverse", "Shift", "Void"},
		},
		{
			name: "OverloadedAssignment",
			source: `type Counter int
func (Counter) XGo_AddAssign(string) {}
var n Counter
n += options.|label()
`,
			want: []string{"Count", "Label", "Pair", "Reverse", "Void"},
		},
		{name: "MultipleReturn", source: "func pair() (int, string) { return options.|pair() }\n", want: []string{"Pair"}},
		{name: "InferredDeclaration", source: "var n = options.|count()\n", want: []string{"Count", "Label"}},
		{name: "ShortDeclaration", source: "n := options.|count()\n", want: []string{"Count", "Label"}},
		{name: "InferredCollection", source: "values := [options.|count()]\n", want: []string{"Count", "Label"}},
		{name: "TypedCollection", source: "var values []int = ([options.|count()])\n", want: []string{"Count"}},
		{
			name:   "TypedField",
			source: "type Record struct { Number int }\nresult := Record{Number: options.|count()}\n",
			want:   []string{"Count"},
		},
		{
			name:   "TypedTuple",
			source: "type PairValue (number int, text string)\nvar result PairValue = (options.|count(), \"text\")\n",
			want:   []string{"Count"},
		},
		{
			name:   "MixedShortDeclaration",
			source: "func run() {\nvar n int\nn, s := options.|pair()\necho n, s\n}\n",
			want:   []string{"Pair"},
		},
		{name: "Standalone", source: "options.|void()\n", want: []string{"Count", "Label", "Pair", "Reverse", "Void"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, declarations+tt.source)
			s := newTestServer(t, map[string][]byte{filename: []byte(source)})
			t.Cleanup(s.Close)
			requireNoDiagnostics(t, s)

			assert.ElementsMatch(t, tt.want, completionItemLabels(completionItemsAt(t, s, filename, pos)))
		})
	}

	t.Run("GenericAssignment", func(t *testing.T) {
		const filename = "main.xgo"
		source, pos := typeDisplayTestSource(t, `import dep "example.com/dependency"
var n int
n = dep.|applySamePair(1, 2)
`)
		s := newNotRecommendedImportServer(t, source)
		t.Cleanup(s.Close)
		requireNoDiagnostics(t, s)

		labels := completionItemLabels(completionItemsAt(t, s, filename, pos))
		assert.Contains(t, labels, "applySamePair")
		assert.NotContains(t, labels, "applyTextValue")
		assert.NotContains(t, labels, "providePair")
	})
}

func TestServerCallMemberCompletionGenericResults(t *testing.T) {
	const declarations = `func Choose[T any](value T) T { return value }
func ChooseText[T ~string](value T) T { return value }
type Wide int64
func Wide_Init(value int) Wide { return Wide(value) }
func (Wide) Mark() {}
func ChooseWide[T ~int64](value T) T { return value }
func Same[T any](first, second T) T { return first }
func SameWithFixed[T any](first T, key string, second T) T { return first }
func SecondWithFixed[T any](key string, second T) T { return second }
func Bind[A, B any](first A, second B) B { return second }
func BindNumber[A ~int, B any](first A, second B) int { return 0 }
func BindSlice[A, B any](first []B, second B) B { return second }
func BindSliceText[A any, B ~string](first []B, second B) B { return second }
func BindVariadic[A, B any](first []B, remaining ...B) B { return first[0] }
func BindChecked[A, B any](first A, values []B, second B) B { return second }
func BindSlicePair[A, B, C any](first []B, second C) (B, C) { return first[0], second }
func BindRepeatedSlice[A, B, C any](first, second []B, third C) (B, C) { return first[0], third }
func BindOptions[A, B any](first A, options map[string]B) B { return options["count"] }
func BindDependent[S ~[]E, E any](first S, second E) E { return second }
func BindMap[M ~map[K]K, K comparable, V any](values M, key K, value V) V { return value }
func BindPair[A, B any](first A, second B) (A, B) { return first, second }
func XGox_MakePair[A, B any](first A, second B) (A, B) { return first, second }
func XGox_KeepValue[A, B any](key A, value, fallback B) B { return value }
func XGox_PartialPair[A, B, C any](key A, values []B, other C) (B, C) { return values[0], other }
func XGox_UseText[A ~string, B any](first A, second B) int { return 0 }
func Collect[T any](values ...T) T { return values[0] }
func Slice[T any](value T) []T { return []T{value} }
func SliceText[T ~string](value T) []T { return []T{value} }
func ExactTextSlice[T string](value T) []T { return []T{value} }
func MapInt[T any](value T) map[int]T { return nil }
func MapString[T any](value T) map[string]T { return nil }
func ArrayTwo[T any](value T) [2]T { return [2]T{} }
func ArrayThree[T any](value T) [3]T { return [3]T{} }
func Pair[T any](value T) (T, string) { return value, "" }
func PairWithFlag[T any](value T) (T, bool) { return value, false }
func Repeat[T any](value T) (T, T) { return value, value }
func RepeatCollections[T any](value T) (map[string]T, []T) { return nil, nil }
func RepeatArray[T any](value T) ([1]T, [2]T) { return [1]T{}, [2]T{} }
func RepeatPointer[T any](value T) (*T, *T) { return nil, nil }
func RepeatChannel[T any](value T) (chan T, <-chan T) { return nil, nil }
func RepeatCallback[T any](value T) (func(T), func() T) { return nil, nil }
func RepeatField[T any](value T) (struct{ Value T }, []T) { return struct{ Value T }{}, nil }
type Box[T any] struct{ Value T }
func XGot_Box_Read[T any](box Box[T], option string) T { return box.Value }
type OtherBox[T any] struct{ Value T }
type EmbeddedBox[T any] struct{ Box[T] }
type Text string
type SliceOf[T any] interface{ ~[]T }
type Reader[T any] interface{ Read() T }
type IntReader struct{}
func (IntReader) Read() int { return 0 }
func RepeatBox[T any](value T) (Box[T], Box[T]) { return Box[T]{}, Box[T]{} }
func DependentBox[S interface{ SliceOf[E] }, E any](value S) Box[S] { return Box[S]{} }
func ReaderBox[R Reader[T], T any](value R) Box[R] { return Box[R]{} }
func BoxSlice[T any](value T) []Box[T] { return nil }
func ReaderSlice[T any](value T) []interface{ Read() T } { return nil }
func KeySlice[T comparable](value T) []T { return nil }
func RepeatMap[M ~map[K]K, K comparable](value M) []M { return nil }
func EmbedBox[T any](value T) *EmbeddedBox[T] { return nil }
func WithError[T any](value T) (T, error) { return value, nil }
func WithSlice[T any](value T) (T, []T) { return value, nil }
func TypedValue[T any](item Item, value T) T { return value }
func TypedPointer[T any](item *Item, value T) T { return value }
type Receiver struct{}
func Receiver_Init(value int) Receiver { return Receiver{} }
func XGot_Receiver_SelectMany[T any](values ...T) T { return values[0] }
`
	for _, tt := range []struct {
		name, source, wantError string
		present                 string
		absent                  []string
		open                    bool
	}{
		{
			name: "EmptyCall", source: "var n int\nn = f.|Choose()",
			wantError: "not enough arguments", present: "choose", absent: []string{"chooseText", "slice", "pair"},
		},
		{
			name: "MissingArgument", source: "var n int\nn = f.|Same(1)",
			wantError: "not enough arguments", present: "same", absent: []string{"pair"},
		},
		{
			name: "MissingArgumentWithUntypedConstant", source: "var n float64\nn = f.|Same(1, missing)",
			wantError: "undefined: missing", present: "same",
		},
		{
			name: "KnownDirectOperand", source: "var n int\nn = f.|Same(int(1), missing)",
			wantError: "undefined: missing", present: "same",
		},
		{
			name: "MissingEarlierTypedOperand", source: "var value interface{ Mark() }\nvalue = f.|Same(missing, int(1))",
			wantError: "undefined: missing", present: "same", absent: []string{"secondWithFixed"},
		},
		{
			name: "EarlierTypedOperandWithInitializer", source: "var value interface{ Mark() }\nvalue = f.|Same(f.Wide(1), int(1))",
			present: "same",
		},
		{
			name:      "InvalidFixedParameterAfterMissingOperand",
			source:    "var value interface{ Mark() }\nvalue = f.|SameWithFixed(missing, 1, int(1))",
			wantError: "undefined: missing", absent: []string{"sameWithFixed"},
		},
		{
			name: "PendingArgumentUsesEarlierOperand", source: "_ = f.Same(int(1), f.|Choose(missing))",
			wantError: "undefined: missing", present: "choose", absent: []string{"chooseText", "slice"},
		},
		{
			name: "PendingArgumentCanDecideFirstType", source: "_ = f.Same(f.|ChooseWide(missing), int(1))",
			wantError: "undefined: missing", present: "chooseWide",
		},
		{
			name: "FirstArgumentCanChooseTypeWithInitializer", source: "_ = f.Same(f.|ChooseWide(f.Wide(1)), int(1))",
			present: "chooseWide",
		},
		{
			name: "PendingVariadicArgument", source: "_ = f.Collect(int(1), f.|Choose(missing))",
			wantError: "undefined: missing", present: "choose", absent: []string{"chooseText", "slice"},
		},
		{
			name: "PendingVariadicArgumentAfterConstant", source: "_ = f.Collect(1, f.|Choose(missing))",
			wantError: "undefined: missing", present: "choose", absent: []string{"chooseText", "slice"},
		},
		{
			name: "IncompatibleVariadicConstantResult", source: "var value string\nvalue = f.|Collect(1, missing)",
			wantError: "undefined: missing", absent: []string{"collect"},
		},
		{
			name: "WrongDirectOperandResult", source: "var n int\nn = f.|Same(string(\"text\"), missing)",
			wantError: "undefined: missing", absent: []string{"same"},
		},
		{
			name: "WrongFixedOperand", source: "var n int\nn = f.|TypedValue(1, missing)",
			wantError: "undefined: missing", absent: []string{"typedValue"},
		},
		{
			name: "PartiallyInferredDirectResults", source: "var n int\nvar s string\nn, s = f.|BindPair(int(1), missing)",
			wantError: "undefined: missing", present: "bindPair",
		},
		{
			name: "WrongPartiallyInferredDirectResult", source: "var n int\nvar s string\nn, s = f.|BindPair(string(\"text\"), missing)",
			wantError: "undefined: missing", absent: []string{"bindPair"},
		},
		{
			name: "OpenArgumentList", source: "var n int\nn = f.|Same(1,",
			open: true, present: "same", absent: []string{"pair"},
		},
		{
			name: "UnknownArgument", source: "var values []int\nvalues = f.|Slice(missing)",
			wantError: "undefined: missing", present: "slice", absent: []string{"pair", "sliceText"},
		},
		{
			name: "CollectionElementConstraint", source: "var values [][]int\nvalues = f.|Slice(missing)",
			wantError: "undefined: missing", present: "slice", absent: []string{"sliceText", "keySlice"},
		},
		{
			name: "DefinedTypeSatisfiesTildeConstraint", source: "var values []f.Text\nvalues = f.|SliceText(missing)",
			wantError: "undefined: missing", present: "sliceText", absent: []string{"exactTextSlice"},
		},
		{
			name: "UnknownIndexedArgument", source: "var n int\nn = f.|Bind[string](\"first\", missing)",
			wantError: "undefined: missing", present: "bind",
		},
		{
			name: "UnknownIndexedSelector", source: "var item f.Item\nvar n int\nn = f.|Bind[string](\"first\", item.Missing)",
			wantError: "item.Missing undefined", present: "bind",
		},
		{
			name: "UnknownIndexedKeyword", source: "var n int\nn = f.|BindOptions[string](\"first\", count = missing)",
			wantError: "undefined: missing", present: "bindOptions",
		},
		{
			name: "KnownIndexedSlice", source: "var n int\nn = f.|BindSlice[string]([]int{1}, missing)",
			wantError: "undefined: missing", present: "bindSlice",
		},
		{
			name: "UnknownIndexedVariadicValue", source: "var n int\nn = f.|BindVariadic[string]([]int{1}, missing)",
			wantError: "undefined: missing", present: "bindVariadic",
		},
		{
			name: "UnknownIndexedEllipsis", source: "var n int\nn = f.|BindVariadic[string]([]int{1}, missing...)",
			wantError: "undefined: missing", present: "bindVariadic",
		},
		{
			name: "WrongExplicitValueAfterInference", source: "var n int\nn = f.|BindChecked[int](\"first\", []int{1}, missing)",
			wantError: "undefined: missing", absent: []string{"bindChecked"},
		},
		{
			name: "WrongIndexedSlice", source: "var n int\nn = f.|BindSlice[string]([]string{\"a\"}, missing)",
			wantError: "undefined: missing", absent: []string{"bindSlice"},
		},
		{
			name: "PartialIndexedName", source: "var n int\nn = f.BindS|li[string]([]int{1}, missing)",
			wantError: "undefined: f.BindSli", present: "bindSlice",
		},
		{
			name: "FullTypeArgumentsWithPartialName", source: "var n int\nn = f.Typ|edV[int](f.Item{}, 1)",
			wantError: "undefined: f.TypedV", present: "typedValue",
		},
		{
			name: "WrongOperandWithFullTypeArguments", source: "var n int\nn = f.Typ|edV[int](1, 1)",
			wantError: "undefined: f.TypedV", absent: []string{"typedValue"},
		},
		{
			name: "PartiallyInferredIndexedResults", source: "var n int\nvar s string\nn, s = f.|BindSlicePair[string]([]int{1}, missing)",
			wantError: "undefined: missing", present: "bindSlicePair",
		},
		{
			name: "WrongPartiallyInferredResult", source: "var n int\nvar s string\nn, s = f.|BindSlicePair[string]([]string{\"a\"}, missing)",
			wantError: "undefined: missing", absent: []string{"bindSlicePair"},
		},
		{
			name: "ConflictingPartialBindings", source: "var n int\nvar s string\nn, s = f.|BindRepeatedSlice[string]([]int{1}, []string{\"a\"}, missing)",
			wantError: "undefined: missing", absent: []string{"bindRepeatedSlice"},
		},
		{
			name: "InvalidInferredConstraint", source: "var n []int\nn = f.|BindSliceText[string]([][]int{{1}}, missing)",
			wantError: "undefined: missing", absent: []string{"bindSliceText"},
		},
		{
			name: "DependentIndexedConstraint", source: "var n int\nn = f.|BindDependent[[]int]([]int{1}, missing)",
			wantError: "undefined: missing", present: "bindDependent",
		},
		{
			name:      "ConflictingWrittenTypeArguments",
			source:    "var n int\nn = f.|BindMap[map[int]int, string](map[int]int{}, \"key\", missing)",
			wantError: "undefined: missing", absent: []string{"bindMap"},
		},
		{
			name: "InvalidIndexedConstraint", source: "var n int\nn = f.|BindNumber[string](\"first\", missing)",
			wantError: "undefined: missing", absent: []string{"bindNumber"},
		},
		{
			name: "InvalidDefinedIndexedConstraint", source: "var n int\nn = f.|BindNumber[f.Text](\"first\", missing)",
			wantError: "undefined: missing", absent: []string{"bindNumber"},
		},
		{
			name: "MissingIndexedArgument", source: "var n int\nn = f.|Bind[string](\"first\")",
			wantError: "not enough arguments", present: "bind",
		},
		{
			name: "UnknownIndexedTupleComponent", source: "var s string\nvar n int\ns, n = f.|BindPair[string](\"first\", missing)",
			wantError: "undefined: missing", present: "bindPair",
		},
		{
			name: "ExplicitTupleComponentMismatch", source: "var n int\nvar s string\nn, s = f.|BindPair[string](\"first\", missing)",
			wantError: "undefined: missing", absent: []string{"bindPair"},
		},
		{
			name: "UnknownXGoxTupleComponent", source: "var s string\nvar n int\ns, n = f.|makePair(string, \"first\", missing)",
			wantError: "undefined: missing", present: "makePair", absent: []string{"bindPair"},
		},
		{
			name: "WrongXGoxOperand", source: "var s string\nvar n int\ns, n = f.|makePair(string, 1, missing)",
			wantError: "undefined: missing", absent: []string{"makePair"},
		},
		{
			name: "KnownXGoxOperand", source: "var n int\nn = f.|keepValue(string, \"key\", int(1), missing)",
			wantError: "undefined: missing", present: "keepValue",
		},
		{
			name: "WrongXGoxOperandResult", source: "var n int\nn = f.|keepValue(string, \"key\", string(\"text\"), missing)",
			wantError: "undefined: missing", absent: []string{"keepValue"},
		},
		{
			name: "PartiallyInferredXGoxResults", source: "var n int\nvar s string\nn, s = f.|partialPair(string, \"key\", []int{1}, missing)",
			wantError: "undefined: missing", present: "partialPair",
		},
		{
			name:      "WrongPartiallyInferredXGoxResult",
			source:    "var n int\nvar s string\nn, s = f.|partialPair(string, \"key\", []string{\"text\"}, missing)",
			wantError: "undefined: missing", absent: []string{"partialPair"},
		},
		{
			name: "ExplicitXGoxTupleComponentMismatch", source: "var n int\nvar s string\nn, s = f.|makePair(string, \"first\", missing)",
			wantError: "undefined: missing", absent: []string{"makePair"},
		},
		{
			name: "InvalidWrittenXGoxConstraint", source: "var n int\nn = f.|useText(int, 1, missing)",
			wantError: "int does not satisfy ~string", absent: []string{"useText"},
		},
		{
			name: "ExplicitArgumentMismatch", source: "var n int\nn = f.|Bind[string](1, missing)",
			wantError: "undefined: missing", absent: []string{"bind"},
		},
		{
			name: "FixedMapKey", source: "var values map[string]int\nvalues = f.|MapString(missing)",
			wantError: "undefined: missing", present: "mapString", absent: []string{"mapInt"},
		},
		{
			name: "FixedArraySize", source: "var values [2]int\nvalues = f.|ArrayTwo(missing)",
			wantError: "undefined: missing", present: "arrayTwo", absent: []string{"arrayThree"},
		},
		{
			name: "InvalidTrailingResult", source: "f.|WithError(missing)!",
			wantError: "undefined: missing", present: "withError", absent: []string{"withSlice"},
		},
		{
			name: "UnknownEllipsisArgument", source: "var n int\nn = f.|Collect(missing...)",
			wantError: "undefined: missing", present: "collect", absent: []string{"choose", "pair"},
		},
		{
			name: "VariadicTemplateReceiver", source: "var dst f.Receiver\nvar item f.Receiver\ndst = item.|selectMany(int(1))",
			present: "selectMany",
		},
		{
			name: "UnknownVariadicTemplateOperand", source: "var dst f.Receiver\nvar item f.Receiver\ndst = item.|selectMany(int(1), missing)",
			wantError: "undefined: missing", present: "selectMany",
		},
		{
			name: "KnownTemplateReceiver", source: "var box f.Box[int]\nvar n int\nn = box.|read(missing)",
			wantError: "undefined: missing", present: "read",
		},
		{
			name: "WrongTemplateReceiverResult", source: "var box f.Box[int]\nvar s string\ns = box.|read(missing)",
			wantError: "undefined: missing", absent: []string{"read"},
		},
		{
			name: "UnknownOperandType", source: "var n int\nn = -(f.|Choose(missing) + 1)",
			wantError: "undefined: missing", present: "choose", absent: []string{"pair"},
		},
		{
			name: "InferredResultMismatch", source: "var n int\nn = f.|Choose(\"text\")",
			wantError: "cannot use f.Choose", absent: []string{"choose"},
		},
		{
			name: "KnownTupleComponent", source: "var n int\nvar label string\nn, label = f.|Pair(missing)",
			wantError: "undefined: missing", present: "pair", absent: []string{"choose", "pairWithFlag", "repeat"},
		},
		{
			name: "ExpandedResults", source: "func use(int, string) {}\nuse(f.|Pair(missing))",
			wantError: "undefined: missing", present: "pair", absent: []string{"choose", "pairWithFlag", "repeat"},
		},
		{
			name: "RepeatedResultType", source: "func use(int, int) {}\nuse(f.|Repeat(missing))",
			wantError: "undefined: missing", present: "repeat", absent: []string{"pair", "pairWithFlag"},
		},
		{
			name: "SharedDirectAndNestedResult", source: "func use([]int, [][]int) {}\nuse(f.|WithSlice(missing))",
			wantError: "undefined: missing", present: "withSlice",
		},
		{
			name: "ConflictingDirectAndNestedResults", source: "func use([]int, [][]string) {}\nuse(f.|WithSlice(missing))",
			wantError: "undefined: missing", absent: []string{"withSlice"},
		},
		{
			name: "SharedCollectionElement", source: "func use(map[string]int, []int) {}\nuse(f.|RepeatCollections(missing))",
			wantError: "undefined: missing", present: "repeatCollections",
		},
		{
			name: "ConflictingCollectionElements", source: "func use(map[string]int, []string) {}\nuse(f.|RepeatCollections(missing))",
			wantError: "undefined: missing", absent: []string{"repeatCollections"},
		},
		{
			name: "ConflictingArrayElements", source: "func use([1]int, [2]string) {}\nuse(f.|RepeatArray(missing))",
			wantError: "undefined: missing", absent: []string{"repeatArray"},
		},
		{
			name: "ConflictingPointerElements", source: "func use(*int, *string) {}\nuse(f.|RepeatPointer(missing))",
			wantError: "undefined: missing", absent: []string{"repeatPointer"},
		},
		{
			name: "ConflictingChannelElements", source: "func use(<-chan int, <-chan string) {}\nuse(f.|RepeatChannel(missing))",
			wantError: "undefined: missing", absent: []string{"repeatChannel"},
		},
		{
			name: "ConflictingCallbackTypes", source: "func use(func(int), func() string) {}\nuse(f.|RepeatCallback(missing))",
			wantError: "undefined: missing", absent: []string{"repeatCallback"},
		},
		{
			name: "WrongCallbackArity", source: "func use(func(int, int), func() int) {}\nuse(f.|RepeatCallback(missing))",
			wantError: "undefined: missing", absent: []string{"repeatCallback"},
		},
		{
			name: "ConflictingFieldType", source: "func use(struct{ Value int }, []string) {}\nuse(f.|RepeatField(missing))",
			wantError: "undefined: missing", absent: []string{"repeatField"},
		},
		{
			name: "WrongStructField", source: "func use(struct{ Name int }, []int) {}\nuse(f.|RepeatField(missing))",
			wantError: "undefined: missing", absent: []string{"repeatField"},
		},
		{
			name: "ConflictingNamedTypeArguments", source: "func use(f.Box[int], f.Box[string]) {}\nuse(f.|RepeatBox(missing))",
			wantError: "undefined: missing", absent: []string{"repeatBox"},
		},
		{
			name: "DifferentNamedResults", source: "func use(f.Box[int], f.OtherBox[int]) {}\nuse(f.|RepeatBox(missing))",
			wantError: "undefined: missing", absent: []string{"repeatBox"},
		},
		{
			name: "DependentResultConstraint", source: "var box f.Box[[]int]\nbox = f.|DependentBox(missing)",
			wantError: "undefined: missing", present: "dependentBox",
		},
		{
			name: "WrongEmbeddedConstraintTerm", source: "var box f.Box[f.Item]\nbox = f.|DependentBox(missing)",
			wantError: "undefined: missing", absent: []string{"dependentBox"},
		},
		{
			name: "RepeatedConstraintType", source: "var values []map[int]int\nvalues = f.|RepeatMap(missing)",
			wantError: "undefined: missing", present: "repeatMap",
		},
		{
			name: "ConflictingConstraintTypes", source: "var values []map[int]string\nvalues = f.|RepeatMap(missing)",
			wantError: "undefined: missing", absent: []string{"repeatMap"},
		},
		{
			name: "DependentMethodConstraint", source: "var box f.Box[f.IntReader]\nbox = f.|ReaderBox(missing)",
			wantError: "undefined: missing", present: "readerBox",
		},
		{
			name: "WrongConstraintMethods", source: "var box f.Box[f.Item]\nbox = f.|ReaderBox(missing)",
			wantError: "undefined: missing", absent: []string{"readerBox"},
		},
		{
			name: "NestedNamedElements", source: "var boxes []struct{ Value int }\nboxes = f.|BoxSlice(missing)",
			wantError: "undefined: missing", absent: []string{"boxSlice"},
		},
		{
			name: "NestedInterfaceMethods", source: "var readers []interface{ Read() int }\nreaders = f.|ReaderSlice(missing)",
			wantError: "undefined: missing", present: "readerSlice",
		},
		{
			name: "WrongNestedInterfaceMethod", source: "var readers []interface{ Read() int; Close() }\nreaders = f.|ReaderSlice(missing)",
			wantError: "undefined: missing", absent: []string{"readerSlice"},
		},
		{
			name: "EmbeddedPointerResult", source: "var box *f.Box[int]\nbox = f.|EmbedBox(missing)",
			wantError: "undefined: missing", present: "embedBox",
		},
		{
			name: "SingleResultArityOnly", source: "_ = f.|Choose(1)",
			present: "chooseText", absent: []string{"pair"},
		},
		{name: "WrittenLiteralValue", source: "var n int\nn = f.|TypedValue(f.Item{}, 1)", present: "typedPointer"},
		{name: "WrittenLiteralPointer", source: "var n int\nn = f.|TypedPointer(f.Item{}, 1)", present: "typedValue"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, "import f \"example.com/framework\"\n"+tt.source+"\n")
			s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
			t.Cleanup(s.Close)
			setImportTestFrameworkMethods(t, s, declarations)
			switch {
			case tt.open:
				_, err := s.requestProject().ASTPackage()
				require.Error(t, err)
			case tt.wantError != "":
				_, err := s.requestProject().TypeInfo()
				require.ErrorContains(t, err, tt.wantError)
			default:
				requireNoDiagnostics(t, s)
			}

			labels := completionItemLabels(completionItemsAt(t, s, filename, pos))
			if tt.present != "" {
				assert.Contains(t, labels, tt.present)
			}
			for _, absent := range tt.absent {
				assert.NotContains(t, labels, absent)
			}
		})
	}
}

func TestServerCallMemberCompletionOverloadOrder(t *testing.T) {
	const declarations = `func Pick(value int) int { return value }
func First(value int) string { return "" }
func Second(value int) int { return value }
func Text(value string) string { return value }
func PickItem(value Item) int { return 0 }
func FirstItem(value Item) string { return "" }
func SecondItem(value *Item) int { return 0 }
const XGoo_Reorder = "First,Second,FirstItem,SecondItem"
const XGoo_Alternative = "Text,Second,SecondItem"
func (Item) Pick(value int) int { return value }
func (Item) First(value int) string { return "" }
func (Item) Second(value int) int { return value }
func (Item) Text(value string) string { return value }
const XGoo_Item_Reorder = ".First,.Second"
const XGoo_Item_Alternative = ".Text,.Second"
`
	for _, tt := range []struct {
		name, source, wantError string
		wantReorder             bool
	}{
		{name: "Package", source: "n = f.|Pick(1)"},
		{name: "IncompleteName", source: "n = f.|Pic(1)", wantError: "undefined: f.Pic"},
		{name: "UnknownArgument", source: "n = f.|Pick(missing)", wantError: "undefined: missing", wantReorder: true},
		{name: "TypedCompositeOperand", source: "n = f.|PickItem(f.Item{})"},
		{name: "Method", source: "var item f.Item\nn = item.|pick(1)"},
		{name: "MethodExpression", source: "var item f.Item\nn = f.Item.|Pick(item, 1)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, "import f \"example.com/framework\"\nvar n int\n"+tt.source+"\n")
			s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
			t.Cleanup(s.Close)
			setImportTestFrameworkMethods(t, s, declarations)
			if tt.wantError == "" {
				requireNoDiagnostics(t, s)
			} else {
				_, err := s.requestProject().TypeInfo()
				require.ErrorContains(t, err, tt.wantError)
			}

			labels := completionItemLabels(completionItemsAt(t, s, filename, pos))
			assert.Contains(t, labels, "alternative")
			if tt.wantReorder {
				assert.Contains(t, labels, "reorder")
			} else {
				assert.NotContains(t, labels, "reorder")
			}
		})
	}
}

func TestServerCallMemberCompletionWrittenArguments(t *testing.T) {
	const declarations = `type Options struct{}
func (Options) Count() int { return 2 }
func (Options) Integer(value int) int { return value }
func (Options) Byte(value byte) int { return int(value) }
func (Options) Float(value float64) int { return int(value) }
func (Options) Text(value string) int { return len(value) }
func (Options) Pair(first int, second int) int { return first + second }
func (Options) Optional(first int, second int?) int { return first + second }
func (Options) Variadic(values ...int) int { return len(values) }
var options Options
func use(int) {}
`
	for _, tt := range []struct {
		name, call, wantError string
		unclosed              bool
		want                  []string
	}{
		{name: "IntegerConstant", call: "use(options.|integer(1))", want: []string{"Integer", "Byte", "Float", "Optional", "Variadic"}},
		{name: "ConstantRange", call: "use(options.|integer(256))", want: []string{"Integer", "Float", "Optional", "Variadic"}},
		{name: "TypedInteger", call: "use(options.|integer(int(1)))", want: []string{"Integer", "Optional", "Variadic"}},
		{
			name: "IncompleteName", call: "use(options.|integ(1))", wantError: "options.integ undefined",
			want: []string{"Integer", "Byte", "Float", "Optional", "Variadic"},
		},
		{
			name: "MissingArgument", call: "use(options.|pair(1))", wantError: "not enough arguments",
			want: []string{"Integer", "Byte", "Float", "Pair", "Optional", "Variadic"},
		},
		{
			name: "MissingArgumentWithIncompatibleOperand", call: "use(options.|pair(\"text\"))", wantError: "not enough arguments",
			want: []string{"Text"},
		},
		{
			name: "IncompleteNameAndMissingArgument", call: "use(options.|pai(1))", wantError: "options.pai undefined",
			want: []string{"Integer", "Byte", "Float", "Pair", "Optional", "Variadic"},
		},
		{name: "MethodExpression", call: "use(Options.|Integer(options, 1))", want: []string{"Integer", "Byte", "Float", "Optional", "Variadic"}},
		{
			name: "ExpandedResults",
			call: "func pair() (int, int) { return 1, 2 }\nuse(options.|pair(pair()))",
			want: []string{"Pair", "Variadic"},
		},
		{name: "ExpandedSlice", call: "use(options.|variadic([]int{1}...))", want: []string{"Variadic"}},
		{name: "EmptyArgumentList", call: "use(options.|count())", want: []string{"Count", "Integer", "Byte", "Float", "Text", "Pair", "Optional", "Variadic"}},
		{
			name:      "UnknownArgument",
			call:      "use(options.|integer(missing))",
			wantError: "undefined: missing",
			want:      []string{"Integer", "Byte", "Float", "Text", "Optional", "Variadic"},
		},
		{
			name:     "UnclosedArgumentList",
			call:     "use(options.|integer(1,",
			unclosed: true,
			want:     []string{"Count", "Integer", "Byte", "Float", "Text", "Pair", "Optional", "Variadic"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, declarations+tt.call+"\n")
			s := newTestServer(t, map[string][]byte{filename: []byte(source)})
			t.Cleanup(s.Close)
			switch {
			case tt.unclosed:
				_, err := s.requestProject().ASTPackage()
				require.Error(t, err)
			case tt.wantError != "":
				_, err := s.requestProject().TypeInfo()
				require.ErrorContains(t, err, tt.wantError)
			default:
				requireNoDiagnostics(t, s)
			}

			assert.ElementsMatch(t, tt.want, completionItemLabels(completionItemsAt(t, s, filename, pos)))
		})
	}

	t.Run("Keywords", func(t *testing.T) {
		const filename = "main.xgo"
		source, pos := typeDisplayTestSource(t, `type Options struct{}
type NumberConfig struct { Value int }
type TextConfig struct { Value string }
func (Options) WithNumber(config NumberConfig?) int { return config.Value }
func (Options) WithText(config TextConfig?) int { return len(config.Value) }
func use(int) {}
var options Options
use(options.|withNumber(value = 1))
`)
		s := newTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		requireNoDiagnostics(t, s)

		assert.Equal(t, []string{"WithNumber"}, completionItemLabels(completionItemsAt(t, s, filename, pos)))
	})

	t.Run("BoundTemplateReceiver", func(t *testing.T) {
		const filename = "main.xgo"
		source, pos := typeDisplayTestSource(t, `import dep "example.com/dependency"
func use(int) {}
var record dep.Record
use(record.|applyTextPair("text", 1))
`)
		s := newNotRecommendedImportServer(t, source)
		t.Cleanup(s.Close)
		requireNoDiagnostics(t, s)

		assert.Equal(t, []string{"applyTextPair"}, completionItemLabels(completionItemsAt(t, s, filename, pos)))
	})

	for _, tt := range []struct {
		name, call, wantError string
		want                  []string
	}{
		{name: "TypedLiteral", call: "options.|configure(Config{Value: 1})", want: []string{"Configure", "ConfigurePointer"}},
		{name: "AutoReference", call: "options.|configurePointer(Config{Value: 1})", want: []string{"Configure", "ConfigurePointer"}},
		{name: "ContextualLiteral", call: "options.|configure({Value: 1})", want: []string{"Configure", "ConfigurePointer", "ConfigureMap"}},
		{name: "ContextualPositionalLiteral", call: "options.|configure({1})", want: []string{"Configure", "ConfigurePointer"}},
		{
			name: "IncompleteContextualLiteral", call: "options.|conf({Value: 1})",
			wantError: "options.conf undefined", want: []string{"Configure", "ConfigurePointer", "ConfigureMap"},
		},
		{name: "ContextualMapLiteral", call: "options.|configureMap({\"Value\": 1})", want: []string{"ConfigureMap"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, `type Options struct{}
type Config struct { Value int }
type OtherConfig struct { Label string }
func (Options) Configure(value Config) int { return value.Value }
func (Options) ConfigurePointer(value *Config) int { return value.Value }
func (Options) ConfigureOther(value OtherConfig) int { return len(value.Label) }
func (Options) ConfigureMap(value map[string]int) int { return len(value) }
const Value = "value"
var options Options
func use(int) {}
`+"use("+tt.call+")\n")
			s := newTestServer(t, map[string][]byte{filename: []byte(source)})
			t.Cleanup(s.Close)
			if tt.wantError == "" {
				requireNoDiagnostics(t, s)
			} else {
				_, err := s.requestProject().TypeInfo()
				require.ErrorContains(t, err, tt.wantError)
			}

			assert.ElementsMatch(t, tt.want, completionItemLabels(completionItemsAt(t, s, filename, pos)))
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
