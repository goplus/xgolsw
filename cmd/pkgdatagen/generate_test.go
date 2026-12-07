package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	gotypes "go/types"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/testframework"
	"github.com/goplus/xgolsw/pkgdoc"
	"github.com/goplus/xgolsw/xgo/xgoutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/module"
	"golang.org/x/tools/go/gcexportdata"
)

func TestGenerateModuleData(t *testing.T) {
	const modPath = "example.com/framework/v2"
	const goxMod = "project main.actor App " + modPath + "\nclass -embed *.actor Item\n"
	t.Chdir(t.TempDir())
	t.Setenv("GOFLAGS", "")
	require.NoError(t, os.MkdirAll("framework/work", 0o755))
	for name, contents := range map[string]string{
		"go.mod": "module example.com/host\n\ngo 1.26.0\n" +
			"require " + modPath + " v2.0.0\nreplace " + modPath + " => ./framework\n",
		"main.go":                "package main\n\nimport (\n_ \"" + modPath + "\"\n_ \"" + modPath + "/work\"\n)\n",
		"framework/go.mod":       "module " + modPath + "\n\ngo 1.26.0\n",
		"framework/gox.mod":      goxMod,
		"framework/framework.go": "package framework\ntype App struct{}\ntype Item struct{}\n",
		"framework/work/work.go": "package work\nconst Value = 1\n",
	} {
		require.NoError(t, os.WriteFile(name, []byte(contents), 0o644))
	}

	checkArchive := func(t *testing.T) {
		t.Helper()
		output := filepath.Join(t.TempDir(), "pkgdata.zip")
		require.NoError(t, generate([]string{modPath + "/work", modPath}, output))
		zr, err := zip.OpenReader(output)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, zr.Close()) })
		require.Len(t, zr.File, 6)
		assert.Equal(t, modPath+"\n", string(readGeneratedFile(t, zr, "modules/"+modPath+"/module")))
		assert.Equal(t, goxMod, string(readGeneratedFile(t, zr, "modules/"+modPath+"/gox.mod")))
	}

	t.Run("Module", checkArchive)

	t.Run("Vendor", func(t *testing.T) {
		_, err := execGo("mod", "vendor")
		require.NoError(t, err)
		t.Setenv("GOFLAGS", "-mod=vendor")
		checkArchive(t)
	})
}

func TestVendoredModuleDir(t *testing.T) {
	const modulePath = "example.com/framework/v2"
	root := filepath.Join(t.TempDir(), "vendor", filepath.FromSlash(modulePath))
	for _, tt := range []struct {
		name    string
		pkgPath string
		pkgDir  string
		want    string
	}{
		{name: "ModuleRoot", pkgPath: modulePath, pkgDir: root, want: root},
		{name: "NestedPackage", pkgPath: modulePath + "/work/actor", pkgDir: filepath.Join(root, "work", "actor"), want: root},
		{name: "DifferentModule", pkgPath: modulePath + "extra/work", pkgDir: root},
		{name: "MissingPackageDirectory", pkgPath: modulePath + "/work"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, vendoredModuleDir(modulePath, tt.pkgPath, tt.pkgDir))
		})
	}
}

func TestWriteModuleData(t *testing.T) {
	const modPath = "example.com/framework"
	root := t.TempDir()
	const goxMod = "project main.actor App " + modPath + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "gox.mod"), []byte(goxMod), 0o644))
	for _, tt := range []struct {
		name       string
		info       goListModule
		wantOrigin string
		wantGoxMod string
	}{
		{
			name: "VersionedReplacement",
			info: goListModule{
				Path:    modPath,
				Version: "v1.0.0",
				Dir:     root,
				Replace: &module.Version{Path: "example.com/fork", Version: "v1.1.0"},
			},
			wantOrigin: "example.com/fork@v1.1.0\n",
			wantGoxMod: goxMod,
		},
		{
			name:       "WithoutSourceDirectory",
			info:       goListModule{Path: modPath, Version: "v1.0.0"},
			wantOrigin: modPath + "@v1.0.0\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			writer := zip.NewWriter(&buf)
			require.NoError(t, writeModuleData(writer, &tt.info))
			require.NoError(t, writer.Close())

			archive, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
			require.NoError(t, err)
			origin, err := fs.ReadFile(archive, "modules/"+modPath+"/module")
			require.NoError(t, err)
			assert.Equal(t, tt.wantOrigin, string(origin))
			contents, err := fs.ReadFile(archive, "modules/"+modPath+"/gox.mod")
			if tt.wantGoxMod == "" {
				assert.ErrorIs(t, err, fs.ErrNotExist)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.wantGoxMod, string(contents))
			}
		})
	}
}

