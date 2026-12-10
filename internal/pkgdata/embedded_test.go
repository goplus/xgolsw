//go:build !test_no_pkgdata

package pkgdata

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuiltinMethodSource(t *testing.T) {
	source, err := BuiltinMethodSource()
	require.NoError(t, err)
	assert.Contains(t, source, "return s.toUpper()")
}

func TestEmbeddedImportDocumentation(t *testing.T) {
	data, err := NewWithEmbedded(nil)
	require.NoError(t, err)
	name, detail := data.ImportDocumentation("math/rand/v2")
	assert.Equal(t, "rand", name)
	assert.NotEmpty(t, detail)
}
