package inspect

import (
	"testing"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/analysis/ast/inspector"
	"github.com/goplus/xgolsw/internal/analysis/protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInspect(t *testing.T) {
	fset := token.NewFileSet()
	first, err := parser.ParseFile(fset, "first.xgo", "play \"start\"\n", 0)
	require.NoError(t, err)
	second, err := parser.ParseFile(fset, "second.xgo", "move 10\n", 0)
	require.NoError(t, err)

	result, err := Analyzer.Run(&protocol.Pass{Files: []*ast.File{first, second}})
	require.NoError(t, err)
	inspect, ok := result.(*inspector.Inspector)
	require.True(t, ok)

	var calls []string
	inspect.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(node ast.Node) {
		call, ok := node.(*ast.CallExpr)
		require.True(t, ok)
		ident, ok := call.Fun.(*ast.Ident)
		require.True(t, ok)
		calls = append(calls, ident.Name)
	})
	assert.Equal(t, []string{"play", "move"}, calls)
}
