package server

import (
	"encoding/json"
	gotypes "go/types"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/pkgdoc"
	"github.com/goplus/xgolsw/xgo/xgoutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerXGoGetProperties(t *testing.T) {
	t.Run("UnicodeMethodNames", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte("type Record struct{}\nfunc (Record) \u0393amma() int { return 1 }\nfunc (Record) \u03b4elta() int { return 2 }\n")})
		_, err := s.requestProject().TypeInfo()
		require.NoError(t, err)
		properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: "Record"})
		require.NoError(t, err)
		assert.Empty(t, properties, "XGo only creates automatic aliases for ASCII method names")
	})

	t.Run("OverloadWrapper", func(t *testing.T) {
		s := newImportTestServer(t, map[string][]byte{"main.xgo": []byte(`type Record struct{}
func (r *Record) intValue() int { return 1 }
func (r *Record) stringValue() string { return "one" }
// Value reports the record's value.
func (Record).Value = (
    (Record).intValue
    (Record).stringValue
)
func (r *Record) Label() string { return "record" }
`)})
		t.Cleanup(s.Close)
		info, err := s.getProj().TypeInfo()
		require.NoError(t, err)
		named := requirePropertyTestType(t, info.Pkg, "Record")
		method := requireValueAs[*gotypes.Func](t, requirePropertyTestMember(t, named, "Value"))
		require.Len(t, xgoutil.ExpandXGoOverloadableFunc(method), 2)
		objects := slices.Collect((&definitionContext{proj: s.getProj()}).propertyObjects(named))
		assert.True(t, slices.ContainsFunc(objects, func(p propertyObject) bool { return p.Object == method }))
		properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: "Record"})
		require.NoError(t, err)
		require.Len(t, properties, 2)
		assert.Equal(t, "label", properties[0].Name)
		assert.Equal(t, "value", properties[1].Name)
		assert.Equal(t, "int", properties[1].Type)
		assert.Equal(t, "Value reports the record's value.\n", properties[1].Doc)
		assert.Equal(t, "xgo:main?Record.intValue", properties[1].Definition.String())
		ctx := &completionContext{
			definitionContext: definitionContext{proj: s.getProj(), lookupPkgDoc: s.lookupPkgDoc},
			typeInfo:          info, itemSet: newCompletionItemSet(Markdown),
		}
		ctx.collectPropertyNames(propertyCompletionTestType(t, info, "Record"))
		assert.ElementsMatch(t, []string{`"label"`, `"value"`}, completionItemLabels(ctx.itemSet.items))
		item := completionItemByLabel(ctx.itemSet.items, `"value"`)
		require.NotNil(t, item)
		require.NotNil(t, item.Documentation)
		assert.Contains(t, requireValueAs[MarkupContent](t, item.Documentation.Value).Value, "Value reports the record's value.")
	})

	t.Run("ImportedOverloadDocumentation", func(t *testing.T) {
		const path = "example.com/dependency"
		s := newNotRecommendedImportServer(t, `import "`+path+`"
type Record struct { dependency.Record }
`)
		t.Cleanup(s.Close)
		useExportedDependency(t, s, path)
		requireNoDiagnostics(t, s)

		properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: "Record"})
		require.NoError(t, err)
		index := slices.IndexFunc(properties, func(property XGoProperty) bool { return property.Name == "result" })
		require.NotEqual(t, -1, index)
		assert.Equal(t, "Result reports the metric for this record.\n", properties[index].Doc)
		assert.Equal(t, "xgo:"+path+"?Record.metricText", properties[index].Definition.String())
	})

	t.Run("DeclarationDocumentation", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{
			"types.xgo":  nil,
			"broken.xgo": []byte("func broken("),
		})
		for version, doc := range []string{"First documentation.", "Second documentation.", ""} {
			s.ModifyFiles([]FileChange{{Path: "types.xgo", Content: []byte(strings.ReplaceAll(`type Item struct {
    // MESSAGE
    Value int
}
type Copy Item
`, "MESSAGE", doc)), Version: version + 1}})
			for _, target := range []string{"Item", "Copy"} {
				properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: target})
				require.NoError(t, err)
				require.Len(t, properties, 1)
				assert.Equal(t, doc, strings.TrimSpace(properties[0].Doc))
				assert.Equal(t, "xgo:main?"+target+".Value", properties[0].Definition.String())
			}
		}
	})

	t.Run("ClassNameConflict", func(t *testing.T) {
		s := newFrameworkTestServer(t, map[string][]byte{
			"main_fixture.gox":   []byte("var Worker Item\n"),
			"Worker_fixture.gox": []byte("var count int\n"),
		})
		info, err := s.getProj().TypeInfo()
		require.ErrorContains(t, err, "Worker conflicts with class name")
		require.NotNil(t, info)
		properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: "Worker"})
		require.NoError(t, err)
		assert.Contains(t, properties, XGoProperty{
			Name: "count", Type: "int", Kind: XGoPropertyKindField,
			Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Worker.count")},
		})
	})

	t.Run("SourceKinds", func(t *testing.T) {
		for _, tt := range []struct {
			name      string
			filename  string
			target    string
			class     bool
			newServer testServerFactory
		}{
			{name: "XGo", filename: "main.xgo", target: "Record", newServer: newTestServer},
			{name: "LegacyXGo", filename: "main.gop", target: "Record", newServer: newTestServer},
			{name: "StandaloneClass", filename: "Record.gox", target: "Record", class: true, newServer: newTestServer},
			{name: "ProjectClass", filename: "main_fixture.gox", target: "App", class: true, newServer: newFrameworkTestServer},
			{name: "WorkClass", filename: "Worker_fixture.gox", target: "Worker", class: true, newServer: newFrameworkTestServer},
		} {
			t.Run(tt.name, func(t *testing.T) {
				source := `type Record struct {
    score int
    level int
}

func (r *Record) GetScore() int { return r.score }
`
				if tt.class {
					source = `var (
    score int
    level int
)

func GetScore() int { return score }
`
				}
				files := map[string][]byte{tt.filename: []byte(source)}
				if tt.name == "WorkClass" {
					files["main_fixture.gox"] = nil
				}
				s := tt.newServer(t, files)
				_, err := s.workspaceRootFS.TypeInfo()
				require.NoError(t, err)
				properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: tt.target})
				require.NoError(t, err)
				want := []XGoProperty{
					{Name: "level", Type: "int", Kind: XGoPropertyKindField, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new(tt.target + ".level")}},
					{Name: "score", Type: "int", Kind: XGoPropertyKindField, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new(tt.target + ".score")}},
					{Name: "getScore", Type: "int", Kind: XGoPropertyKindMethod, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new(tt.target + ".GetScore")}},
				}
				if tt.name == "WorkClass" {
					want = append(want,
						XGoProperty{Name: "Value", Type: "int", Kind: XGoPropertyKindField, Doc: "Value stores the work item's value.\n", Definition: XGoDefinitionIdentifier{Package: new("example.com/framework"), Name: new("Item.Value")}},
						XGoProperty{Name: "Worker", Type: "*Worker", Kind: XGoPropertyKindField, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("App.Worker")}},
					)
					want = append(want, XGoProperty{
						Name: "label", Type: "string", Kind: XGoPropertyKindMethod,
						Doc:        "Label is exposed as a property in XGo source.\n",
						Definition: XGoDefinitionIdentifier{Package: new("example.com/framework"), Name: new("Item.label")},
					})
				}
				assert.ElementsMatch(t, want, properties)
			})
		}
	})

	t.Run("Filtering", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte(`type Count int
type Value struct{}
type List struct{}
type Record struct {
    name string
    enabled bool
    score float64
    count Count
    values []int
    other struct{}
    value Value
    list List
}

func (r *Record) GetScore() float64 { return r.score }
func (r *Record) SetScore(v float64) {}
func (r *Record) WithParam(v float64) float64 { return v }
func (r *Record) Reset() {}
func (r *Record) Pair() (int, int) { return 1, 2 }
func (r *Record) Counts() []int { return nil }
func (r *Record) NamedCount() Count { return 0 }
func (r *Record) CurrentValue() Value { return Value{} }
func (r *Record) CurrentList() List { return List{} }
func (r *Record) hidden() int { return 0 }
func (r *Record) XGo_Internal() int { return 0 }
`)})
		_, err := s.workspaceRootFS.TypeInfo()
		require.NoError(t, err)
		properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: "Record"})
		require.NoError(t, err)
		require.Len(t, properties, 13)
		for _, tt := range []struct {
			name, typ, definition string
			kind                  XGoPropertyKind
		}{
			{"enabled", "bool", "enabled", XGoPropertyKindField},
			{"name", "string", "name", XGoPropertyKindField},
			{"score", "float64", "score", XGoPropertyKindField},
			{"count", "Count", "count", XGoPropertyKindField},
			{"values", "[]int", "values", XGoPropertyKindField},
			{"other", "struct{}", "other", XGoPropertyKindField},
			{"value", "Value", "value", XGoPropertyKindField},
			{"list", "List", "list", XGoPropertyKindField},
			{"getScore", "float64", "GetScore", XGoPropertyKindMethod},
			{"counts", "[]int", "Counts", XGoPropertyKindMethod},
			{"namedCount", "Count", "NamedCount", XGoPropertyKindMethod},
			{"currentValue", "Value", "CurrentValue", XGoPropertyKindMethod},
			{"currentList", "List", "CurrentList", XGoPropertyKindMethod},
		} {
			assert.Contains(t, properties, XGoProperty{Name: tt.name, Type: tt.typ, Kind: tt.kind,
				Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record." + tt.definition)}})
		}
	})

	t.Run("EmbeddedMembers", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte(`type Base struct {
    // Score stores the base score.
    Score int
    Shared int
}

// Label describes the base.
func (b *Base) Label() string { return "base" }
func (b *Base) Size() int { return 1 }

type Record struct {
    *Base
    Shared string
}

func (r *Record) Size() string { return "record" }
type RecordAlias = Record
type RecordPointer = *Record
type AliasPointer = *RecordAlias
`)})
		_, err := s.workspaceRootFS.TypeInfo()
		require.NoError(t, err)
		for _, target := range []string{"Record", "RecordAlias", "RecordPointer", "AliasPointer"} {
			properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: target})
			require.NoError(t, err)
			assert.Equal(t, []XGoProperty{
				{Name: "Score", Type: "int", Kind: XGoPropertyKindField, Doc: "Score stores the base score.\n", Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Base.Score")}},
				{Name: "Shared", Type: "string", Kind: XGoPropertyKindField, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.Shared")}},
				{Name: "label", Type: "string", Kind: XGoPropertyKindMethod, Doc: "Label describes the base.\n", Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Base.Label")}},
				{Name: "size", Type: "string", Kind: XGoPropertyKindMethod, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.Size")}},
			}, properties, target)
		}
	})

	t.Run("ShadowedMembers", func(t *testing.T) {
		for _, tt := range []struct {
			name      string
			source    string
			want      *XGoProperty
			newServer testServerFactory
		}{
			{
				name:   "SliceField",
				source: "type Base struct { Keep, Count int }\ntype Record struct { *Base; Count []int }\n",
				want:   &XGoProperty{Name: "Count", Type: "[]int", Kind: XGoPropertyKindField, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.Count")}},
			},
			{
				name: "MethodWithParameter",
				source: `type Base struct { Keep int }
func (b *Base) Size() int { return 1 }
type Record struct { *Base }
func (r *Record) Size(n int) int { return n }
`,
			},
			{
				name: "MethodWithoutResult",
				source: `type Base struct { Keep int }
func (b *Base) Size() int { return 1 }
type Record struct { *Base }
func (r *Record) Size() {}
`,
			},
			{
				name: "MethodWithMultipleResults",
				source: `type Base struct { Keep int }
func (b *Base) Size() int { return 1 }
type Record struct { *Base }
func (r *Record) Size() (int, int) { return 1, 2 }
`,
			},
			{
				name: "MethodWithSliceResult",
				source: `type Base struct { Keep int }
func (b *Base) Size() int { return 1 }
type Record struct { *Base }
func (r *Record) Size() []int { return nil }
`,
				want: &XGoProperty{Name: "size", Type: "[]int", Kind: XGoPropertyKindMethod, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.Size")}},
			},
			{
				name: "FieldShadowsMethod",
				source: `type Base struct { Keep int }
func (b *Base) Size() int { return 1 }
type Record struct { *Base; size []int }
`,
				want: &XGoProperty{Name: "size", Type: "[]int", Kind: XGoPropertyKindField, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.size")}},
			},
			{
				name: "MethodShadowsField",
				source: `type Base struct { Keep, size int }
type Record struct { *Base }
func (r *Record) Size(n int) int { return n }
`,
			},
			{
				name: "LowercaseMethod",
				source: `type Base struct { Keep int }
func (b *Base) Size() int { return 1 }
type Record struct { *Base }
func (r *Record) size() int { return 2 }
`,
			},
			{
				name: "ExactMethodBeforeAlias",
				source: `type Base struct { Keep int }
type Record struct { *Base }
func (r *Record) Size() int { return 1 }
func (r *Record) size(n int) int { return n }
`,
			},
			{
				name: "EmbeddedField",
				source: `type Count struct{}
type Base struct { Keep, Count int }
type Record struct { *Base; Count }
`,
			},
			{
				name: "IntermediateMember",
				source: `type Base struct { Keep, Count int }
type Middle struct { *Base; Count []int }
type Record struct { *Middle }
`,
				want: &XGoProperty{Name: "Count", Type: "[]int", Kind: XGoPropertyKindField, Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Middle.Count")}},
			},
			{
				name: "DifferentCase",
				source: `type Base struct { Keep int }
func (b *Base) Size() int { return 1 }
type Record struct { *Base; Size []int }
`,
				want: &XGoProperty{Name: "size", Type: "int", Kind: XGoPropertyKindMethod,
					Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Base.Size")}},
			},
			{
				name: "ImportedPrivateField", newServer: newFrameworkTestServer,
				source: `import f "example.com/framework"
type Base struct { Keep int }
type Record struct { *Base; f.PrivateField }
`,
				want: &XGoProperty{Name: "label", Type: "string", Kind: XGoPropertyKindMethod,
					Doc:        "Label is exposed as a property in XGo source.\n",
					Definition: XGoDefinitionIdentifier{Package: new("example.com/framework"), Name: new("Item.label")}},
			},
			{
				name: "ImportedPrivateMethod", newServer: newFrameworkTestServer,
				source: `import f "example.com/framework"
type Base struct { Keep int }
type Record struct { *Base; f.PrivateMethod }
`,
				want: &XGoProperty{Name: "label", Type: "string", Kind: XGoPropertyKindMethod,
					Doc:        "Label is exposed as a property in XGo source.\n",
					Definition: XGoDefinitionIdentifier{Package: new("example.com/framework"), Name: new("Item.label")}},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				newServer := tt.newServer
				if newServer == nil {
					newServer = newTestServer
				}
				s := newServer(t, map[string][]byte{"main.xgo": []byte(tt.source)})
				proj := s.getProj()
				info, err := proj.TypeInfo()
				require.NoError(t, err)
				want := []XGoProperty{{Name: "Keep", Type: "int", Kind: XGoPropertyKindField,
					Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Base.Keep")}}}
				if tt.want != nil {
					want = append(want, *tt.want)
				}
				if tt.name == "DifferentCase" {
					want = append(want, XGoProperty{Name: "Size", Type: "[]int", Kind: XGoPropertyKindField,
						Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.Size")}})
				}
				if tt.name == "ImportedPrivateField" || tt.name == "ImportedPrivateMethod" {
					want = append(want, XGoProperty{Name: "Value", Type: "int", Kind: XGoPropertyKindField,
						Doc:        "Value stores the work item's value.\n",
						Definition: XGoDefinitionIdentifier{Package: new("example.com/framework"), Name: new("Item.Value")}})
				}
				properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: "Record"})
				require.NoError(t, err)
				assert.ElementsMatch(t, want, properties)

				ctx := &completionContext{
					definitionContext: definitionContext{proj: proj, lookupPkgDoc: s.lookupPkgDoc},
					typeInfo:          info, itemSet: newCompletionItemSet(PlainText),
				}
				ctx.collectPropertyNames(propertyCompletionTestType(t, info, "Record"))
				assert.Len(t, ctx.itemSet.items, len(want))
				for _, property := range want {
					item := completionItemByLabel(ctx.itemSet.items, "\""+property.Name+"\"")
					require.NotNil(t, item)
					data := requireValueAs[*CompletionItemData](t, item.Data)
					assert.Equal(t, property.Definition, *data.Definition)
				}
			})
		}
	})

	t.Run("ImportedDocumentationUpdates", func(t *testing.T) {
		s := newFrameworkTestServer(t, map[string][]byte{"main.xgo": []byte(`import "example.com/framework"
type Record struct { framework.Item }
`)})
		lookupPkgDoc := s.lookupPkgDoc
		for _, missing := range []bool{false, true, false} {
			s.lookupPkgDoc = lookupPkgDoc
			wantDoc := "Label is exposed as a property in XGo source.\n"
			if missing {
				s.lookupPkgDoc = func(string) (*pkgdoc.PkgDoc, error) { return nil, fs.ErrNotExist }
				wantDoc = ""
			}
			properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: "Record"})
			require.NoError(t, err)
			require.Len(t, properties, 2)
			assert.Equal(t, XGoProperty{
				Name: "label", Type: "string", Kind: XGoPropertyKindMethod, Doc: wantDoc,
				Definition: XGoDefinitionIdentifier{Package: new("example.com/framework"), Name: new("Item.label")},
			}, properties[1])
		}
	})

	t.Run("InvalidTargets", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte(`type Count int
type Alias = int
type Record struct{}
type Pointer = **Record
var count int
`)})
		for _, tt := range []struct {
			target string
			want   string
		}{
			{target: "Missing", want: `target "Missing" not found`},
			{target: "Count", want: `target "Count" is not a struct type`},
			{target: "Alias", want: `target "Alias" is not a named type`},
			{target: "Pointer", want: `target "Pointer" is not a named type`},
			{target: "count", want: `target "count" is not a type`},
		} {
			properties, err := s.xgoGetProperties(XGoGetPropertiesParams{Target: tt.target})
			assert.EqualError(t, err, tt.want)
			assert.Nil(t, properties)
		}
	})

	t.Run("DocumentUpdates", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"Record.gox": []byte("var Before int\n")})
		params := XGoGetPropertiesParams{Target: "Record"}
		before, err := s.xgoGetProperties(params)
		require.NoError(t, err)
		assert.Equal(t, []XGoProperty{{
			Name: "Before", Type: "int", Kind: XGoPropertyKindField,
			Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.Before")},
		}}, before)
		s.ModifyFiles([]FileChange{{Path: "Record.gox", Content: []byte(`var After string
After = missing
`), Version: 1}})
		after, err := s.xgoGetProperties(params)
		require.NoError(t, err)
		typeInfo, err := s.workspaceRootFS.TypeInfo()
		require.Error(t, err)
		require.NotNil(t, typeInfo)
		assert.Equal(t, []XGoProperty{{
			Name: "After", Type: "string", Kind: XGoPropertyKindField,
			Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.After")},
		}}, after)
	})

	t.Run("ExecuteCommand", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"Record.gox": []byte("var Count int\n")})
		result, err := s.workspaceExecuteCommand(&ExecuteCommandParams{
			Command: CommandXGoGetProperties, Arguments: []json.RawMessage{json.RawMessage(`{"target":"Record"}`)},
		})
		require.NoError(t, err)
		properties := requireValueAs[[]XGoProperty](t, result)
		assert.Equal(t, []XGoProperty{{
			Name: "Count", Type: "int", Kind: XGoPropertyKindField,
			Definition: XGoDefinitionIdentifier{Package: new("main"), Name: new("Record.Count")},
		}}, properties)
	})
}

