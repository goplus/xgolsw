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
