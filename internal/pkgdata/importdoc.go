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
	"github.com/goplus/xgolsw/pkgdoc"
	"golang.org/x/tools/go/gcexportdata"
)

// packageDocumentation holds verified package metadata or its read error.
type packageDocumentation struct {
	name string
	doc  *pkgdoc.PkgDoc
	err  error

	// needsExportName indicates that callers needing the package name must read it from the export.
	needsExportName bool
}

// ImportDocumentation returns the name and documentation for an import candidate.
// It checks the selected export unless usable documentation comes from the
// embedded archive and the package has no custom overrides.
func (d *Data) ImportDocumentation(pkgPath string) (name, detail string) {
	cached, ok := d.importDocCache.Load(pkgPath)
	if !ok {
		load := sync.OnceValue(func() packageDocumentation {
			info := d.loadPackageDocumentation(pkgPath)
			if info.err != nil || info.needsExportName {
				return packageDocumentation{name: d.readExportName(pkgPath), doc: info.doc}
			}
			return info
		})
		cached, _ = d.importDocCache.LoadOrStore(pkgPath, load)
	}
	info := cached.(func() packageDocumentation)()
	if info.doc != nil {
		detail = info.doc.Doc
	}
	return info.name, detail
}

// validatePackageDocumentation pairs documentation with the selected export.
func (d *Data) validatePackageDocumentation(pkgPath string, doc *pkgdoc.PkgDoc, customDoc bool) packageDocumentation {
	if doc.Path != "" && doc.Path != pkgPath {
		return packageDocumentation{needsExportName: true}
	}
	if doc.Name == "_" || !token.IsIdentifier(doc.Name) {
		return packageDocumentation{doc: doc, needsExportName: true}
	}
	exportPath := pkgPath + pkgExportSuffix
	customExport := d.custom != nil && archiveFile(d.custom, exportPath) != nil
	// The embedded exports and their documentation are generated together.
	if d.embeddedBase && !customExport && !customDoc {
		return packageDocumentation{name: doc.Name, doc: doc}
	}

	name := d.readExportName(pkgPath)
	if name == doc.Name {
		return packageDocumentation{name: name, doc: doc}
	}
	// A missing name can still accompany documentation from the same archive
	// or a documentation-only entry.
	if name == "" && (customExport == customDoc || !customExport && archiveFile(d.base, exportPath) == nil) {
		return packageDocumentation{name: doc.Name, doc: doc}
	}
	return packageDocumentation{name: name}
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