func TestDefinitionContextPropertyObjects(t *testing.T) {
	s := newFrameworkTestServer(t, map[string][]byte{
		"main_fixture.gox": nil,
		"Worker_fixture.gox": []byte(`var (
    x int
    y float64
    values []int
)

func Speed() float64 { return 0 }
func Move(dx, dy int) {}
func hidden() int { return 0 }
func XGo_Internal() int { return 0 }
`),
		"main.xgo": []byte(`var value int
const Limit = 1
`),
	})
	typeInfo, err := s.workspaceRootFS.TypeInfo()
	require.NoError(t, err)
	named := requirePropertyTestType(t, typeInfo.Pkg, "Worker")
	objects := slices.Collect((&definitionContext{proj: s.getProj()}).propertyObjects(named))
	for _, tt := range []struct {
		name string
		want bool
	}{
		{name: "x", want: true},
		{name: "y", want: true},
		{name: "values", want: true},
		{name: "Speed", want: true},
		{name: "Move"},
		{name: "hidden"},
		{name: "XGo_Internal"},
		{name: "Value", want: true},
		{name: "Label", want: true},
	} {
		obj := requirePropertyTestMember(t, named, tt.name)
		assert.Equal(t, tt.want, slices.ContainsFunc(objects, func(p propertyObject) bool { return p.Object == obj }), tt.name)
	}
	for _, name := range []string{"value", "Limit", "Worker"} {
		obj := typeInfo.Pkg.Scope().Lookup(name)
		require.NotNil(t, obj)
		assert.False(t, slices.ContainsFunc(objects, func(p propertyObject) bool { return p.Object == obj }), name)
	}
}

