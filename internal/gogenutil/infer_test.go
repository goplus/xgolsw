package gogenutil

import (
	goast "go/ast"
	gotypes "go/types"
	"testing"

	"github.com/goplus/gogen"
	"github.com/goplus/xgo/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInferFunc(t *testing.T) {
	intType := gotypes.Typ[gotypes.Int]
	results := gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "", intType), gotypes.NewVar(token.NoPos, nil, "", intType))
	for _, tt := range []struct {
		name         string
		operand      gotypes.Type
		wantError    bool
		deepRecovery bool
	}{
		{name: "SingleValue", operand: intType},
		{name: "MultipleValues", operand: results, wantError: true},
		{name: "DeepRecovery", operand: results, deepRecovery: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := gogen.NewPackage("", "", &gogen.Config{
				NewBuiltin: func(*gogen.Package, *gogen.Config) *gotypes.Package { return nil },
			})
			typeParam := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "T", nil), gotypes.Universe.Lookup("any").Type())
			params := gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "value", typeParam))
			sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{typeParam}, params, nil, false)
			fn := &gogen.Element{Val: goast.NewIdent("identity"), Type: sig}
			args := []*gogen.Element{{Val: goast.NewIdent("value"), Type: tt.operand}}
			if tt.deepRecovery {
				defer func() {
					recovered := recover()
					require.NotNil(t, recovered)
					var classify func(int) bool
					classify = func(depth int) bool {
						if depth == 0 {
							return IsTupleInferencePanic(recovered, args)
						}
						return classify(depth - 1)
					}
					assert.True(t, classify(32))
				}()
				gogen.InferFunc(pkg, fn, sig, nil, args, 0)
				return
			}
			inferred, err := InferFunc(pkg, fn, sig, nil, args, 0)
			if tt.wantError {
				assert.ErrorContains(t, err, "cannot infer type arguments from a multi-valued operand")
				assert.Nil(t, inferred)
				return
			}
			require.NoError(t, err)
			instance, ok := inferred.(*gotypes.Signature)
			require.True(t, ok)
			assert.Same(t, intType, instance.Params().At(0).Type())
		})
	}

	t.Run("UnrelatedVariadicPanic", func(t *testing.T) {
		pkg := gogen.NewPackage("", "", &gogen.Config{
			NewBuiltin: func(*gogen.Package, *gogen.Config) *gotypes.Package { return nil },
		})
		typeParam := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "T", nil), gotypes.Universe.Lookup("any").Type())
		params := gotypes.NewTuple(
			gotypes.NewVar(token.NoPos, nil, "first", typeParam),
			gotypes.NewVar(token.NoPos, nil, "rest", gotypes.NewSlice(typeParam)),
		)
		sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{typeParam}, params, nil, true)
		fn := &gogen.Element{Val: goast.NewIdent("spread"), Type: sig}
		args := []*gogen.Element{
			{Val: goast.NewIdent("first"), Type: intType},
			{Val: goast.NewIdent("extra"), Type: intType},
			{Val: goast.NewIdent("rest"), Type: gotypes.NewSlice(intType)},
		}
		assert.Panics(t, func() {
			InferFunc(pkg, fn, sig, nil, args, gogen.InstrFlagEllipsis)
		})
	})
}

func TestIsTupleInferencePanic(t *testing.T) {
	intType := gotypes.Typ[gotypes.Int]
	results := gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "", intType), gotypes.NewVar(token.NoPos, nil, "", intType))
	assert.False(t, IsTupleInferencePanic("unexpected *types.Tuple", nil))
	assert.False(t, IsTupleInferencePanic("unexpected *types.Tuple", []*gogen.Element{{Type: results}}))
}
