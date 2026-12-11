package pkgdata

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/json"
	gotypes "go/types"
	"io"
	"io/fs"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/pkgdoc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/gcexportdata"
)

func TestReadBuiltinMethodSource(t *testing.T) {
	const filename = "builtin_methods.xgo"
	const source = "package builtin\nfunc Len(s string) int { return s.len() }\n"
	for _, tt := range []struct {
		name    string
		archive []byte
		wantErr error
	}{
		{name: "Valid", archive: newPkgDataZip(t, map[string]string{filename: source})},
		{name: "MissingEntry", archive: newPkgDataZip(t, map[string]string{"fmt.pkgdoc": "{}"}), wantErr: fs.ErrNotExist},
		{name: "InvalidArchive", archive: []byte("invalid"), wantErr: zip.ErrFormat},
		{name: "UnreadableEntry", archive: unsupportedCompressionZip(t, filename), wantErr: zip.ErrAlgorithm},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readBuiltinMethodSource(tt.archive)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, source, got)
		})
	}

	t.Run("EmptyArchive", func(t *testing.T) {
		source, err := readBuiltinMethodSource(newPkgDataZip(t, nil))
		require.NoError(t, err)
		assert.Empty(t, source)
	})

	t.Run("EmptyEntry", func(t *testing.T) {
		archive := newPkgDataZip(t, map[string]string{filename: ""})
		source, err := readBuiltinMethodSource(archive)
		assert.ErrorContains(t, err, "empty builtin method source")
		assert.Empty(t, source)
	})
}

func TestDataListPkgs(t *testing.T) {
	for _, tt := range []struct {
		name     string
		embedded map[string]string
		custom   []byte
		want     []string
	}{
		{name: "Empty"},
		{
			name: "Embedded",
			embedded: map[string]string{
				"example.com/alpha.pkgexport": "export",
				"example.com/alpha.pkgdoc":    "{}",
				"example.com/docs.pkgdoc":     "{}",
				"README.txt":                  "ignored",
			},
			want: []string{"example.com/alpha"},
		},
		{
			name:   "CustomOnly",
			custom: newPkgDataZip(t, map[string]string{"example.com/beta.pkgexport": "export"}),
			want:   []string{"example.com/beta"},
		},
		{
			name: "MergeAndDeduplicate",
			embedded: map[string]string{
				"example.com/beta.pkgexport": "embedded",
				"example.com/zeta.pkgexport": "export",
			},
			custom: newPkgDataZip(t, map[string]string{
				"example.com/alpha.pkgexport": "export",
				"example.com/beta.pkgexport":  "custom",
			}),
			want: []string{"example.com/alpha", "example.com/beta", "example.com/zeta"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkgData, err := newData(newPkgDataZip(t, tt.embedded), tt.custom)
			require.NoError(t, err)
			pkgs, err := pkgData.ListPkgs()
			require.NoError(t, err)
			if len(tt.want) == 0 {
				assert.Empty(t, pkgs)
			} else {
				require.Equal(t, tt.want, pkgs)
				pkgs[0] = "modified"
				pkgs, err = pkgData.ListPkgs()
				require.NoError(t, err)
				assert.Equal(t, tt.want, pkgs)
			}
		})
	}
}