func TestMemberCandidates(t *testing.T) {
	const source = `type Base struct { Count, Limit int }
type Record struct {
	Base
	Name string
}

func (Record) Size() int { return 1 }

type Reader interface {
	Read() int
	Write() int
}
`
	for _, tt := range []struct {
		name  string
		owner string
		stop  string
		want  []string
	}{
		{name: "StopAtNamedMethod", owner: "Record", stop: "Size", want: []string{"Size"}},
		{name: "StopAtStructField", owner: "Record", stop: "Base", want: []string{"Size", "Base"}},
		{name: "StopAtPromotedField", owner: "Record", stop: "Count", want: []string{"Size", "Base", "Name", "Count"}},
		{name: "StopAtInterfaceMethod", owner: "Reader", stop: "Read", want: []string{"Read"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			t.Cleanup(s.Close)
			info, err := s.getProj().TypeInfo()
			require.NoError(t, err)
			owner := requirePropertyTestType(t, info.Pkg, tt.owner)
			var names []string
			for obj := range memberCandidates(owner) {
				names = append(names, obj.Name())
				if obj.Name() == tt.stop {
					break
				}
			}
			assert.Equal(t, tt.want, names)
		})
	}
}

func TestMemberTypeName(t *testing.T) {
	t.Run("ClassMembers", func(t *testing.T) {
		s := newFrameworkTestServer(t, map[string][]byte{
			"main_fixture.gox": nil,
			"Worker_fixture.gox": []byte(`var (
    x int
    y float64
)

func Speed() float64 { return 0 }
func Move(dx, dy int) {}
`),
			"Other_fixture.gox": []byte(`var (
    x string
    z bool
)

func Speed() int { return 1 }
func Jump() {}
`),
		})
		typeInfo, err := s.workspaceRootFS.TypeInfo()
		require.NoError(t, err)
		for _, tt := range []struct {
			name    string
			members []string
		}{
			{name: "Worker", members: []string{"x", "y", "Speed", "Move"}},
			{name: "Other", members: []string{"x", "z", "Speed", "Jump"}},
		} {
			named := requirePropertyTestType(t, typeInfo.Pkg, tt.name)
			for _, name := range tt.members {
				obj := requirePropertyTestMember(t, named, name)
				assert.Equal(t, named.Obj().Name(), memberTypeName(s.getProj(), obj), "%s.%s", tt.name, name)
			}
		}
	})

	t.Run("MixedScopeObjects", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte(`const Limit = 1
var value int
func helper() {}
type Alias = int
type Count int
type Interface interface { Run() }
type Record struct { x int }
func (r Record) Value() int { return r.x }
func (r *Record) Reset() {}
`)})
		typeInfo, err := s.workspaceRootFS.TypeInfo()
		require.NoError(t, err)
		named := requirePropertyTestType(t, typeInfo.Pkg, "Record")
		for _, name := range []string{"x", "Value", "Reset"} {
			assert.Equal(t, named.Obj().Name(), memberTypeName(s.getProj(), requirePropertyTestMember(t, named, name)), name)
		}
		for _, name := range []string{"Limit", "value", "helper", "Alias", "Count", "Interface"} {
			obj := typeInfo.Pkg.Scope().Lookup(name)
			require.NotNil(t, obj)
			assert.Empty(t, memberTypeName(s.getProj(), obj), name)
		}
	})

	t.Run("AnonymousFields", func(t *testing.T) {
		for _, tt := range []struct {
			name   string
			source string
		}{
			{name: "Variable", source: "var item struct { Count int }\nitem.Count = 1\n"},
			{name: "Nested", source: `type Record struct { Nested struct { Count int } }
var item Record
item.Nested.Count = 1
`},
		} {
			t.Run(tt.name, func(t *testing.T) {
				s := newTestServer(t, map[string][]byte{"main.xgo": []byte(tt.source)})
				info, err := s.getProj().TypeInfo()
				require.NoError(t, err)
				var field *gotypes.Var
				for ident, obj := range info.Defs {
					if ident.Name == "Count" {
						field = requireValueAs[*gotypes.Var](t, obj)
					}
				}
				require.NotNil(t, field)
				assert.Empty(t, memberTypeName(s.getProj(), field))
			})
		}
	})

	t.Run("ImportedPositionCollision", func(t *testing.T) {
		s := newTestServer(t, map[string][]byte{"main.xgo": []byte(`type Record struct { Count int }
var item Record
item.Count = 1
`)})
		info, err := s.getProj().TypeInfo()
		require.NoError(t, err)
		record := requirePropertyTestType(t, info.Pkg, "Record")
		localField := requirePropertyTestMember(t, record, "Count")
		pkg := gotypes.NewPackage("example.com/external", "external")
		field := gotypes.NewField(localField.Pos(), pkg, "Count", gotypes.Typ[gotypes.Int], false)
		named := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "External", nil), gotypes.NewStruct([]*gotypes.Var{field}, nil), nil)
		pkg.Scope().Insert(named.Obj())
		assert.Equal(t, "External", memberTypeName(s.getProj(), field))
	})

	t.Run("UnavailableObjects", func(t *testing.T) {
		s := newTestServer(t, nil)
		assert.Empty(t, memberTypeName(s.getProj(), nil))
		pkg := gotypes.NewPackage("example.com/record", "record")
		field := gotypes.NewField(token.NoPos, pkg, "x", gotypes.Typ[gotypes.Int], false)
		named := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Record", nil), gotypes.NewStruct([]*gotypes.Var{field}, nil), nil)
		pkg.Scope().Insert(named.Obj())
		assert.Equal(t, "Record", memberTypeName(s.getProj(), field))
		assert.Empty(t, memberTypeName(s.getProj(), gotypes.NewField(token.NoPos, pkg, "x", gotypes.Typ[gotypes.Int], false)))
		assert.Empty(t, memberTypeName(s.getProj(), gotypes.NewField(token.NoPos, nil, "x", gotypes.Typ[gotypes.Int], false)))
		assert.Empty(t, memberTypeName(s.getProj(), gotypes.NewVar(token.NoPos, pkg, "x", gotypes.Typ[gotypes.Int])))
		copyType := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Copy", nil), named.Underlying(), nil)
		pkg.Scope().Insert(copyType.Obj())
		assert.Empty(t, memberTypeName(s.getProj(), field))
	})

	t.Run("UnnamedReceivers", func(t *testing.T) {
		s := newTestServer(t, nil)
		for _, tt := range []struct {
			name string
			typ  gotypes.Type
		}{
			{name: "None"},
			{name: "PointerToBasic", typ: gotypes.NewPointer(gotypes.Typ[gotypes.String])},
			{name: "Interface", typ: gotypes.NewInterfaceType(nil, nil).Complete()},
			{name: "Struct", typ: gotypes.NewStruct(nil, nil)},
		} {
			t.Run(tt.name, func(t *testing.T) {
				var recv *gotypes.Var
				if tt.typ != nil {
					recv = gotypes.NewVar(token.NoPos, nil, "recv", tt.typ)
				}
				sig := gotypes.NewSignatureType(recv, nil, nil, nil, nil, false)
				method := gotypes.NewFunc(token.NoPos, nil, "Method", sig)
				assert.Empty(t, memberTypeName(s.getProj(), method))
			})
		}
	})
}

func requirePropertyTestType(t *testing.T, pkg *gotypes.Package, name string) *gotypes.Named {
	t.Helper()

	obj := pkg.Scope().Lookup(name)
	require.NotNil(t, obj, name)
	return requireValueAs[*gotypes.Named](t, obj.Type())
}

func requirePropertyTestMember(t *testing.T, named *gotypes.Named, name string) gotypes.Object {
	t.Helper()

	obj, _, _ := gotypes.LookupFieldOrMethod(named, true, named.Obj().Pkg(), name)
	require.NotNil(t, obj, "%s.%s", named, name)
	return obj
}
