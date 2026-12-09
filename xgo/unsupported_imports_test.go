package xgo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectUnsupportedImports(t *testing.T) {
	const filename = "main.xgo"
	proj := newTestProject(t, map[string]*File{
		filename: file(`import (
	_ "unsafe"
	"fmt"
)
import . "unsafe"
import _ "fmt"
fmt.Println(1)
`),
	}, FeatAll)

	_, err := proj.TypeInfo()
	require.NoError(t, err)
	allowed := proj.Snapshot()
	paths := []string{"unsafe"}
	proj.SetUnsupportedImports(paths)
	paths[0] = "fmt"
	proj.SetUnsupportedImports([]string{"unsafe"})

	info, err := proj.TypeInfo()
	require.ErrorContains(t, err, `cannot import "unsafe"`)
	require.NotNil(t, info)
	syntax, err := proj.ASTFile(filename)
	require.NoError(t, err)
	require.Len(t, syntax.Imports, 4)
	assert.NotNil(t, info.Scopes[syntax])
	assert.NotNil(t, info.Implicits[syntax.Imports[1]], "supported import retains its binding")
	assert.Nil(t, info.Defs[syntax.Imports[0].Name])
	assert.Nil(t, info.Defs[syntax.Imports[2].Name])

	for _, snapshot := range []*Project{proj.Snapshot(), proj.Fork(), proj.ForkWithSourceCaches(proj)} {
		assert.True(t, snapshot.IsUnsupportedImport("unsafe"))
		_, err := snapshot.TypeInfo()
		assert.ErrorContains(t, err, `cannot import "unsafe"`)
	}
	assert.False(t, allowed.IsUnsupportedImport("unsafe"))
	_, err = allowed.TypeInfo()
	assert.NoError(t, err)

	proj.SetUnsupportedImports(nil)
	_, err = proj.TypeInfo()
	assert.NoError(t, err)
}