func TestDataOpenExport(t *testing.T) {
	const pkgPath = "example.com/sample"
	for _, tt := range []struct {
		name   string
		custom []byte
		want   string
	}{
		{name: "Embedded", want: "embedded export"},
		{name: "CustomOverridesEmbedded", custom: newPkgDataZip(t, map[string]string{pkgPath + ".pkgexport": "custom export"}), want: "custom export"},
		{name: "MissingCustomFallsBack", custom: newPkgDataZip(t, map[string]string{"example.com/other.pkgexport": "other export"}), want: "embedded export"},
		{name: "EmptyCustomFallsBack", custom: newPkgDataZip(t, nil), want: "embedded export"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkgData, err := newData(newPkgDataZip(t, map[string]string{pkgPath + ".pkgexport": "embedded export"}), tt.custom)
			require.NoError(t, err)
			rc, err := pkgData.OpenExport(pkgPath)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, rc.Close()) })
			data, err := io.ReadAll(rc)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(data))
		})
	}

	for _, tt := range []struct {
		name     string
		embedded []byte
		custom   []byte
		wantErr  error
		message  string
	}{
		{name: "Missing", embedded: newPkgDataZip(t, nil), custom: newPkgDataZip(t, nil), wantErr: fs.ErrNotExist, message: pkgPath},
		{
			name:     "UnsupportedBaseCompression",
			embedded: unsupportedCompressionZip(t, pkgPath+".pkgexport"), wantErr: zip.ErrAlgorithm,
		},
		{
			name:     "UnsupportedCompressionDoesNotFallBack",
			embedded: newPkgDataZip(t, map[string]string{pkgPath + ".pkgexport": "embedded export"}),
			custom:   unsupportedCompressionZip(t, pkgPath+".pkgexport"), wantErr: zip.ErrAlgorithm, message: "failed to open custom package export file",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkgData, err := newData(tt.embedded, tt.custom)
			require.NoError(t, err)
			rc, err := pkgData.OpenExport(pkgPath)
			require.ErrorIs(t, err, tt.wantErr)
			assert.ErrorContains(t, err, tt.message)
			assert.Nil(t, rc)
		})
	}
}

