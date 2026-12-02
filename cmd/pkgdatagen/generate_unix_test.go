//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	gotypes "go/types"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/goplus/xgo/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/gcexportdata"
)

func TestGenerateInvalidGoListOutput(t *testing.T) {
	const pkgPath = "example.com/fixture"
	for _, tt := range []struct {
		name              string
		malformedMetadata bool
		exportData        string
		validExport       bool
		wantErr           error
		wantErrText       string
	}{
		{name: "MalformedMetadata", malformedMetadata: true, wantErrText: "failed to decode package"},
		{name: "MissingExportFile", wantErr: fs.ErrNotExist},
		{
			name:        "InvalidArchive",
			exportData:  "not an archive",
			wantErrText: "failed to create package export reader",
		},
		{
			name:        "InvalidExportData",
			exportData:  "i\x7f",
			wantErrText: "failed to read package export data",
		},
		{
			name:        "MissingSourceFile",
			validExport: true,
			wantErr:     fs.ErrNotExist,
			wantErrText: "failed to parse",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			exportFile := filepath.Join(dir, "export")
			exportData := []byte(tt.exportData)
			if tt.validExport {
				pkg := gotypes.NewPackage(pkgPath, "fixture")
				pkg.MarkComplete()
				var buf bytes.Buffer
				require.NoError(t, gcexportdata.Write(&buf, token.NewFileSet(), pkg))
				exportData = buf.Bytes()
			}
			if len(exportData) > 0 {
				require.NoError(t, os.WriteFile(exportFile, exportData, 0o644))
			}

			metadata, err := json.Marshal(struct {
				Dir        string
				ImportPath string
				Name       string
				GoFiles    []string
				Export     string
			}{
				Dir:        dir,
				ImportPath: pkgPath,
				Name:       "fixture",
				GoFiles:    []string{"fixture.go"},
				Export:     exportFile,
			})
			require.NoError(t, err)
			if tt.malformedMetadata {
				metadata = []byte("{")
			}
			metadataPath := filepath.Join(dir, "metadata.json")
			require.NoError(t, os.WriteFile(metadataPath, metadata, 0o644))
			const goTool = `#!/bin/sh
cat "$XGOLSW_TEST_GO_LIST_METADATA"
`
			require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), []byte(goTool), 0o755))
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("XGOLSW_TEST_GO_LIST_METADATA", metadataPath)

			outputFile := filepath.Join(dir, "pkgdata.zip")
			err = generate([]string{pkgPath}, outputFile)
			require.Error(t, err)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
			}
			if tt.wantErrText != "" {
				assert.ErrorContains(t, err, tt.wantErrText)
			}
			assert.NoFileExists(t, outputFile)
		})
	}
}
