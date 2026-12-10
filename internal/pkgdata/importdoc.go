package pkgdata

import (
	"bufio"
	"bytes"
	"encoding/binary"
	gotypes "go/types"
	"io"
	"strings"
	"sync"

	"github.com/goplus/xgo/token"
	"golang.org/x/tools/go/gcexportdata"
)

// importDoc holds the declared name and documentation for an import candidate.
type importDoc struct {
	name   string
	detail string
}

// ImportDocumentation returns the name and documentation for an import candidate.
// It checks the selected export unless usable documentation comes from the
// embedded archive and the package has no custom overrides.
func (d *Data) ImportDocumentation(pkgPath string) (name, detail string) {
	cached, ok := d.importDocCache.Load(pkgPath)
	if !ok {
		load := sync.OnceValue(func() importDoc {
			return d.readImportDoc(pkgPath)
		})
		cached, _ = d.importDocCache.LoadOrStore(pkgPath, load)
	}
	doc := cached.(func() importDoc)()
	return doc.name, doc.detail
}

// readImportDoc combines the selected export's name with matching documentation.
func (d *Data) readImportDoc(pkgPath string) importDoc {
	doc, _ := d.GetPkgDoc(pkgPath)
	if doc == nil || doc.Path != "" && doc.Path != pkgPath {
		return importDoc{name: d.readExportName(pkgPath)}
	}
	if doc.Name == "_" || !token.IsIdentifier(doc.Name) {
		return importDoc{name: d.readExportName(pkgPath), detail: doc.Doc}
	}

	var customExport, customDoc bool
	if d.custom != nil {
		customExport = archiveFile(d.custom, pkgPath+pkgExportSuffix) != nil
		customDoc = archiveFile(d.custom, pkgPath+pkgDocSuffix) != nil
	}
	// The embedded exports and their documentation are generated together.
	if d.embeddedBase && !customExport && !customDoc {
		return importDoc{name: doc.Name, detail: doc.Doc}
	}

	name := d.readExportName(pkgPath)
	if name == doc.Name || name == "" && customExport == customDoc {
		return importDoc{name: doc.Name, detail: doc.Doc}
	}
	return importDoc{name: name}
}

// readExportName reads the declared name from the selected export.
func (d *Data) readExportName(pkgPath string) string {
	if pkgPath == gotypes.Unsafe.Path() {
		return gotypes.Unsafe.Name()
	}
	export, err := d.OpenExport(pkgPath)
	if err != nil {
		return ""
	}
	defer export.Close()

	const maxIndexedVersion = 3 // Generic methods.
	buffered := bufio.NewReaderSize(export, 2)
	var reader io.Reader = buffered
	if prefix, _ := buffered.Peek(2); len(prefix) == 2 && prefix[0] == 'i' && prefix[1] <= maxIndexedVersion {
		data, err := io.ReadAll(buffered)
		if err != nil {
			return ""
		}
		if name := indexedExportName(data[2:]); name != "" {
			return name
		}
		reader = bytes.NewReader(data)
	}

	// Exports not handled by the index reader use the standard decoder with isolated type state.
	imports := map[string]*gotypes.Package{"unsafe": gotypes.Unsafe}
	pkg, err := gcexportdata.Read(reader, token.NewFileSet(), imports, pkgPath)
	if err != nil {
		return ""
	}
	// The decoded name can share storage with the rest of the export data.
	return strings.Clone(pkg.Name())
}

// indexedExportName reads the local package's name from indexed export data,
// starting after the tag and version. The layout is documented in
// golang.org/x/tools/internal/gcimporter/iexport.go.
func indexedExportName(data []byte) string {
	stringSize, n := binary.Uvarint(data)
	if n <= 0 {
		return ""
	}
	data = data[n:]
	declSize, n := binary.Uvarint(data)
	if n <= 0 {
		return ""
	}
	data = data[n:]
	if stringSize > uint64(len(data)) || declSize > uint64(len(data))-stringSize {
		return ""
	}
	stringTable, index := data[:stringSize], data[stringSize+declSize:]

	count, n := binary.Uvarint(index)
	// Each package entry has at least four varints.
	if n <= 0 || count == 0 || count > uint64(len(index)-n)/4 {
		return ""
	}
	index = index[n:]
	pathOffset, n := binary.Uvarint(index)
	// The local package sorts first because the exporter writes its path as "".
	if n <= 0 || pathOffset >= stringSize || stringTable[pathOffset] != 0 {
		return ""
	}
	nameOffset, n := binary.Uvarint(index[n:])
	if n <= 0 || nameOffset >= stringSize {
		return ""
	}
	name := stringTable[nameOffset:]
	nameSize, n := binary.Uvarint(name)
	if n <= 0 || nameSize > uint64(len(name)-n) {
		return ""
	}
	return string(name[n : n+int(nameSize)])
}