func TestDataGetPkgDoc(t *testing.T) {
	const pkgPath = "example.com/sample"
	embeddedDoc := &pkgdoc.PkgDoc{
		Path: pkgPath, Name: "sample", Doc: "Package sample provides test data.\n",
		Vars:   map[string]string{"Current": "Current holds the value.\n"},
		Consts: map[string]string{"Limit": "Limit bounds the value.\n"},
		Funcs:  map[string]string{"Read": "Read returns the value.\n"},
		Types: map[string]*pkgdoc.TypeDoc{"Value": {
			Doc:         "Value holds a number.\n",
			Fields:      map[string]string{"Number": "Number is the value.\n"},
			Methods:     map[string]string{"Get": "Get returns the number.\n"},
			EnumMembers: map[string]string{"First": "First is the initial value.\n"},
		}},
	}
	customDoc := &pkgdoc.PkgDoc{Path: pkgPath, Name: "sample", Doc: "Custom documentation.\n"}
	encodeDoc := func(doc *pkgdoc.PkgDoc) string {
		t.Helper()
		data, err := json.Marshal(doc)
		require.NoError(t, err)
		return string(data)
	}
	for _, tt := range []struct {
		name   string
		custom []byte
		want   *pkgdoc.PkgDoc
	}{
		{name: "Embedded", want: embeddedDoc},
		{name: "CustomOverridesEmbedded", custom: newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": encodeDoc(customDoc)}), want: customDoc},
		{name: "MissingCustomFallsBack", custom: newPkgDataZip(t, map[string]string{"example.com/other.pkgdoc": "{}"}), want: embeddedDoc},
		{
			name: "NullTypeDocumentation",
			custom: newPkgDataZip(t, map[string]string{
				pkgPath + ".pkgdoc": `{"Name":"sample","Types":{"Missing":null,"Value":{"Doc":"Value holds a number."}}}`,
			}),
			want: &pkgdoc.PkgDoc{
				Name:  "sample",
				Types: map[string]*pkgdoc.TypeDoc{"Value": {Doc: "Value holds a number."}},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkgData, err := newData(newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": encodeDoc(embeddedDoc)}), tt.custom)
			require.NoError(t, err)
			doc, err := pkgData.GetPkgDoc(pkgPath)
			require.NoError(t, err)
			assert.Equal(t, tt.want, doc)
			cachedDoc, err := pkgData.GetPkgDoc(pkgPath)
			require.NoError(t, err)
			assert.Same(t, doc, cachedDoc)
		})
	}

	for _, tt := range []struct {
		name     string
		embedded []byte
		custom   []byte
		wantErr  error
		message  string
	}{
		{name: "Missing", embedded: newPkgDataZip(t, nil), custom: newPkgDataZip(t, nil), wantErr: fs.ErrNotExist, message: pkgPath},
		{
			name:     "UnsupportedBaseCompression",
			embedded: unsupportedCompressionZip(t, pkgPath+".pkgdoc"), wantErr: zip.ErrAlgorithm, message: "failed to open doc file",
		},
		{
			name:     "InvalidBaseJSON",
			embedded: newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": "{"}), wantErr: io.ErrUnexpectedEOF, message: "failed to decode doc",
		},
		{
			name:     "InvalidJSONDoesNotFallBack",
			embedded: newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": encodeDoc(embeddedDoc)}),
			custom:   newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": "{"}), wantErr: io.ErrUnexpectedEOF, message: "failed to decode doc",
		},
		{
			name:     "InvalidChecksumDoesNotFallBack",
			embedded: newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": encodeDoc(embeddedDoc)}),
			custom:   invalidChecksumZip(t, pkgPath+".pkgdoc", encodeDoc(customDoc)),
			wantErr:  zip.ErrChecksum,
			message:  "failed to read doc file",
		},
		{
			name:     "MultipleDocsDoNotFallBack",
			embedded: newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": encodeDoc(embeddedDoc)}),
			custom:   newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": encodeDoc(customDoc) + "\n" + encodeDoc(embeddedDoc)}),
			message:  "unexpected data after doc",
		},
		{
			name:     "NullDocDoesNotFallBack",
			embedded: newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": encodeDoc(embeddedDoc)}),
			custom:   newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": "null"}),
			message:  "null doc",
		},
		{
			name:     "UnsupportedCompressionDoesNotFallBack",
			embedded: newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": encodeDoc(embeddedDoc)}),
			custom:   unsupportedCompressionZip(t, pkgPath+".pkgdoc"), wantErr: zip.ErrAlgorithm, message: "failed to open doc file",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkgData, err := newData(tt.embedded, tt.custom)
			require.NoError(t, err)
			for range 2 {
				doc, err := pkgData.GetPkgDoc(pkgPath)
				assert.ErrorContains(t, err, tt.message)
				if tt.wantErr != nil {
					assert.ErrorIs(t, err, tt.wantErr)
				}
				assert.Nil(t, doc)
			}
			_, cached := pkgData.pkgDocCache.Load(pkgPath)
			assert.Equal(t, tt.wantErr != fs.ErrNotExist, cached)
		})
	}
}

func TestDataImportDocumentation(t *testing.T) {
	const pkgPath = "example.com/versioned/v2"
	const exportFile, docFile = pkgPath + ".pkgexport", pkgPath + ".pkgdoc"
	export := func(name string) string {
		t.Helper()
		pkg := gotypes.NewPackage(pkgPath, name)
		pkg.MarkComplete()
		var buf bytes.Buffer
		require.NoError(t, gcexportdata.Write(&buf, token.NewFileSet(), pkg))
		return buf.String()
	}
	versioned := export("versioned")
	overridden := export("overridden")
	embedded := newPkgDataZip(t, map[string]string{
		exportFile: versioned,
		docFile:    `{"Name":"versioned","Doc":"Embedded synopsis."}`,
	})
	for _, tt := range []struct {
		name     string
		custom   map[string]string
		wantName string
		wantDoc  string
	}{
		{name: "Embedded", wantName: "versioned", wantDoc: "Embedded synopsis."},
		{
			name: "Custom",
			custom: map[string]string{
				exportFile: overridden,
				docFile:    `{"Name":"overridden","Doc":"Custom synopsis."}`,
			},
			wantName: "overridden", wantDoc: "Custom synopsis.",
		},
		{
			name: "StaleCustomDocumentation",
			custom: map[string]string{
				exportFile: overridden,
				docFile:    `{"Path":"example.com/versioned/v2","Name":"versioned","Doc":"Old synopsis."}`,
			},
			wantName: "overridden",
		},
		{name: "ExportOverride", custom: map[string]string{exportFile: overridden}, wantName: "overridden"},
		{
			name:     "ExportOverrideWithMatchingName",
			custom:   map[string]string{exportFile: versioned},
			wantName: "versioned", wantDoc: "Embedded synopsis.",
		},
		{
			name:     "DocumentationOverride",
			custom:   map[string]string{docFile: `{"Name":"versioned","Doc":"Custom synopsis."}`},
			wantName: "versioned", wantDoc: "Custom synopsis.",
		},
		{
			name:     "DocumentationOverrideWithDifferentName",
			custom:   map[string]string{docFile: `{"Name":"overridden","Doc":"Custom synopsis."}`},
			wantName: "versioned",
		},
		{
			name: "DocumentationWithDifferentPath",
			custom: map[string]string{
				exportFile: overridden,
				docFile:    `{"Path":"example.com/other","Name":"other","Doc":"Unrelated synopsis."}`,
			},
			wantName: "overridden",
		},
		{
			name: "DocumentationWithInvalidName",
			custom: map[string]string{
				exportFile: overridden,
				docFile:    `{"Path":"example.com/versioned/v2","Name":"bad name","Doc":"Custom synopsis."}`,
			},
			wantName: "overridden", wantDoc: "Custom synopsis.",
		},
		{name: "UnreadableExport", custom: map[string]string{exportFile: ""}},
		{
			name: "UnreadableExportWithMatchingDocumentation",
			custom: map[string]string{
				exportFile: "",
				docFile:    `{"Name":"overridden","Doc":"Custom synopsis."}`,
			},
			wantName: "overridden", wantDoc: "Custom synopsis.",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var custom []byte
			if tt.custom != nil {
				custom = newPkgDataZip(t, tt.custom)
			}
			data, err := newData(embedded, custom)
			require.NoError(t, err)
			for range 2 {
				doc, err := data.GetPkgDoc(pkgPath)
				if tt.wantDoc == "" {
					require.ErrorIs(t, err, fs.ErrNotExist)
					assert.Nil(t, doc)
				} else {
					require.NoError(t, err)
					require.NotNil(t, doc)
					assert.Equal(t, tt.wantDoc, doc.Doc)
				}
				name, detail := data.ImportDocumentation(pkgPath)
				assert.Equal(t, tt.wantName, name)
				assert.Equal(t, tt.wantDoc, detail)
			}
		})
	}

	t.Run("ExportNameOnDemand", func(t *testing.T) {
		data, err := newData(embedded, newPkgDataZip(t, map[string]string{
			docFile: `{"Doc":"Custom synopsis."}`,
		}))
		require.NoError(t, err)
		var exportReads int
		data.base.RegisterDecompressor(zip.Deflate, func(reader io.Reader) io.ReadCloser {
			exportReads++
			return flate.NewReader(reader)
		})
		doc, err := data.GetPkgDoc(pkgPath)
		require.NoError(t, err)
		require.NotNil(t, doc)
		assert.Equal(t, "Custom synopsis.", doc.Doc)
		assert.Zero(t, exportReads)
		for range 2 {
			name, detail := data.ImportDocumentation(pkgPath)
			assert.Equal(t, "versioned", name)
			assert.Equal(t, "Custom synopsis.", detail)
			assert.Equal(t, 1, exportReads)
		}
	})

	t.Run("WithoutDocumentation", func(t *testing.T) {
		data, err := New(newPkgDataZip(t, map[string]string{exportFile: versioned}))
		require.NoError(t, err)
		doc, err := data.GetPkgDoc(pkgPath)
		assert.ErrorIs(t, err, fs.ErrNotExist)
		assert.Nil(t, doc)
		_, cached := data.pkgDocCache.Load(pkgPath)
		assert.True(t, cached)

		name, detail := data.ImportDocumentation(pkgPath)
		assert.Equal(t, "versioned", name)
		assert.Empty(t, detail)
	})
}

func TestDataReadExportName(t *testing.T) {
	const pkgPath = "fmt"
	const exportFile = pkgPath + pkgExportSuffix
	const indexed = "i\x03\x05\x00" + "\x00\x03fmt" + "\x01\x00\x01\x00\x00"
	// An indexed export with an explicit package path uses the full decoder.
	const explicit = "i\x03\x0c\x00" + "\x03fmt\x07renamed" + "\x01\x00\x04\x00\x00"
	for _, tt := range []struct {
		name  string
		files map[string]string
		path  string
		want  string
	}{
		{name: "Indexed", files: map[string]string{exportFile: indexed}, path: pkgPath, want: "fmt"},
		{name: "ExplicitPackagePath", files: map[string]string{exportFile: explicit}, path: pkgPath, want: "renamed"},
		{name: "UnknownVersion", files: map[string]string{exportFile: "i\x7f" + indexed[2:]}, path: pkgPath},
		{name: "MissingExport", path: pkgPath},
		{name: "Unsafe", path: "unsafe", want: "unsafe"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data, err := New(newPkgDataZip(t, tt.files))
			require.NoError(t, err)
			assert.Equal(t, tt.want, data.readExportName(tt.path))
		})
	}

	t.Run("BadChecksum", func(t *testing.T) {
		data, err := New(invalidChecksumZip(t, exportFile, indexed))
		require.NoError(t, err)
		assert.Empty(t, data.readExportName(pkgPath))
	})
}

func TestIndexedExportName(t *testing.T) {
	t.Run("GeneratedWithDependency", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/versioned/v2", "versioned")
		dep := gotypes.NewPackage("example.com/dependency", "dependency")
		obj := gotypes.NewTypeName(token.NoPos, dep, "Value", nil)
		dep.Scope().Insert(obj)
		depType := gotypes.NewNamed(obj, gotypes.Typ[gotypes.Int], nil)
		pkg.Scope().Insert(gotypes.NewVar(token.NoPos, pkg, "Result", depType))

		var buf bytes.Buffer
		require.NoError(t, gcexportdata.Write(&buf, token.NewFileSet(), pkg))
		require.GreaterOrEqual(t, buf.Len(), 2)
		assert.Equal(t, pkg.Name(), indexedExportName(buf.Bytes()[2:]))
	})

	const (
		header      = "\x05\x00"
		stringTable = "\x00\x03pkg"
		index       = "\x01\x00\x01\x00\x00"
	)
	for _, tt := range []struct {
		name string
		data string
	}{
		{name: "TruncatedStringSize", data: "\x80"},
		{name: "TruncatedDeclarationSize", data: "\x05\x80"},
		{name: "TruncatedSections", data: "\x05\x01" + stringTable},
		{name: "EmptyIndex", data: header + stringTable + "\x00"},
		{name: "TruncatedIndex", data: header + stringTable + "\x01\x00\x01"},
		{name: "InvalidPathOffset", data: header + stringTable + "\x01\x05\x01\x00\x00"},
		{name: "InvalidNameOffset", data: header + stringTable + "\x01\x00\x05\x00\x00"},
		{name: "TruncatedPackageName", data: header + "\x00\x04pkg" + index},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Empty(t, indexedExportName([]byte(tt.data)))
		})
	}
}

