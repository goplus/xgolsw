//go:build !test_no_pkgdata

package main

import (
	"archive/zip"
	"path/filepath"
	"testing"

	_ "github.com/goplus/spx/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateSpxEnginePackage(t *testing.T) {
	pkgPath := "github.com/goplus/spx/v4/pkg/spx/pkg/engine"
	outputFile := filepath.Join(t.TempDir(), "pkgdata.zip")
	require.NoError(t, generate([]string{pkgPath}, outputFile))

	zipReader, err := zip.OpenReader(outputFile)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, zipReader.Close()) })

	fileNames := make([]string, 0, len(zipReader.File))
	for _, file := range zipReader.File {
		fileNames = append(fileNames, file.Name)
	}
	assert.Contains(t, fileNames, pkgPath+".pkgexport")
	assert.Contains(t, fileNames, pkgPath+".pkgdoc")
	assert.Contains(t, string(readGeneratedFile(t, zipReader, "modules/github.com/goplus/spx/v4/gox.mod")), "project main.spx")
}
