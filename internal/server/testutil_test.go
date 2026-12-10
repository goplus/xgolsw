package server

import (
	"fmt"
	gotypes "go/types"
	"io/fs"
	"runtime"
	"testing"

	"github.com/goplus/mod/modload"
	"github.com/goplus/mod/xgomod"
	"github.com/goplus/xgolsw/internal"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/internal/testframework"
	"github.com/goplus/xgolsw/pkgdoc"
	"github.com/goplus/xgolsw/xgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testImporterFunc func(string) (*gotypes.Package, error)

func (f testImporterFunc) Import(pkgPath string) (*gotypes.Package, error) {
	return f(pkgPath)
}

type testServerFactory func(testing.TB, map[string][]byte) *Server

func testPackageImporter(t testing.TB, base gotypes.Importer) gotypes.Importer {
	t.Helper()

	if runtime.GOOS != "js" {
		return base
	}
	// WebAssembly cannot run go list to load export data.
	data, err := pkgdata.NewWithEmbedded(nil)
	require.NoError(t, err)
	embedded := internal.NewImporter(data.OpenExport)
	return testImporterFunc(func(path string) (*gotypes.Package, error) {
		if path == testframework.PkgPath || testframework.IsSpxPath(path) {
			return base.Import(path)
		}
		return embedded.Import(path)
	})
}

func requireNoDiagnostics(t testing.TB, s *Server) {
	t.Helper()

	result, err := s.diagnosticsAt(s.syncProject())
	require.NoError(t, err)
	for uri, diagnostics := range result.diagnostics {
		require.Empty(t, diagnostics, "%s", uri)
	}
}

func newTestServer(t testing.TB, files map[string][]byte) *Server {
	t.Helper()

	proj := xgo.NewProject(nil, newFileMap(files), xgo.FeatAll)
	proj.PkgPath = "main"
	proj.SetModule(newTestModule(t, testframework.NewBaseModule(t).Module))
	proj.Importer = testPackageImporter(t, testframework.NewBaseImporter(t, proj.Fset))
	s := New(proj, newMockReplier(), fileMapGetter(files), &MockScheduler{}, nil, nil)
	s.listPkgs = func() ([]string, error) { return nil, nil }
	s.lookupPkgDoc = func(pkgPath string) (*pkgdoc.PkgDoc, error) {
		t.Helper()

		if err := checkNonSpxDocumentation(t, pkgPath); err != nil {
			return nil, err
		}
		return nil, fs.ErrNotExist
	}
	s.lookupImportDoc = func(pkgPath string) (name, detail string) {
		checkNonSpxDocumentation(t, pkgPath)
		return "", ""
	}
	return s
}

func newFrameworkTestServer(t testing.TB, files map[string][]byte) *Server {
	t.Helper()

	return newFrameworkTestServerWithModule(t, files, testframework.NewModule(t))
}

func newFrameworkTestServerWithSpxExtension(t testing.TB, files map[string][]byte) *Server {
	t.Helper()

	mod := testframework.NewModule(t)
	framework := mod.Opt.Projects[0]
	framework.Ext = ".spx"
	framework.FullExt = "main.spx"
	framework.Works[0].Ext = ".spx"
	require.NoError(t, mod.ImportClasses())
	return newFrameworkTestServerWithModule(t, files, mod)
}

func newFrameworkTestServerWithModule(t testing.TB, files map[string][]byte, mod *xgomod.Module) *Server {
	t.Helper()

	proj := xgo.NewProject(nil, newFileMap(files), xgo.FeatAll)
	proj.PkgPath = "main"
	proj.SetModule(newTestModule(t, mod.Module))
	proj.Importer = testPackageImporter(t, testframework.NewImporter(t, proj.Fset))
	frameworkDoc := testframework.NewPkgDoc(t)
	s := New(proj, newMockReplier(), fileMapGetter(files), &MockScheduler{}, nil, nil)
	s.listPkgs = func() ([]string, error) { return []string{testframework.PkgPath}, nil }
	s.lookupPkgDoc = func(pkgPath string) (*pkgdoc.PkgDoc, error) {
		t.Helper()

		if err := checkNonSpxDocumentation(t, pkgPath); err != nil {
			return nil, err
		}
		if pkgPath == testframework.PkgPath {
			return frameworkDoc, nil
		}
		return nil, fs.ErrNotExist
	}
	s.lookupImportDoc = func(pkgPath string) (name, detail string) {
		if checkNonSpxDocumentation(t, pkgPath) == nil && pkgPath == testframework.PkgPath {
			return frameworkDoc.Name, frameworkDoc.Doc
		}
		return "", ""
	}
	return s
}

func newTestModule(t testing.TB, config modload.Module) *xgo.Module {
	t.Helper()

	mod, err := xgo.NewModule(config)
	require.NoError(t, err)
	return mod
}

func checkNonSpxDocumentation(t testing.TB, pkgPath string) error {
	t.Helper()

	if testframework.IsSpxPath(pkgPath) {
		err := fmt.Errorf("unexpected spx documentation lookup: %s", pkgPath)
		assert.Fail(t, err.Error())
		return err
	}
	return nil
}

func newFileMap(files map[string][]byte) map[string]*xgo.File {
	fileMap := make(map[string]*xgo.File)
	for k, v := range files {
		fileMap[k] = &xgo.File{Content: v}
	}
	return fileMap
}

func requireValueAs[T any](t *testing.T, value any) T {
	t.Helper()

	typed, ok := value.(T)
	require.True(t, ok)
	return typed
}

func fileMapGetter(files map[string][]byte) func() map[string]*xgo.File {
	return func() map[string]*xgo.File {
		return newFileMap(files)
	}
}
