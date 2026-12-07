package config

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"go/constant"
	gotypes "go/types"
	"io"
	"testing"

	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/internal/testframework"
	"github.com/goplus/xgolsw/pkgdoc"
	"github.com/goplus/xgolsw/xgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/gcexportdata"
)

func TestNewProject(t *testing.T) {
	t.Run("PlainXGo", func(t *testing.T) {
		project, _, _, err := NewProject(map[string]*xgo.File{
			"main.xgo": {Content: []byte("var Count = 1\n")},
		}, Options{PkgData: testPkgData(t)})
		require.NoError(t, err)
		assert.False(t, project.Module().IsClass(".spx"))
		assert.True(t, project.Module().IsClass("_test.gox"))
		_, err = project.TypeInfo()
		require.NoError(t, err)
	})

	t.Run("ClassFrameworkAndAutoImports", func(t *testing.T) {
		frameworkConfig := `project main.actor App example.com/framework
class -embed -prefix=Actor *.actor Item
import f example.com/framework
`
		files := map[string]*xgo.File{
			GoxModPath: {Content: []byte(frameworkConfig)},
			"main.actor": {Content: []byte(`var (
Count = measure(1)
Limit = f.Limit
)
`)},
			"Worker.actor": {Content: []byte("var Count = 1\n")},
		}
		options := Options{PkgData: testPkgData(t)}
		first, data, loader, err := NewProject(files, options)
		require.NoError(t, err)
		second, _, _, err := NewProject(nil, options)
		require.NoError(t, err)
		assert.NotSame(t, first.Module(), second.Module())
		assert.NotSame(t, first.Importer, second.Importer)

		module, err := loader.Load(files[GoxModPath])
		require.NoError(t, err)
		first.SetModule(module)
		assert.False(t, second.Module().IsClass(".actor"))
		info, err := first.TypeInfo()
		require.NoError(t, err)
		assert.NotNil(t, info.Pkg.Scope().Lookup("ActorWorker"))
		firstPackage, err := first.Importer.Import(testframework.PkgPath)
		require.NoError(t, err)
		secondPackage, err := second.Importer.Import(testframework.PkgPath)
		require.NoError(t, err)
		assert.NotSame(t, firstPackage, secondPackage)
		doc, err := data.GetPkgDoc(testframework.PkgPath)
		require.NoError(t, err)
		assert.Equal(t, testframework.NewPkgDoc(t), doc)
		assert.False(t, first.Module().IsClass(".spx"))
		snapshot := first.Snapshot()
		assert.Same(t, options.PkgData, data)
		assert.Same(t, first.Module(), snapshot.Module())
		_, err = snapshot.TypeInfo()
		require.NoError(t, err)
	})
}

func TestModuleLoaderLoad(t *testing.T) {
	t.Run("Absent", func(t *testing.T) {
		project, _, loader, err := NewProject(nil, Options{
			ClassFrameworkModules: []string{testframework.PkgPath},
			PkgData:               testPkgData(t),
		})
		require.NoError(t, err)
		module, err := loader.Load(nil)
		require.NoError(t, err)
		assert.Same(t, project.Module(), module)
	})

	t.Run("DependencyPrecedence", func(t *testing.T) {
		project, _, loader, err := NewProject(nil, Options{
			ClassFrameworkModules: []string{testframework.PkgPath},
			PkgData:               testPkgData(t),
		})
		require.NoError(t, err)
		assert.True(t, project.Module().IsClass(".actor"))
		const goxMod = `project main.actor Other example.com/framework
import local example.com/framework

project main.local App example.com/framework
`
		module, err := loader.Load(&xgo.File{Content: []byte(goxMod)})
		require.NoError(t, err)
		dependency, ok := module.LookupClass(".actor")
		require.True(t, ok)
		assert.Equal(t, "App", dependency.Class)
		require.Len(t, dependency.Import, 1)
		assert.Equal(t, "f", dependency.Import[0].Name)
		assert.True(t, module.IsClass(".local"))
	})

	for _, tt := range []struct{ name, source, message string }{
		{"InvalidSyntax", "project", "usage: project"},
		{"InvalidExtension", "project . App example.com/framework", GoxModPath},
		{"MissingProject", "class *.actor Item", GoxModPath},
		{"InvalidImport", "import alias example.com/framework", GoxModPath},
		{"InvalidAutoLambda", "project main.actor App example.com/framework\nautolambda (\n\tonStart(\n)\n", "gox.mod: invalid module syntax"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, loader, err := NewProject(nil, Options{PkgData: testPkgData(t)})
			require.NoError(t, err)
			module, err := loader.Load(&xgo.File{Content: []byte(tt.source)})
			assert.ErrorContains(t, err, tt.message)
			assert.Nil(t, module)
		})
	}
}

