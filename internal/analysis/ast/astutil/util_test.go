package astutil

import (
	"testing"

	"github.com/goplus/xgo/ast"
	"github.com/stretchr/testify/assert"
)

func TestUnparen(t *testing.T) {
	t.Run("Nil", func(t *testing.T) {
		assert.Nil(t, Unparen(nil))
	})

	t.Run("Unparenthesized", func(t *testing.T) {
		ident := ast.NewIdent("value")
		assert.Same(t, ident, Unparen(ident))
	})

	t.Run("NestedParentheses", func(t *testing.T) {
		ident := ast.NewIdent("value")
		expr := &ast.ParenExpr{X: &ast.ParenExpr{X: ident}}
		assert.Same(t, ident, Unparen(expr))
	})
}