func TestGenerate(t *testing.T) {
	for _, tt := range []struct {
		name    string
		pkgName string
		pkgArg  string
		goFlags string
		mode    string
	}{
		{name: "VersionedPackage", pkgName: "fixture", mode: "default"},
		{name: "DifferentPackageName", pkgName: "sample", mode: "default"},
		{name: "CustomBuildTags", pkgName: "fixture", goFlags: "-tags=custom_backend", mode: "custom"},
		{name: "RelativePackage", pkgName: "fixture", pkgArg: ".", mode: "default"},
		{name: "SinglePackagePattern", pkgName: "fixture", pkgArg: "./...", mode: "default"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const pkgPath = "example.com/fixture/v2"
			t.Chdir(t.TempDir())
			t.Setenv("CGO_ENABLED", "1")
			t.Setenv("GOFLAGS", tt.goFlags)
			require.NoError(t, os.WriteFile("go.mod", []byte("module "+pkgPath+"\n\ngo 1.26.0\n"), 0o644))
			for name, source := range map[string]string{
				"fixture.go": "// Package " + tt.pkgName + " provides fixture values.\npackage " + tt.pkgName + `

// Limit bounds the number of records.
//xgols:notRecommended
const Limit = 7

// Current holds the active record.
//xgols:notRecommended
var Current Record

// Record holds a number.
//xgols:notRecommended
type Record struct {
    // Number is the stored number.
    //xgols:notRecommended
    Number int
}

// Double returns twice the stored number.
//xgols:notRecommended
func (r Record) Double() int { return r.Number * 2 }

// Add returns the sum of its arguments.
//xgols:notRecommended
func Add(left, right int) int { return left + right }
`,
				"platform_js.go":    "package " + tt.pkgName + "\n\n// WasmOnly belongs to the browser build.\nconst WasmOnly = true\n",
				"platform_linux.go": "package " + tt.pkgName + "\n\n// NativeOnly belongs to the native build.\nconst NativeOnly = true\n",
				"platform_cgo.go":   "//go:build cgo\n\npackage " + tt.pkgName + "\n\nconst CgoOnly = true\n",
				"fixture_test.go":   "package " + tt.pkgName + "\n\n// TestOnly belongs to the tests.\nconst TestOnly = true\n",
				"backend_default.go": "//go:build !custom_backend\n\npackage " + tt.pkgName + `

// Mode selects the default backend.
const Mode = "default"

// Backend describes the default backend.
func (r Record) Backend() string { return Mode }
`,
				"backend_custom.go": "//go:build custom_backend\n\npackage " + tt.pkgName + `

// Mode selects the custom backend.
const Mode = "custom"

// Backend describes the custom backend.
func (r Record) Backend() string { return Mode }
`,
			} {
				require.NoError(t, os.WriteFile(name, []byte(source), 0o644))
			}
			outputFile := "pkgdata.zip"
			pkgArg := tt.pkgArg
			if pkgArg == "" {
				pkgArg = pkgPath
			}
			require.NoError(t, generate([]string{pkgArg}, outputFile))
			zr, err := zip.OpenReader(outputFile)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, zr.Close()) })
			require.Len(t, zr.File, 3)
			assert.Equal(t, pkgPath+"\n", string(readGeneratedFile(t, zr, "modules/"+pkgPath+"/module")))

			data := readGeneratedFile(t, zr, pkgPath+".pkgexport")
			pkg, err := gcexportdata.Read(bytes.NewReader(data), token.NewFileSet(), make(map[string]*gotypes.Package), pkgPath)
			require.NoError(t, err)
			assert.True(t, pkg.Complete())
			assert.Equal(t, tt.pkgName, pkg.Name())
			assert.Equal(t, pkgPath, pkg.Path())
			assert.Equal(t, []string{"Add", "Current", "Limit", "Mode", "Record", "WasmOnly"}, pkg.Scope().Names())
			mode, ok := pkg.Scope().Lookup("Mode").(*gotypes.Const)
			require.True(t, ok)
			assert.Equal(t, `"`+tt.mode+`"`, mode.Val().ExactString())
			limit, ok := pkg.Scope().Lookup("Limit").(*gotypes.Const)
			require.True(t, ok)
			assert.Equal(t, "7", limit.Val().ExactString())
			add, ok := pkg.Scope().Lookup("Add").(*gotypes.Func)
			require.True(t, ok)
			require.Equal(t, 2, add.Signature().Params().Len())
			assert.Equal(t, "left", add.Signature().Params().At(0).Name())
			assert.Equal(t, gotypes.Typ[gotypes.Int], add.Signature().Params().At(0).Type())

			var doc pkgdoc.PkgDoc
			require.NoError(t, json.Unmarshal(readGeneratedFile(t, zr, pkgPath+".pkgdoc"), &doc))
			assert.Equal(t, pkgdoc.PkgDoc{
				Path: pkgPath, Name: tt.pkgName, Doc: "Package " + tt.pkgName + " provides fixture values.\n",
				Vars: map[string]string{"Current": "Current holds the active record.\n"},
				Consts: map[string]string{
					"Limit":    "Limit bounds the number of records.\n",
					"Mode":     "Mode selects the " + tt.mode + " backend.\n",
					"WasmOnly": "WasmOnly belongs to the browser build.\n",
				},
				Funcs: map[string]string{"Add": "Add returns the sum of its arguments.\n"},
				Types: map[string]*pkgdoc.TypeDoc{"Record": {
					Doc:    "Record holds a number.\n",
					Fields: map[string]string{"Number": "Number is the stored number.\n"},
					Methods: map[string]string{
						"Double":  "Double returns twice the stored number.\n",
						"Backend": "Backend describes the " + tt.mode + " backend.\n",
					},
				}},
				Declarations: map[string]pkgdoc.DeclarationMetadata{
					"Limit":         {NotRecommended: true},
					"Current":       {NotRecommended: true},
					"Record":        {NotRecommended: true},
					"Record.Number": {NotRecommended: true},
					"Record.Double": {NotRecommended: true},
					"Add":           {NotRecommended: true},
				},
			}, doc)
			assert.True(t, doc.ObjectMetadata(add).NotRecommended)
			assert.True(t, doc.ObjectMetadata(limit).NotRecommended)
			record := generatedNamedType(t, pkg, "Record")
			field, _, _ := gotypes.LookupFieldOrMethod(record, false, pkg, "Number")
			require.NotNil(t, field)
			assert.True(t, doc.ObjectMetadata(field).NotRecommended)
			method, _, _ := gotypes.LookupFieldOrMethod(record, false, pkg, "Double")
			require.NotNil(t, method)
			assert.True(t, doc.ObjectMetadata(method).NotRecommended)
		})
	}

	t.Run("ClassFramework", func(t *testing.T) {
		source, err := os.ReadFile(filepath.Join("..", "..", "internal", "testframework", "testdata", "framework.go"))
		require.NoError(t, err)
		t.Chdir(t.TempDir())
		require.NoError(t, os.WriteFile("go.mod", []byte("module "+testframework.PkgPath+"\n\ngo 1.26.0\n"), 0o644))
		require.NoError(t, os.WriteFile("framework.go", source, 0o644))
		require.NoError(t, generate([]string{testframework.PkgPath}, "pkgdata.zip"))
		zr, err := zip.OpenReader("pkgdata.zip")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, zr.Close()) })
		require.Len(t, zr.File, 3)
		assert.Equal(t, testframework.PkgPath+"\n", string(readGeneratedFile(t, zr, "modules/"+testframework.PkgPath+"/module")))

		data := readGeneratedFile(t, zr, testframework.PkgPath+".pkgexport")
		pkg, err := gcexportdata.Read(bytes.NewReader(data), token.NewFileSet(), make(map[string]*gotypes.Package), testframework.PkgPath)
		require.NoError(t, err)
		assert.True(t, pkg.Complete())
		assert.Equal(t, testframework.PkgPath, pkg.Path())
		assert.Equal(t, "framework", pkg.Name())
		assert.True(t, xgoutil.IsMarkedAsXGoPackage(pkg))

		var doc pkgdoc.PkgDoc
		require.NoError(t, json.Unmarshal(readGeneratedFile(t, zr, testframework.PkgPath+".pkgdoc"), &doc))
		assert.Equal(t, testframework.PkgPath, doc.Path)
		assert.Equal(t, "framework", doc.Name)
		appDoc, itemDoc := doc.Types["App"], doc.Types["Item"]
		require.NotNil(t, appDoc)
		require.NotNil(t, itemDoc)
		assert.Equal(t, "App is the project base class.\n", appDoc.Doc)
		assert.Equal(t, "Item is the work base class.\n", itemDoc.Doc)
		assert.Equal(t, "Value stores the work item's value.\n", itemDoc.Fields["Value"])

		app := generatedNamedType(t, pkg, "App")
		item := generatedNamedType(t, pkg, "Item")
		itemStruct, ok := item.Underlying().(*gotypes.Struct)
		require.True(t, ok)
		require.Equal(t, 1, itemStruct.NumFields())
		assert.Equal(t, "Value", itemStruct.Field(0).Name())
		assert.Equal(t, gotypes.Typ[gotypes.Int], itemStruct.Field(0).Type())

		for _, tt := range []struct {
			name string
			arg  gotypes.Type
			doc  string
		}{
			{name: "Measure__0", arg: gotypes.Typ[gotypes.Int], doc: "Measure__0 is the integer overload of Measure.\n"},
			{name: "Measure__1", arg: gotypes.Typ[gotypes.String], doc: "Measure__1 is the string overload of Measure.\n"},
		} {
			obj, _, _ := gotypes.LookupFieldOrMethod(gotypes.NewPointer(app), false, pkg, tt.name)
			method, ok := obj.(*gotypes.Func)
			require.True(t, ok, tt.name)
			sig := method.Signature()
			require.NotNil(t, sig.Recv())
			assert.True(t, gotypes.Identical(gotypes.NewPointer(app), sig.Recv().Type()))
			require.Equal(t, 1, sig.Params().Len())
			assert.Equal(t, "value", sig.Params().At(0).Name())
			assert.Equal(t, tt.arg, sig.Params().At(0).Type())
			require.Equal(t, 1, sig.Results().Len())
			assert.Equal(t, gotypes.Typ[gotypes.Int], sig.Results().At(0).Type())
			assert.Equal(t, tt.doc, appDoc.Methods[tt.name])
		}

		create, ok := pkg.Scope().Lookup("XGot_App_XGox_Create").(*gotypes.Func)
		require.True(t, ok)
		createSig := create.Signature()
		require.Equal(t, 1, createSig.TypeParams().Len())
		require.Equal(t, 2, createSig.Params().Len())
		assert.True(t, gotypes.Identical(gotypes.NewPointer(app), createSig.Params().At(0).Type()))
		assert.Equal(t, "name", createSig.Params().At(1).Name())
		assert.Equal(t, gotypes.Typ[gotypes.String], createSig.Params().At(1).Type())
		require.Equal(t, 1, createSig.Results().Len())
		result, ok := createSig.Results().At(0).Type().(*gotypes.Pointer)
		require.True(t, ok)
		assert.Same(t, createSig.TypeParams().At(0), result.Elem())
		assert.True(t, gotypes.Identical(gotypes.Universe.Lookup("any").Type(), createSig.TypeParams().At(0).Constraint()))
		assert.Equal(t, "XGot_App_XGox_Create provides a method with an explicit type argument.\n", appDoc.Methods["Create"])
		assert.NotContains(t, appDoc.Methods, "XGox_Create")

		entry, ok := pkg.Scope().Lookup("XGot_App_Main").(*gotypes.Func)
		require.True(t, ok)
		entrySig := entry.Signature()
		require.Equal(t, 2, entrySig.Params().Len())
		assert.True(t, entrySig.Variadic())
		appConstraint, ok := entrySig.Params().At(0).Type().(*gotypes.Interface)
		require.True(t, ok)
		require.Equal(t, 1, appConstraint.NumMethods())
		assert.Equal(t, "initApp", appConstraint.Method(0).Name())
		assert.Same(t, pkg, appConstraint.Method(0).Pkg())
		assert.True(t, gotypes.Implements(gotypes.NewPointer(app), appConstraint))
		items, ok := entrySig.Params().At(1).Type().(*gotypes.Slice)
		require.True(t, ok)
		itemConstraint, ok := items.Elem().(*gotypes.Interface)
		require.True(t, ok)
		require.Equal(t, 1, itemConstraint.NumMethods())
		assert.Equal(t, "Main", itemConstraint.Method(0).Name())
		assert.True(t, gotypes.Implements(gotypes.NewPointer(item), itemConstraint))
		assert.Equal(t, "XGot_App_Main receives the generated project and work classes.\n", appDoc.Methods["Main"])
		assert.Equal(t, "Main is the work entry point.\n", itemDoc.Methods["Main"])
	})

	t.Run("Builtin", func(t *testing.T) {
		outputFile := filepath.Join(t.TempDir(), "pkgdata.zip")
		require.NoError(t, generate([]string{"builtin"}, outputFile))
		zr, err := zip.OpenReader(outputFile)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, zr.Close()) })
		require.Len(t, zr.File, 1)
		var doc pkgdoc.PkgDoc
		require.NoError(t, json.Unmarshal(readGeneratedFile(t, zr, "builtin.pkgdoc"), &doc))
		assert.Equal(t, "builtin", doc.Path)
		assert.Equal(t, "builtin", doc.Name)
		assert.NotEmpty(t, doc.Funcs["len"])
		assert.NotEmpty(t, doc.Consts["true"])
		require.Contains(t, doc.Types, "int")
		assert.NotEmpty(t, doc.Types["int"].Doc)
	})

	t.Run("PackageWithoutExports", func(t *testing.T) {
		outputFile := filepath.Join(t.TempDir(), "pkgdata.zip")
		require.NoError(t, generate([]string{"unsafe", "fmt"}, outputFile))
		zr, err := zip.OpenReader(outputFile)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, zr.Close()) })
		require.Len(t, zr.File, 2)
		assert.ElementsMatch(t, []string{"fmt.pkgexport", "fmt.pkgdoc"}, []string{zr.File[0].Name, zr.File[1].Name})
	})

	t.Run("Empty", func(t *testing.T) {
		outputFile := filepath.Join(t.TempDir(), "pkgdata.zip")
		require.NoError(t, generate(nil, outputFile))
		zr, err := zip.OpenReader(outputFile)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, zr.Close()) })
		assert.Empty(t, zr.File)
	})

	t.Run("UnreadableModuleConfiguration", func(t *testing.T) {
		t.Chdir(t.TempDir())
		require.NoError(t, os.WriteFile("go.mod", []byte("module example.com/unreadable\n\ngo 1.26.0\n"), 0o644))
		require.NoError(t, os.WriteFile("fixture.go", []byte("package unreadable\nconst Value = 1\n"), 0o644))
		require.NoError(t, os.Mkdir("gox.mod", 0o755))

		err := generate([]string{"."}, "pkgdata.zip")
		require.ErrorContains(t, err, "failed to archive module \"example.com/unreadable\"")
		var pathErr *fs.PathError
		require.ErrorAs(t, err, &pathErr)
		assert.Equal(t, "gox.mod", filepath.Base(pathErr.Path))
		assert.NoFileExists(t, "pkgdata.zip")
	})

	t.Run("MissingOutputDirectory", func(t *testing.T) {
		outputFile := filepath.Join(t.TempDir(), "missing", "pkgdata.zip")
		assert.ErrorIs(t, generate(nil, outputFile), fs.ErrNotExist)
	})

	for _, tt := range []struct {
		name     string
		filename string
	}{
		{name: "MissingPackage"},
		{name: "UnsupportedPlatform", filename: "fixture_linux.go"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const pkgPath = "example.com/fixture"
			t.Chdir(t.TempDir())
			require.NoError(t, os.WriteFile("go.mod", []byte("module "+pkgPath+"\n\ngo 1.26.0\n"), 0o644))
			if tt.filename != "" {
				require.NoError(t, os.WriteFile(tt.filename, []byte(`package fixture
const Value = 1
`), 0o644))
			}
			const original = "previous package data"
			require.NoError(t, os.WriteFile("pkgdata.zip", []byte(original), 0o644))
			err := generate([]string{"builtin", pkgPath}, "pkgdata.zip")
			assert.ErrorContains(t, err, "failed to load package \""+pkgPath+"\"")
			data, err := os.ReadFile("pkgdata.zip")
			require.NoError(t, err)
			assert.Equal(t, original, string(data))
		})
	}

	t.Run("InvalidPackage", func(t *testing.T) {
		const pkgPath = "example.com/invalid"
		t.Chdir(t.TempDir())
		require.NoError(t, os.WriteFile("go.mod", []byte("module "+pkgPath+"\n\ngo 1.26.0\n"), 0o644))
		require.NoError(t, os.WriteFile("invalid.go", []byte(`package invalid
const Value int = "invalid"
`), 0o644))
		err := generate([]string{pkgPath}, "pkgdata.zip")
		require.ErrorContains(t, err, "failed to execute go command")
		assert.ErrorContains(t, err, "cannot use")
		assert.NoFileExists(t, "pkgdata.zip")
	})

	t.Run("PackagePattern", func(t *testing.T) {
		t.Chdir(t.TempDir())
		require.NoError(t, os.WriteFile("go.mod", []byte(`module example.com/fixture

go 1.26.0
`), 0o644))
		require.NoError(t, os.WriteFile("fixture.go", []byte(`package fixture
const Value = 1
`), 0o644))
		require.NoError(t, os.Mkdir("child", 0o755))
		require.NoError(t, os.WriteFile("child/child.go", []byte(`package child
const Value = 2
`), 0o644))
		const original = "previous package data"
		require.NoError(t, os.WriteFile("pkgdata.zip", []byte(original), 0o644))
		err := generate([]string{"./..."}, "pkgdata.zip")
		require.EqualError(t, err, "package \"./...\" matches multiple packages: specify each package separately")
		data, err := os.ReadFile("pkgdata.zip")
		require.NoError(t, err)
		assert.Equal(t, original, string(data))
	})
}

func generatedNamedType(t *testing.T, pkg *gotypes.Package, name string) *gotypes.Named {
	t.Helper()

	obj, ok := pkg.Scope().Lookup(name).(*gotypes.TypeName)
	require.True(t, ok, name)
	named, ok := obj.Type().(*gotypes.Named)
	require.True(t, ok, name)
	return named
}

func readGeneratedFile(t *testing.T, zr *zip.ReadCloser, name string) []byte {
	t.Helper()

	rc, err := zr.Open(name)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, rc.Close()) })
	data, err := io.ReadAll(rc)
	require.NoError(t, err)
	return data
}
