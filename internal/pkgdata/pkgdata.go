package pkgdata

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"sync"

	"github.com/goplus/xgolsw/pkgdoc"
)

//go:generate sh -c "GOTOOLCHAIN=\"go$(go list -m -f '{{.GoVersion}}')\" go tool pkgdatagen github.com/goplus/xgo/builtin"

// pkgDataZip holds the bundled package archive.
//
//go:embed pkgdata.zip
var pkgDataZip []byte

// builtinMethodSource lazily reads the builtin method probes bundled for this compiler.
var builtinMethodSource = sync.OnceValues(func() (string, error) {
	return readBuiltinMethodSource(pkgDataZip)
})

// BuiltinMethodSource returns the compiler's probes from the embedded package
// archive. The probes use imports from the server's configured package data.
// An empty embedded archive disables probe loading.
func BuiltinMethodSource() (string, error) {
	return builtinMethodSource()
}

// readBuiltinMethodSource extracts the generated probes from a package archive.
func readBuiltinMethodSource(archive []byte) (string, error) {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return "", fmt.Errorf("failed to read package archive: %w", err)
	}
	if len(reader.File) == 0 {
		return "", nil
	}
	source, err := fs.ReadFile(reader, "builtin_methods.xgo")
	if err != nil {
		return "", fmt.Errorf("failed to read builtin method source: %w", err)
	}
	if len(source) == 0 {
		return "", errors.New("empty builtin method source")
	}
	return string(source), nil
}

// Data holds immutable package archives and their documentation caches.
// The server reads compiler probes through [BuiltinMethodSource].
// Returned documentation must not be modified by callers.
type Data struct {
	base           *zip.Reader
	custom         *zip.Reader
	pkgs           []string
	embeddedBase   bool
	pkgDocCache    sync.Map
	importDocCache sync.Map
}

// New creates package data from a complete archive without embedded fallback.
// It retains a private copy of the supplied bytes.
func New(archive []byte) (*Data, error) {
	return newData(bytes.Clone(archive), nil)
}

// NewWithEmbedded creates package data with a private copy of custom and the
// embedded archive as fallback. Empty custom data selects only embedded data.
func NewWithEmbedded(custom []byte) (*Data, error) {
	data, err := newData(pkgDataZip, bytes.Clone(custom))
	if err != nil {
		return nil, err
	}
	data.embeddedBase = true
	return data, nil
}

// newData parses owned archives and collects their packages once.
func newData(base, custom []byte) (*Data, error) {
	baseReader, err := zip.NewReader(bytes.NewReader(base), int64(len(base)))
	if err != nil {
		return nil, fmt.Errorf("failed to read base package archive: %w", err)
	}
	data := &Data{base: baseReader, pkgs: listPkgs(baseReader)}
	if len(custom) == 0 {
		return data, nil
	}
	data.custom, err = zip.NewReader(bytes.NewReader(custom), int64(len(custom)))
	if err != nil {
		return nil, fmt.Errorf("failed to read custom package archive: %w", err)
	}
	data.pkgs = append(data.pkgs, listPkgs(data.custom)...)
	slices.Sort(data.pkgs)
	data.pkgs = slices.Compact(data.pkgs)
	return data, nil
}

const (
	pkgExportSuffix = ".pkgexport"
	pkgDocSuffix    = ".pkgdoc"
)

// ListPkgs lists packages with export data across the base and custom archives.
// The returned slice can be modified by the caller.
func (d *Data) ListPkgs() ([]string, error) {
	return slices.Clone(d.pkgs), nil
}

// listPkgs lists packages with export data in the archive's entry order.
func listPkgs(zr *zip.Reader) []string {
	pkgs := make([]string, 0, len(zr.File)/2)
	for _, f := range zr.File {
		if pkg, ok := strings.CutSuffix(f.Name, pkgExportSuffix); ok {
			pkgs = append(pkgs, pkg)
		}
	}
	return pkgs
}

// OpenExport opens a package export file.
func (d *Data) OpenExport(pkgPath string) (io.ReadCloser, error) {
	if d.custom != nil {
		rc, err := openExport(d.custom, pkgPath)
		if err == nil {
			return rc, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("failed to open custom package export file: %w", err)
		}
	}
	return openExport(d.base, pkgPath)
}

// openExport opens a package export file from the parsed archive.
func openExport(zr *zip.Reader, pkgPath string) (io.ReadCloser, error) {
	if file := archiveFile(zr, pkgPath+pkgExportSuffix); file != nil {
		return file.Open()
	}
	return nil, fmt.Errorf("failed to find export file for package %q: %w", pkgPath, fs.ErrNotExist)
}

// archiveFile finds an entry by its exact name in the parsed archive.
func archiveFile(zr *zip.Reader, name string) *zip.File {
	for _, file := range zr.File {
		if file.Name == name {
			return file
		}
	}
	return nil
}

// GetPkgDoc gets the documentation for a package.
func (d *Data) GetPkgDoc(pkgPath string) (pkgDoc *pkgdoc.PkgDoc, err error) {
	if pkgDocIface, ok := d.pkgDocCache.Load(pkgPath); ok {
		return pkgDocIface.(*pkgdoc.PkgDoc), nil
	}
	defer func() {
		if err == nil {
			d.pkgDocCache.Store(pkgPath, pkgDoc)
		}
	}()

	if d.custom != nil {
		pkgDoc, err = getPkgDoc(d.custom, pkgPath)
		if err == nil {
			return pkgDoc, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("failed to get custom package doc: %w", err)
		}
	}
	return getPkgDoc(d.base, pkgPath)
}

// getPkgDoc gets the documentation for a package from the parsed archive.
func getPkgDoc(zr *zip.Reader, pkgPath string) (*pkgdoc.PkgDoc, error) {
	file := archiveFile(zr, pkgPath+pkgDocSuffix)
	if file == nil {
		return nil, fmt.Errorf("failed to find doc file for package %q: %w", pkgPath, fs.ErrNotExist)
	}
	rc, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("failed to open doc file for package %q: %w", pkgPath, err)
	}
	defer rc.Close()

	var pkgDoc pkgdoc.PkgDoc
	if err := json.NewDecoder(rc).Decode(&pkgDoc); err != nil {
		return nil, fmt.Errorf("failed to decode doc for package %q: %w", pkgPath, err)
	}
	return &pkgDoc, nil
}