func TestNewProjectInvalidClassFrameworkModules(t *testing.T) {
	const dir = "modules/" + testframework.PkgPath + "/"
	const projectConfig = "project main.actor App " + testframework.PkgPath + "\n"
	for _, tt := range []struct {
		name    string
		entries map[string]string
		want    string
	}{
		{name: "MissingModule", want: "failed to find module"},
		{name: "MissingDefinition", entries: map[string]string{dir + "module": testframework.PkgPath}, want: "gox.mod"},
		{
			name:    "InvalidSyntax",
			entries: map[string]string{dir + "module": testframework.PkgPath, dir + "gox.mod": "project\n"},
			want:    "usage: project",
		},
		{
			name:    "NoFrameworkDeclarations",
			entries: map[string]string{dir + "module": testframework.PkgPath, dir + "gox.mod": "xgo 1.7.5\n"},
			want:    "not a classfile module",
		},
		{
			name:    "InvalidAutoLambda",
			entries: map[string]string{dir + "module": testframework.PkgPath, dir + "gox.mod": projectConfig + "autolambda (\n\tonStart(\n)\n"},
			want:    "gox.mod:",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			archive := zip.NewWriter(&buf)
			for name, contents := range tt.entries {
				entry, err := archive.Create(name)
				require.NoError(t, err)
				_, err = io.WriteString(entry, contents)
				require.NoError(t, err)
			}
			require.NoError(t, archive.Close())
			data, err := pkgdata.New(buf.Bytes())
			require.NoError(t, err)
			_, _, _, err = NewProject(nil, Options{
				ClassFrameworkModules: []string{testframework.PkgPath},
				PkgData:               data,
			})
			require.ErrorContains(t, err, "failed to load class framework module")
			assert.ErrorContains(t, err, testframework.PkgPath)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

func TestNewProjectDefaults(t *testing.T) {
	project, data, _, err := NewProject(nil, Options{})
	require.NoError(t, err)
	assert.True(t, project.Module().IsClass("_test.gox"))
	assert.False(t, project.Module().IsClass(".spx"))
	packages, err := data.ListPkgs()
	require.NoError(t, err)
	assert.NotContains(t, packages, testframework.PkgPath)
	assert.NotContains(t, packages, "github.com/goplus/spx/v4")
}

func testPkgData(t *testing.T) *pkgdata.Data {
	t.Helper()
	data, err := pkgdata.New(testframework.NewPkgDataZip(t))
	require.NoError(t, err)
	return data
}

func TestNewProjectPkgDataIsolation(t *testing.T) {
	const pkgPath = "example.com/versioned"
	var projects []*xgo.Project
	var archives []*pkgdata.Data
	for _, version := range []string{"first", "second"} {
		pkg := gotypes.NewPackage(pkgPath, "versioned")
		pkg.Scope().Insert(gotypes.NewConst(token.NoPos, pkg, "Version", gotypes.Typ[gotypes.String], constant.MakeString(version)))
		pkg.MarkComplete()
		var buf bytes.Buffer
		writer := zip.NewWriter(&buf)
		export, err := writer.Create(pkgPath + ".pkgexport")
		require.NoError(t, err)
		require.NoError(t, gcexportdata.Write(export, token.NewFileSet(), pkg))
		doc, err := writer.Create(pkgPath + ".pkgdoc")
		require.NoError(t, err)
		require.NoError(t, json.NewEncoder(doc).Encode(pkgdoc.PkgDoc{Doc: version}))
		require.NoError(t, writer.Close())
		data, err := pkgdata.New(buf.Bytes())
		require.NoError(t, err)
		project, data, _, err := NewProject(nil, Options{PkgData: data})
		require.NoError(t, err)
		projects = append(projects, project)
		archives = append(archives, data)
	}
	// Defer imports and documentation reads until both instances exist.
	for i, version := range []string{"first", "second"} {
		pkg, err := projects[i].Importer.Import(pkgPath)
		require.NoError(t, err)
		value, ok := pkg.Scope().Lookup("Version").(*gotypes.Const)
		require.True(t, ok)
		assert.Equal(t, version, constant.StringVal(value.Val()))
		doc, err := archives[i].GetPkgDoc(pkgPath)
		require.NoError(t, err)
		assert.Equal(t, version, doc.Doc)
	}
}