func newPkgDataZip(t testing.TB, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = io.WriteString(w, files[name])
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func unsupportedCompressionZip(t *testing.T, name string) []byte {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, err := zw.CreateRaw(&zip.FileHeader{Name: name, Method: 0xffff})
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func invalidChecksumZip(t *testing.T, name, content string) []byte {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateRaw(&zip.FileHeader{
		Name:               name,
		Method:             zip.Store,
		CRC32:              1,
		CompressedSize64:   uint64(len(content)),
		UncompressedSize64: uint64(len(content)),
	})
	require.NoError(t, err)
	_, err = io.WriteString(w, content)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestNew(t *testing.T) {
	const pkgPath = "example.com/sample"
	var instances []*Data
	for _, name := range []string{"first", "second"} {
		archive := newPkgDataZip(t, map[string]string{
			pkgPath + ".pkgexport": name,
			pkgPath + ".pkgdoc":    `{"Doc":"` + name + `"}`,
		})
		data, err := New(archive)
		require.NoError(t, err)
		clear(archive)
		instances = append(instances, data)
	}
	for i, name := range []string{"first", "second"} {
		data := instances[i]
		doc, err := data.GetPkgDoc(pkgPath)
		require.NoError(t, err)
		assert.Equal(t, name, doc.Doc)
		rc, err := data.OpenExport(pkgPath)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, rc.Close()) })
		content, err := io.ReadAll(rc)
		require.NoError(t, err)
		assert.Equal(t, name, string(content))
	}
	invalid, err := New([]byte("invalid"))
	assert.ErrorIs(t, err, zip.ErrFormat)
	assert.ErrorContains(t, err, "failed to read base package archive")
	assert.Nil(t, invalid)
	empty, err := New(newPkgDataZip(t, nil))
	require.NoError(t, err)
	packages, err := empty.ListPkgs()
	require.NoError(t, err)
	assert.Empty(t, packages)
}

func TestNewWithEmbedded(t *testing.T) {
	const pkgPath = "example.com/sample"
	archive := newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": `{"Doc":"custom"}`})
	data, err := NewWithEmbedded(archive)
	require.NoError(t, err)
	clear(archive)
	doc, err := data.GetPkgDoc(pkgPath)
	require.NoError(t, err)
	assert.Equal(t, "custom", doc.Doc)
	embedded, err := NewWithEmbedded(nil)
	require.NoError(t, err)
	_, err = embedded.GetPkgDoc(pkgPath)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	invalid, err := NewWithEmbedded([]byte("invalid"))
	assert.ErrorIs(t, err, zip.ErrFormat)
	assert.ErrorContains(t, err, "failed to read custom package archive")
	assert.Nil(t, invalid)
}

func TestDataConcurrentAccess(t *testing.T) {
	const pkgPath = "example.com/sample"
	data, err := newData(
		newPkgDataZip(t, map[string]string{pkgPath + ".pkgexport": "export"}),
		newPkgDataZip(t, map[string]string{pkgPath + ".pkgdoc": `{"Doc":"documentation"}`}),
	)
	require.NoError(t, err)
	var docReads atomic.Int32
	data.custom.RegisterDecompressor(zip.Deflate, func(reader io.Reader) io.ReadCloser {
		docReads.Add(1)
		return flate.NewReader(reader)
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				packages, err := data.ListPkgs()
				assert.NoError(t, err)
				assert.Equal(t, []string{pkgPath}, packages)
				clear(packages)
				rc, err := data.OpenExport(pkgPath)
				if !assert.NoError(t, err) {
					return
				}
				content, err := io.ReadAll(rc)
				assert.NoError(t, err)
				assert.NoError(t, rc.Close())
				assert.Equal(t, "export", string(content))
				doc, err := data.GetPkgDoc(pkgPath)
				if !assert.NoError(t, err) {
					return
				}
				assert.Equal(t, "documentation", doc.Doc)
				name, detail := data.ImportDocumentation(pkgPath)
				assert.Empty(t, name)
				assert.Equal(t, "documentation", detail)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, int32(1), docReads.Load())
}
