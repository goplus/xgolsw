package xgoutil

import (
	goast "go/ast"
	"go/constant"
	goparser "go/parser"
	gotypes "go/types"
	"slices"
	"testing"

	"github.com/goplus/gogen"
	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCallExprFun(t *testing.T) {
	for _, tt := range []struct {
		name    string
		command bool
	}{
		{name: "Command", command: true},
		{name: "Call"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ident := ast.NewIdent("Save")
			callee := &ast.IndexListExpr{
				X:       &ast.SelectorExpr{X: ast.NewIdent("store"), Sel: ident},
				Indices: []ast.Expr{ast.NewIdent("int"), ast.NewIdent("string")},
			}
			wrap := &ast.ErrWrapExpr{X: callee, Tok: token.NOT}
			call := &ast.CallExpr{Fun: wrap}
			if tt.command {
				call.NoParenEnd = token.Pos(1)
				assert.Same(t, callee, CallExprFun(call))
				assert.Same(t, ident, CallExprFunIdent(call))
			} else {
				assert.Same(t, wrap, CallExprFun(call))
				assert.Nil(t, CallExprFunIdent(call))
			}
		})
	}
}

func TestResolveCallExprSignature(t *testing.T) {
	t.Run("BuiltinMethod", func(t *testing.T) {
		expr, err := parser.ParseExpr("(value.repeat)(2)")
		require.NoError(t, err)
		call, ok := expr.(*ast.CallExpr)
		require.True(t, ok)
		ident := CallExprFunIdent(call)
		require.NotNil(t, ident)

		pkg := gotypes.NewPackage("strings", "strings")
		receiver := gotypes.NewParam(token.NoPos, pkg, "s", gotypes.Typ[gotypes.String])
		count := gotypes.NewParam(token.NoPos, pkg, "count", gotypes.Typ[gotypes.Int])
		result := gotypes.NewParam(token.NoPos, pkg, "", gotypes.Typ[gotypes.String])
		lowered := gotypes.NewSignatureType(nil, nil, nil, gotypes.NewTuple(receiver, count), gotypes.NewTuple(result), false)
		repeat := gotypes.NewFunc(token.NoPos, pkg, "Repeat", lowered)
		source := gotypes.NewSignatureType(nil, nil, nil, gotypes.NewTuple(count), lowered.Results(), false)
		info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{ident: repeat})
		info.BuiltinMethodSignatures = map[*ast.CallExpr]*gotypes.Signature{call: source}

		fun, sig, params := ResolveCallExprSignature(info, call)
		assert.Same(t, repeat, fun)
		assert.Same(t, source, sig)
		assert.Same(t, source.Params(), params)
	})

	for _, tt := range []struct{ name, source string }{
		{"Variable", "callback(1)"},
		{"Parenthesized", "(callback)(1)"},
		{"Field", "holder.Callback(1)"},
		{"Returned", "factory()(1)"},
		{"Indexed", "callbacks[0](1)"},
		{"Dereferenced", "(*callback)(1)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := gotypes.NewPackage("example.com/callbacks", "callbacks")
			param := gotypes.NewParam(token.NoPos, pkg, "value", gotypes.Typ[gotypes.Int])
			sig := gotypes.NewSignatureType(nil, nil, nil, gotypes.NewTuple(param),
				gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "", gotypes.Typ[gotypes.String])), false)
			typ := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Callback", nil), sig, nil)
			expr, err := parser.ParseExpr(tt.source)
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			info := newTestTypeInfo(nil, nil)
			info.Types[call.Fun] = gotypes.TypeAndValue{Type: typ}
			if ident := CallExprFunIdent(call); ident != nil {
				var variableType gotypes.Type = typ
				_, indexed := call.Fun.(*ast.IndexExpr)
				if indexed {
					variableType = gotypes.NewSlice(typ)
				}
				variable := gotypes.NewVar(token.NoPos, pkg, ident.Name, variableType)
				info.Uses[ident] = variable
				if indexed {
					assert.Nil(t, CallExprImplementation(info, call))
				} else {
					assert.Same(t, variable, CallExprImplementation(info, call))
				}
			}
			fun, resolved, params := ResolveCallExprSignature(info, call)
			assert.Nil(t, fun)
			assert.Same(t, sig, resolved)
			assert.Same(t, sig.Params(), params)
			arg, ok := ResolveCallExprArg(info, call, call.Args[0])
			require.True(t, ok)
			assert.Nil(t, arg.Fun)
			assert.Same(t, param, arg.Param)
			assert.Same(t, sig, arg.Signature)
			assert.Equal(t, gotypes.Typ[gotypes.Int], arg.ExpectedType)
		})
	}

	for _, tt := range []struct {
		name, source string
		multiple     bool
	}{
		{"Generic", "generic[string](value)", false},
		{"MultipleTypeArguments", "generic[int, string](value)", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := gotypes.NewPackage("example.com/generic", "generic")
			expr, err := parser.ParseExpr(tt.source)
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			typeParam := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "T", nil), newTestEmptyInterface())
			typeParams := []*gotypes.TypeParam{typeParam}
			typeArgs := []gotypes.Type{gotypes.Typ[gotypes.String]}
			if tt.multiple {
				keyParam := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "K", nil), newTestEmptyInterface())
				typeParams = append([]*gotypes.TypeParam{keyParam}, typeParams...)
				typeArgs = append([]gotypes.Type{gotypes.Typ[gotypes.Int]}, typeArgs...)
			}
			sig := gotypes.NewSignatureType(nil, nil, typeParams,
				gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "value", typeParam)), nil, false)
			fun := gotypes.NewFunc(token.NoPos, pkg, "generic", sig)
			actual, err := gotypes.Instantiate(nil, sig, typeArgs, true)
			require.NoError(t, err)
			info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{CallExprFunIdent(call): fun})
			info.Types[call.Fun] = gotypes.TypeAndValue{Type: actual}
			resolvedFun, resolved, params := ResolveCallExprSignature(info, call)
			assert.Same(t, fun, resolvedFun)
			assert.Same(t, actual, resolved)
			require.Equal(t, 1, params.Len())
			assert.Equal(t, gotypes.Typ[gotypes.String], params.At(0).Type())
		})
	}

	t.Run("FunctionTypeConversion", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/callbacks", "callbacks")
		sig := gotypes.NewSignatureType(nil, nil, nil, nil, nil, false)
		typ := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Callback", nil), sig, nil)
		ident := &ast.Ident{Name: "Callback"}
		info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{ident: typ.Obj()})
		info.Types[ident] = gotypes.TypeAndValue{Type: typ}
		fun, resolved, params := ResolveCallExprSignature(info, &ast.CallExpr{Fun: ident})
		assert.Nil(t, fun)
		assert.Nil(t, resolved)
		assert.Nil(t, params)
	})

	t.Run("PromotedMethodExpression", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/methods", "methods")
		base := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Base", nil), gotypes.NewStruct(nil, nil), nil)
		outer := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Outer", nil),
			gotypes.NewStruct([]*gotypes.Var{gotypes.NewField(token.NoPos, pkg, "Base", base, true)}, nil), nil)
		sig := gotypes.NewSignatureType(gotypes.NewVar(token.NoPos, pkg, "recv", base), nil, nil,
			gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "value", gotypes.Typ[gotypes.Int])), nil, false)
		method := gotypes.NewFunc(token.NoPos, pkg, "Accept", sig)
		base.AddMethod(method)
		receiver := &ast.Ident{Name: "Outer"}
		selector := &ast.SelectorExpr{X: receiver, Sel: &ast.Ident{Name: "Accept"}}
		info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{receiver: outer.Obj(), selector.Sel: method})
		info.Types[receiver] = gotypes.TypeAndValue{Type: outer}
		// XGo can retain the declaring method signature on the selector.
		info.Types[selector] = gotypes.TypeAndValue{Type: sig}
		fun, resolved, params := ResolveCallExprSignature(info, &ast.CallExpr{Fun: selector})
		assert.Same(t, method, fun)
		assert.Same(t, sig, resolved)
		require.Equal(t, 2, params.Len())
		assert.Same(t, outer, params.At(0).Type())
		assert.Equal(t, gotypes.Typ[gotypes.Int], params.At(1).Type())
	})

	t.Run("PointerMethodExpressionWithValueReceiver", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/methods", "methods")
		typ := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Record", nil), gotypes.NewStruct(nil, nil), nil)
		receiver := &ast.Ident{Name: "Record"}
		selector := &ast.SelectorExpr{X: &ast.ParenExpr{X: &ast.StarExpr{X: receiver}}, Sel: &ast.Ident{Name: "Read"}}
		method := gotypes.NewFunc(token.NoPos, pkg, "Read",
			gotypes.NewSignatureType(gotypes.NewVar(token.NoPos, pkg, "", typ), nil, nil, nil, nil, false))
		typ.AddMethod(method)
		info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{receiver: typ.Obj(), selector.Sel: method})
		info.Types[selector.X] = gotypes.TypeAndValue{Type: gotypes.NewPointer(typ)}
		info.Types[selector] = gotypes.TypeAndValue{Type: method.Signature()}

		fun, sig, params := ResolveCallExprSignature(info, &ast.CallExpr{Fun: selector})
		assert.Nil(t, fun)
		assert.Nil(t, sig)
		assert.Nil(t, params)
	})
}

func TestResolveCallExprSignatureForVariableOverloads(t *testing.T) {
	for _, tt := range []struct {
		name               string
		multiple, selected bool
		wantSignature      bool
	}{
		{name: "SingleCandidate", wantSignature: true},
		{name: "UnselectedMultipleCandidates", multiple: true},
		{name: "SelectedMultipleCandidates", multiple: true, selected: true, wantSignature: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := gotypes.NewPackage("example.com/callbacks", "callbacks")
			param := gotypes.NewParam(token.NoPos, pkg, "value", gotypes.Typ[gotypes.Int])
			sig := gotypes.NewSignatureType(nil, nil, nil, gotypes.NewTuple(param), nil, false)
			variable := gotypes.NewVar(token.NoPos, pkg, "ReadValue", sig)
			candidates := []gotypes.Object{variable}
			if tt.multiple {
				other := gotypes.NewParam(token.NoPos, pkg, "text", gotypes.Typ[gotypes.String])
				candidates = append(candidates, newTestFunc(pkg, "ReadText", false, other))
			}
			group := gogen.NewOverloadFunc(token.NoPos, pkg, "Read", candidates...)
			var selected gotypes.Object = group
			if tt.selected {
				selected = variable
			}
			ident := &ast.Ident{Name: "read"}
			info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{ident: selected})
			info.Overloads = map[*ast.Ident]gotypes.Object{ident: group}
			call := &ast.CallExpr{Fun: &ast.ParenExpr{X: ident}}

			fun, resolved, params := ResolveCallExprSignature(info, call)
			assert.Nil(t, fun)
			if tt.wantSignature {
				assert.Same(t, sig, resolved)
				assert.Same(t, sig.Params(), params)
			} else {
				assert.Nil(t, resolved)
				assert.Nil(t, params)
			}
		})
	}
}

func TestCallExprArgs(t *testing.T) {
	for _, tt := range []struct {
		name                            string
		tupleParam, decorator, ellipsis bool
		wantExpanded                    bool
	}{
		{name: "Expanded", wantExpanded: true},
		{name: "TupleParameter", tupleParam: true},
		{name: "Decorator", decorator: true},
		{name: "TupleEllipsis", ellipsis: true, wantExpanded: true},
		{name: "TupleParameterEllipsis", tupleParam: true, ellipsis: true, wantExpanded: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := gotypes.NewPackage("example.com/tuple", "tuple")
			intType, stringType := gotypes.Typ[gotypes.Int], gotypes.Typ[gotypes.String]
			params := gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "first", intType), gotypes.NewParam(token.NoPos, pkg, "second", stringType))
			if tt.tupleParam {
				tupleType := gotypes.NewStruct([]*gotypes.Var{
					gotypes.NewField(token.NoPos, pkg, "X_0", intType, false),
					gotypes.NewField(token.NoPos, pkg, "X_1", stringType, false),
				}, nil)
				params = gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "pair", tupleType))
			}
			tuple := &ast.TupleLit{Elts: []ast.Expr{&ast.Ident{Name: "number"}, &ast.Ident{Name: "text"}}}
			if tt.ellipsis {
				tuple.Ellipsis = token.Pos(1)
			}
			call := &ast.CallExpr{Args: []ast.Expr{tuple}}
			info := newTestTypeInfo(nil, nil)
			info.FuncDecorators = map[*ast.CallExpr]bool{call: tt.decorator}
			args, ellipsis := CallExprArgs(info, call, params)
			if tt.wantExpanded {
				assert.Equal(t, tuple.Elts, args)
			} else {
				assert.Equal(t, call.Args, args)
			}
			assert.Equal(t, tt.ellipsis && tt.wantExpanded, ellipsis)
		})
	}
}

func TestCallExprArgsForSignature(t *testing.T) {
	for _, tt := range []struct {
		name             string
		methodExpression bool
		wantExpanded     bool
	}{
		{name: "Function"},
		{name: "NamedFunction", wantExpanded: true},
		{name: "MethodExpression", methodExpression: true, wantExpanded: true},
		{name: "OverloadedMethodExpression", methodExpression: true},
		{name: "UnresolvedMethodExpression", methodExpression: true, wantExpanded: true},
		{name: "NoTypeInfo", methodExpression: true, wantExpanded: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := gotypes.NewPackage("example.com/tuple", "tuple")
			intType := gotypes.Typ[gotypes.Int]
			tupleType := gotypes.NewStruct([]*gotypes.Var{
				gotypes.NewField(token.NoPos, pkg, "X_0", intType, false),
				gotypes.NewField(token.NoPos, pkg, "X_1", intType, false),
			}, nil)
			pair := gotypes.NewParam(token.NoPos, pkg, "pair", tupleType)
			extras := gotypes.NewParam(token.NoPos, pkg, "extras", gotypes.NewSlice(intType))
			params := gotypes.NewTuple(pair, extras)
			ident := ast.NewIdent("Use")
			tuple := &ast.TupleLit{Elts: []ast.Expr{ast.NewIdent("first"), ast.NewIdent("second")}}
			call := &ast.CallExpr{Fun: ident, Args: []ast.Expr{tuple}}
			var owner *gotypes.Named
			var recv *gotypes.Var
			if tt.methodExpression {
				owner = gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Client", nil), gotypes.NewStruct(nil, nil), nil)
				recv = gotypes.NewParam(token.NoPos, pkg, "", owner)
				call.Fun = &ast.SelectorExpr{X: ast.NewIdent("Client"), Sel: ident}
			}
			sig := gotypes.NewSignatureType(recv, nil, nil, params, nil, true)
			if tt.methodExpression {
				params = gotypes.NewTuple(recv, pair, extras)
			}
			info := newTestTypeInfo(nil, nil)
			switch tt.name {
			case "NamedFunction":
				named := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Consumer", nil), sig, nil)
				info.Types[call.Fun] = gotypes.TypeAndValue{Type: named}
			case "MethodExpression":
				info.Uses[ident] = gotypes.NewFunc(token.NoPos, pkg, ident.Name, sig)
			case "OverloadedMethodExpression":
				impl := gotypes.NewFunc(token.NoPos, pkg, "Use__0", sig)
				info.Uses[ident] = gogen.NewOverloadMethod(owner, token.NoPos, pkg, ident.Name, impl)
			case "NoTypeInfo":
				info = nil
			}
			args, ellipsis := CallExprArgsForSignature(info, call, sig, params)
			wantArgs := call.Args
			if tt.wantExpanded {
				wantArgs = tuple.Elts
			}
			assert.Equal(t, wantArgs, args)
			assert.False(t, ellipsis)
		})
	}
}

func TestResolveCallExprArg(t *testing.T) {
	t.Run("TupleElement", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/tuple", "tuple")
		fun := newTestFunc(pkg, "pair", false,
			gotypes.NewParam(token.NoPos, pkg, "first", gotypes.Typ[gotypes.Int]),
			gotypes.NewParam(token.NoPos, pkg, "second", gotypes.Typ[gotypes.String]))
		expr, err := parser.ParseExpr("pair((number, text))")
		require.NoError(t, err)
		call, ok := expr.(*ast.CallExpr)
		require.True(t, ok)
		tuple, ok := call.Args[0].(*ast.TupleLit)
		require.True(t, ok)
		info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{CallExprFunIdent(call): fun})
		arg, ok := ResolveCallExprArg(info, call, tuple.Elts[1])
		require.True(t, ok)
		assert.Equal(t, 1, arg.ArgIndex)
		assert.Equal(t, 1, arg.ParamIndex)
		assert.Equal(t, gotypes.Typ[gotypes.String], arg.ExpectedType)
		_, ok = ResolveCallExprArg(info, call, call.Fun)
		assert.False(t, ok)
	})

	t.Run("Keyword", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/kwargs", "kwargs")
		fun := newTestFunc(pkg, "configure", false,
			gotypes.NewParam(token.NoPos, pkg, "opts", gotypes.NewMap(gotypes.Typ[gotypes.String], gotypes.Typ[gotypes.Int])))
		ident := &ast.Ident{Name: "configure"}
		call := &ast.CallExpr{Fun: ident, Kwargs: []*ast.KwargExpr{newTestKwarg("first", "one"), newTestKwarg("second", "two")}}
		info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{ident: fun})
		arg, ok := ResolveCallExprArg(info, call, call.Kwargs[1].Value)
		require.True(t, ok)
		assert.Equal(t, 1, arg.ArgIndex)
		assert.Same(t, call.Kwargs[1], arg.Kwarg)
		assert.Equal(t, gotypes.Typ[gotypes.Int], arg.ExpectedType)
	})
}

func TestResolvedCallExprArgsForFunc(t *testing.T) {
	pkg := gotypes.NewPackage("example.com/choose", "choose")
	markAsXGoPackage(pkg)
	param := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "T", nil), anyType())
	sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{param},
		gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "value", param)), nil, false)
	candidate := gotypes.NewFunc(token.NoPos, pkg, "XGox_Choose", sig)
	selected := newTestFunc(pkg, "choose", false,
		gotypes.NewParam(token.NoPos, pkg, "value", gotypes.Typ[gotypes.String]))

	expr, err := parser.ParseExpr("choose(int, 1)")
	require.NoError(t, err)
	call, ok := expr.(*ast.CallExpr)
	require.True(t, ok)
	require.Len(t, call.Args, 2)
	typeArg, ok := call.Args[0].(*ast.Ident)
	require.True(t, ok)
	info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{
		CallExprFunIdent(call): selected,
		typeArg:                gotypes.Universe.Lookup("int"),
	})

	args := slices.Collect(ResolvedCallExprArgsForFunc(info, call, candidate))
	require.Len(t, args, 2)
	assert.Same(t, candidate, args[0].Fun)
	assert.Same(t, typeArg, args[0].Arg)
	assert.True(t, args[0].IsTypeArg())
	assert.Same(t, candidate, args[1].Fun)
	assert.Same(t, call.Args[1], args[1].Arg)
	assert.False(t, args[1].IsTypeArg())
	assert.Equal(t, 1, args[1].ParamIndex)
	assert.Equal(t, gotypes.Typ[gotypes.Int], args[1].ExpectedType)
}

func TestResolvedCallExprArgsForSignature(t *testing.T) {
	pkg := gotypes.NewPackage("example.com/overloads", "overloads")
	selected := newTestFunc(pkg, "use", false, gotypes.NewParam(token.NoPos, pkg, "value", gotypes.Typ[gotypes.String]))
	candidate := newTestFunc(pkg, "useInt", false, gotypes.NewParam(token.NoPos, pkg, "value", gotypes.Typ[gotypes.Int]))
	ident := &ast.Ident{Name: "use"}
	call := &ast.CallExpr{Fun: ident, Args: []ast.Expr{&ast.Ident{Name: "value"}}}
	info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{ident: selected})
	info.Types[ident] = gotypes.TypeAndValue{Type: selected.Signature()}
	sig, params := ResolveFuncSignatureForCall(info, call, candidate)
	count := 0
	for arg := range ResolvedCallExprArgsForSignature(info, call, candidate, sig, params) {
		count++
		assert.Same(t, candidate, arg.Fun)
		assert.Same(t, sig, arg.Signature)
		assert.Same(t, params, arg.Params)
		assert.Equal(t, gotypes.Typ[gotypes.Int], arg.ExpectedType)
		assert.Same(t, call.Args[0], arg.Arg)
	}
	assert.Equal(t, 1, count)
}

func TestResolvedVariadicCallExprArgs(t *testing.T) {
	intType := gotypes.Typ[gotypes.Int]
	sliceType := gotypes.NewSlice(intType)
	for _, tt := range []struct {
		name, source string
		want         []gotypes.Type
	}{
		{name: "CallEllipsis", source: "use(values...)", want: []gotypes.Type{sliceType}},
		{name: "TupleEllipsisValues", source: "use((first, second ...))", want: []gotypes.Type{intType, intType}},
		{name: "TupleEllipsisLiterals", source: "use(([1], [2]...))", want: []gotypes.Type{sliceType, sliceType}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			expr, err := parser.ParseExpr(tt.source)
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			fun := newTestFunc(nil, "use", true, gotypes.NewParam(token.NoPos, nil, "values", sliceType))
			sig := fun.Signature()
			var actual []gotypes.Type
			for arg := range ResolvedCallExprArgsForSignature(nil, call, fun, sig, sig.Params()) {
				actual = append(actual, arg.ExpectedType)
			}
			assert.Equal(t, tt.want, actual)
		})
	}
}

func TestBindCallExprParamsKeywordInference(t *testing.T) {
	intType, stringType := gotypes.Typ[gotypes.Int], gotypes.Typ[gotypes.String]
	for _, tt := range []struct {
		name, source            string
		positional, keyword     gotypes.Type
		edited                  int
		keywordIsType, variadic bool
		want                    gotypes.Type
	}{
		{name: "EditedKeyword", source: "collect(int, value, label = text)", positional: intType, keyword: stringType, edited: 2, want: intType},
		{name: "EditedPositional", source: "collect(int, text, label = value)", positional: stringType, keyword: intType, edited: 1, want: intType},
		{name: "UnresolvedKeyword", source: "collect(int, value, label = missing)", positional: intType, edited: -1, want: intType},
		{name: "TypeAsKeywordValue", source: "collect(int, value, label = int)", keywordIsType: true, edited: 1},
		{name: "UnavailableKeywordSlot", source: "collect(int, value, extra, label = value)", positional: intType, keyword: intType, edited: -1},
		{name: "VariadicLoweringBeforeTypeArguments", source: "collect(int, value, label = value)",
			positional: intType, keyword: intType, variadic: true, edited: -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := gotypes.NewPackage("example.com/options", "options")
			markAsXGoPackage(pkg)
			key := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "Key", nil), anyType())
			value := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "Value", nil), anyType())
			params := []*gotypes.Var{
				gotypes.NewParam(token.NoPos, pkg, "first", value),
				gotypes.NewParam(token.NoPos, pkg, "options", gotypes.NewMap(stringType, value)),
			}
			if tt.variadic {
				params = append(params, gotypes.NewParam(token.NoPos, pkg, "rest", gotypes.NewSlice(value)))
			}
			sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{key, value}, gotypes.NewTuple(params...), nil, tt.variadic)
			fun := gotypes.NewFunc(token.NoPos, pkg, "XGox_Collect", sig)
			expr, err := parser.ParseExpr(tt.source)
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			require.GreaterOrEqual(t, len(call.Args), 2)
			require.Len(t, call.Kwargs, 1)
			typeArg, ok := call.Args[0].(*ast.Ident)
			require.True(t, ok)
			info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{CallExprFunIdent(call): fun, typeArg: gotypes.Universe.Lookup("int")})
			info.Types[call.Args[1]] = gotypes.TypeAndValue{Type: tt.positional}
			keyword := call.Kwargs[0].Value
			if tt.keywordIsType {
				typeIdent, ok := keyword.(*ast.Ident)
				require.True(t, ok)
				info.Uses[typeIdent] = gotypes.Universe.Lookup(typeIdent.Name)
			} else {
				info.Types[keyword] = gotypes.TypeAndValue{Type: tt.keyword}
			}

			sig, normalized := ResolveFuncSignatureForCall(info, call, fun)
			bound, ok := BindCallExprParams(info, call, fun, sig, normalized, tt.edited)
			require.True(t, ok)
			require.Equal(t, len(params)+1, normalized.Len())
			require.Equal(t, normalized.Len(), bound.Len())
			assert.Same(t, normalized.At(0), bound.At(0))
			want := tt.want
			if want == nil {
				want = value
			}
			assert.True(t, gotypes.Identical(want, bound.At(1).Type()))
			assert.True(t, gotypes.Identical(gotypes.NewMap(stringType, want), bound.At(2).Type()))
		})
	}
}

func TestCallExprSignatureInfererInfer(t *testing.T) {
	intType := gotypes.Typ[gotypes.Int]
	stringType := gotypes.Typ[gotypes.String]
	floatType := gotypes.Typ[gotypes.Float64]
	for _, tt := range []struct {
		name, source string
		first        gotypes.Type
		replacement  gotypes.Type
		recorded     gotypes.Type
		fixedFirst   bool
		variadic     bool
		unmapped     bool
		lambda       bool
		xgox         bool
		template     bool
		ordinary     bool
		wantChecked  bool
		want         gotypes.Type
	}{
		{name: "WrittenArguments", source: "use(first, second)", first: intType, wantChecked: true, want: intType},
		{name: "Replacement", source: "use(first, second)", first: intType, replacement: intType, wantChecked: true, want: intType},
		{name: "ConflictingTypes", source: "use(first, second)", first: intType, replacement: stringType, wantChecked: true},
		{name: "UnboundTypeParameter", source: "use(first, second)", first: gotypes.Typ[gotypes.UntypedNil], replacement: gotypes.Typ[gotypes.UntypedNil], wantChecked: true},
		{name: "IncompatibleFixedArgument", source: "use(first, second)", first: stringType, replacement: intType, fixedFirst: true, wantChecked: true},
		{name: "UnknownArgument", source: "use(first, second)", replacement: intType},
		{name: "MissingArgument", source: "use(first)"},
		{name: "UnmappedReplacement", source: "use(first, second)", replacement: intType, unmapped: true},
		{name: "ExplicitTypeArgument", source: "use[int](first, second)", first: intType, wantChecked: true, want: intType},
		{name: "TooManyTypeArguments", source: "use[int, string](first, second)", wantChecked: true},
		{name: "UnknownTypeArgument", source: "use[Missing](first, second)", first: intType},
		{name: "MissingXGoxTypeArgument", source: "use()", xgox: true},
		{name: "UnknownTemplateReceiver", source: "client.use(first)", first: intType, template: true},
		{name: "RecordedInstantiation", source: "use(first, second)", first: intType, recorded: stringType, wantChecked: true, want: intType},
		{name: "ExplicitInstantiation", source: "use[int](first, second)", first: intType, recorded: intType},
		{name: "OrdinarySignature", source: "use(first, second)", first: intType, recorded: intType, ordinary: true},
		{name: "LambdaArgument", source: "use(first, value => value)", first: intType, lambda: true, wantChecked: true, want: intType},
		{name: "LambdaConstant", source: "use(first, value => 1)", first: floatType, lambda: true, wantChecked: true, want: floatType},
		{name: "IncompatibleLambdaConstant", source: "use(first, value => 1)", first: stringType, lambda: true, wantChecked: true},
		{name: "LambdaArityMismatch", source: "use(first, () => 1)", first: intType, lambda: true, wantChecked: true},
		{name: "UnsupportedKeyword", source: "use(first, value = second)", first: intType},
		{name: "VariadicEllipsis", source: "use(first, second...)", first: intType, replacement: gotypes.NewSlice(intType), variadic: true, wantChecked: true, want: intType},
		{name: "VariadicExpansion", source: "use(first, second, 3)", first: intType, variadic: true, wantChecked: true, want: intType},
		{name: "VariadicTupleEllipsis", source: "use((first, second, 3 ...))", first: intType, variadic: true, wantChecked: true, want: intType},
		{name: "NonVariadicEllipsis", source: "use(first, second...)", wantChecked: true},
		{name: "MissingFixedArgument", source: "use()", variadic: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			expr, err := parser.ParseExpr(tt.source)
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			info := newTestTypeInfo(nil, nil)
			args, _ := CallExprArgs(info, call, nil)
			if len(args) > 0 {
				if tt.first != nil {
					info.Types[args[0]] = gotypes.TypeAndValue{Type: tt.first}
				}
				for _, arg := range args[1:] {
					info.Types[arg] = gotypes.TypeAndValue{Type: intType}
				}
			}
			if indexed, ok := call.Fun.(*ast.IndexExpr); ok {
				ident, ok := indexed.Index.(*ast.Ident)
				require.True(t, ok)
				info.Uses[ident] = gotypes.Universe.Lookup(ident.Name)
			}
			var target ast.Expr
			if tt.unmapped {
				target = ast.NewIdent("other")
			} else if tt.replacement != nil {
				target = call.Args[1]
			}
			param := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "T", nil), gotypes.Universe.Lookup("any").Type())
			var first, second gotypes.Type = param, param
			if tt.fixedFirst {
				first = intType
			}
			if tt.variadic {
				second = gotypes.NewSlice(param)
			}
			if tt.lambda {
				operand := gotypes.NewTuple(gotypes.NewParam(token.NoPos, nil, "", param))
				second = gotypes.NewSignatureType(nil, nil, nil, operand, operand, false)
				arrow, ok := call.Args[1].(*ast.ArrowExpr)
				require.True(t, ok)
				if literal, ok := arrow.Rhs[0].(*ast.BasicLit); ok {
					info.Types[literal] = gotypes.TypeAndValue{Type: gotypes.Typ[gotypes.UntypedInt], Value: constant.MakeInt64(1)}
				}
			}
			sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{param}, gotypes.NewTuple(
				gotypes.NewParam(token.NoPos, nil, "first", first),
				gotypes.NewParam(token.NoPos, nil, "second", second),
			), gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "", param)), tt.variadic)

			fun := gotypes.NewFunc(token.NoPos, nil, "use", sig)
			if tt.recorded != nil {
				typ, err := gotypes.Instantiate(nil, sig, []gotypes.Type{tt.recorded}, true)
				require.NoError(t, err)
				instance, ok := typ.(*gotypes.Signature)
				require.True(t, ok)
				sig = instance
			}
			params := sig.Params()
			if tt.xgox || tt.template {
				offset, count := 0, 1
				if tt.template {
					offset, count = 1, 0
				}
				var ok bool
				params, ok = normalizedCallExprParams(sig, offset, tt.xgox, count)
				require.True(t, ok)
			}
			if tt.ordinary {
				fun = nil
			}
			var inferer CallExprSignatureInferer
			got, checked := inferer.Infer(info, call, fun, sig, params, target, tt.replacement)
			assert.Equal(t, tt.wantChecked, checked)
			if tt.want == nil {
				assert.Nil(t, got)
			} else {
				require.NotNil(t, got)
				assert.Equal(t, tt.want, got.Results().At(0).Type())
			}
		})
	}

	t.Run("KeywordReplacement", func(t *testing.T) {
		expr, err := parser.ParseExpr("use(first, count = second)")
		require.NoError(t, err)
		call, ok := expr.(*ast.CallExpr)
		require.True(t, ok)
		info := newTestTypeInfo(nil, nil)
		info.Types[call.Args[0]] = gotypes.TypeAndValue{Type: gotypes.Typ[gotypes.UntypedInt]}
		param := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "T", nil), anyType())
		sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{param}, gotypes.NewTuple(
			gotypes.NewParam(token.NoPos, nil, "first", param),
			gotypes.NewParam(token.NoPos, nil, "options", gotypes.NewMap(stringType, param)),
		), gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "", param)), false)

		var inferer CallExprSignatureInferer
		got, checked := inferer.Infer(info, call, nil, sig, sig.Params(), call.Kwargs[0].Value, floatType)
		require.True(t, checked)
		require.NotNil(t, got)
		assert.Same(t, floatType, got.Results().At(0).Type())

		got, checked = inferer.Infer(info, call, nil, sig, sig.Params(), call.Kwargs[0].Value, intType)
		require.True(t, checked)
		require.NotNil(t, got)
		assert.Same(t, intType, got.Results().At(0).Type())
	})

	for _, tt := range []struct {
		name      string
		second    gotypes.Type
		variadic  bool
		wantMatch bool
	}{
		{name: "VariadicMultiValueOperand", second: intType, variadic: true, wantMatch: true},
		{name: "PartialMultiValueOperand", second: gotypes.Typ[gotypes.Invalid], variadic: true, wantMatch: true},
		{name: "IncompatibleMultiValueOperand", second: stringType, variadic: true},
		{name: "NonVariadicMultiValueOperand", second: intType},
	} {
		t.Run(tt.name, func(t *testing.T) {
			expr, err := parser.ParseExpr("use(pair())")
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			info := newTestTypeInfo(nil, nil)
			values := gotypes.NewTuple(
				gotypes.NewVar(token.NoPos, nil, "", intType),
				gotypes.NewVar(token.NoPos, nil, "", tt.second),
			)
			param := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "T", nil), intType)
			var valueType gotypes.Type = intType
			if tt.variadic {
				valueType = gotypes.NewSlice(intType)
			}
			sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{param},
				gotypes.NewTuple(gotypes.NewParam(token.NoPos, nil, "values", valueType)),
				gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "", param)), tt.variadic)

			var inferer CallExprSignatureInferer
			got, checked := inferer.Infer(info, call, nil, sig, sig.Params(), call.Args[0], values)
			require.True(t, checked)
			if tt.wantMatch {
				require.NotNil(t, got)
				assert.Same(t, intType, got.Results().At(0).Type())
			} else {
				assert.Nil(t, got)
			}
		})
	}

	for _, tt := range []struct {
		name, source string
		pointerParam bool
		lowered      bool
		edited       bool
	}{
		{name: "CompositeLiteralAddress", source: "use(Config{}, 1)", pointerParam: true},
		{name: "CompositeLiteralValue", source: "use(Config{}, 1)", lowered: true},
		{name: "ExplicitCompositeTypeArgument", source: "use[Config](Config{}, 1)", pointerParam: true},
		{name: "EditedCompositeLiteral", source: "use(Config{}, 1)", pointerParam: true, edited: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			expr, err := parser.ParseExpr(tt.source)
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			info := newTestTypeInfo(nil, nil)
			config := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, nil, "Config", nil), gotypes.NewStruct(nil, nil), nil)
			result := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "R", nil), anyType())
			typeParams := []*gotypes.TypeParam{result}
			var first gotypes.Type = config
			if indexed, ok := call.Fun.(*ast.IndexExpr); ok {
				name, ok := indexed.Index.(*ast.Ident)
				require.True(t, ok)
				info.Uses[name] = config.Obj()
				param := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "C", nil), anyType())
				typeParams = []*gotypes.TypeParam{param, result}
				first = param
			}
			if tt.pointerParam {
				first = gotypes.NewPointer(first)
			}
			sig := gotypes.NewSignatureType(nil, nil, typeParams, gotypes.NewTuple(
				gotypes.NewParam(token.NoPos, nil, "first", first),
				gotypes.NewParam(token.NoPos, nil, "second", result),
			), gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "", result)), false)
			var recorded gotypes.Type = config
			if tt.lowered {
				recorded = gotypes.NewPointer(config)
			}
			info.Types[call.Args[0]] = gotypes.TypeAndValue{Type: recorded}
			info.Types[call.Args[1]] = gotypes.TypeAndValue{Type: intType}
			var edited ast.Expr
			if tt.edited {
				edited = call.Args[0]
			}

			var inferer CallExprSignatureInferer
			got, checked := inferer.Infer(info, call, nil, sig, sig.Params(), edited, config)
			require.True(t, checked)
			if tt.edited {
				assert.Nil(t, got)
			} else {
				require.NotNil(t, got)
				assert.Same(t, intType, got.Results().At(0).Type())
			}
		})
	}
}

func TestCallExprSignatureInfererInferPartial(t *testing.T) {
	intType := gotypes.Typ[gotypes.Int]
	stringType := gotypes.Typ[gotypes.String]
	for _, tt := range []struct {
		name, source string
		untyped      bool
		template     bool
		pointer      bool
		unknownRecv  bool
		xgox         bool
		indexed      bool
		written      bool
		variadic     bool
		keyword      bool
		want         bool
		fixedFirst   bool
		fixedSecond  bool
		editArg      int
		mayChange    bool
	}{
		{name: "TypedOperand", source: "use(first)", want: true},
		{name: "UntypedOperand", source: "use(first, missing)", untyped: true},
		{name: "EarlierMissingOperand", source: "use(missing, first)", want: true, mayChange: true},
		{name: "EarlierFixedOperand", source: "use(missing, first)", fixedFirst: true, want: true},
		{name: "LaterFixedOperand", source: "use(missing, first)", fixedSecond: true},
		{name: "EditedLastOperand", source: "use(first, first)", editArg: 2, want: true},
		{name: "EditedFirstOperand", source: "use(first, first)", editArg: 1},
		{name: "TemplateReceiver", source: "client.use(missing)", template: true, want: true},
		{name: "TemplateReceiverAddress", source: "client.use(missing)", template: true, pointer: true, want: true},
		{name: "UnknownReceiver", source: "client.use(first)", template: true, unknownRecv: true},
		{name: "XGoxTypeArgument", source: "use(string, first, missing)", xgox: true, written: true, want: true},
		{name: "UnknownXGoxTypeArgument", source: "use(missing, first, missing)", xgox: true},
		{name: "VariadicTail", source: "use(first, missing, first)", variadic: true, want: true},
		{name: "UntypedVariadicOperand", source: "use(missing, first)", untyped: true, fixedFirst: true, variadic: true, want: true},
		{name: "UntypedVariadicOperandAfterMissing", source: "use(missing, first)", untyped: true, variadic: true, want: true, mayChange: true},
		{name: "IndexedKeyword", source: "use[string](missing, count = first)", indexed: true, written: true, keyword: true, want: true},
		{name: "UnknownIndexedKeyword", source: "use[string](first, count = missing)", indexed: true, written: true, keyword: true, want: true},
		{name: "MissingArgumentBeforeKeyword", source: "use[string](count = first)", indexed: true, written: true, keyword: true},
		{name: "KeywordAfterMissingOperand", source: "use(missing, count = first)", keyword: true, want: true, mayChange: true},
		{name: "KeywordAfterFixedOperand", source: "use(missing, count = first)", keyword: true, fixedFirst: true, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			expr, err := parser.ParseExpr(tt.source)
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			info := newTestTypeInfo(nil, nil)
			typ := intType
			if tt.untyped {
				typ = gotypes.Typ[gotypes.UntypedInt]
			}
			record := func(expr ast.Expr) {
				if ident, ok := expr.(*ast.Ident); ok && ident.Name == "first" {
					info.Types[expr] = gotypes.TypeAndValue{Type: typ}
				}
			}
			for _, arg := range call.Args {
				record(arg)
			}
			for _, arg := range call.Kwargs {
				record(arg.Value)
			}
			if tt.template && !tt.unknownRecv {
				selector, ok := call.Fun.(*ast.SelectorExpr)
				require.True(t, ok)
				info.Types[selector.X] = gotypes.TypeAndValue{Type: intType}
			}
			param := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "T", nil), anyType())
			typeParams := []*gotypes.TypeParam{param}
			if tt.indexed || tt.xgox {
				key := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, nil, "K", nil), anyType())
				typeParams = []*gotypes.TypeParam{key, param}
			}
			var first, second gotypes.Type = param, param
			if tt.fixedFirst {
				first = stringType
			}
			if tt.fixedSecond {
				second = stringType
			}
			switch {
			case tt.pointer:
				first = gotypes.NewPointer(param)
			case tt.variadic:
				second = gotypes.NewSlice(param)
			case tt.keyword:
				second = gotypes.NewMap(stringType, param)
			}
			sig := gotypes.NewSignatureType(nil, nil, typeParams, gotypes.NewTuple(
				gotypes.NewParam(token.NoPos, nil, "first", first),
				gotypes.NewParam(token.NoPos, nil, "second", second),
			), gotypes.NewTuple(gotypes.NewVar(token.NoPos, nil, "", param)), tt.variadic)
			offset, count := 0, 0
			if tt.template {
				offset = 1
			}
			if tt.xgox {
				count = 1
			}
			params, ok := normalizedCallExprParams(sig, offset, tt.xgox, count)
			require.True(t, ok)
			var written []gotypes.Type
			if tt.written {
				written = []gotypes.Type{stringType}
			}

			fun := gotypes.NewFunc(token.NoPos, nil, "use", sig)
			var inferer CallExprSignatureInferer
			var edited ast.Expr
			if tt.editArg != 0 {
				edited = call.Args[tt.editArg-1]
			}
			got, mayChange := inferer.InferPartial(info, call, fun, sig, params, edited, written)
			assert.Equal(t, tt.mayChange, mayChange)
			if !tt.want {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, 1, got.Results().Len())
			if tt.mayChange {
				assert.Same(t, anyType(), got.Results().At(0).Type())
			} else {
				assert.Same(t, intType, got.Results().At(0).Type())
			}
			visible := InstantiatedCallExprParams(fun, params, got)
			require.Equal(t, params.Len(), visible.Len())
			if tt.xgox {
				assert.Same(t, params.At(0), visible.At(0))
			}
		})
	}
}

func TestBindCallExprParamsVariadicTail(t *testing.T) {
	intType, stringType := gotypes.Typ[gotypes.Int], gotypes.Typ[gotypes.String]
	for _, tt := range []struct {
		name      string
		tail      []gotypes.Type
		ellipsis  token.Pos
		wantBound bool
	}{
		{name: "LaterOperandSuppliesType", tail: []gotypes.Type{stringType, intType}, wantBound: true},
		{name: "OnlyEditedOperand", tail: []gotypes.Type{stringType}},
		{name: "ExtraOperandBeforeEllipsis", tail: []gotypes.Type{stringType, gotypes.NewSlice(intType)}, ellipsis: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pkg := gotypes.NewPackage("example.com/variadic", "variadic")
			markAsXGoPackage(pkg)
			anyType := gotypes.Universe.Lookup("any").Type()
			key := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "Key", nil), anyType)
			item := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "Item", nil), anyType)
			sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{key, item}, gotypes.NewTuple(
				gotypes.NewParam(token.NoPos, pkg, "key", key),
				gotypes.NewParam(token.NoPos, pkg, "tail", gotypes.NewSlice(item)),
			), nil, true)
			fun := gotypes.NewFunc(token.NoPos, pkg, "XGox_Collect", sig)
			ident := &ast.Ident{Name: "collect"}
			typeArg := &ast.Ident{Name: "int"}
			keyArg := &ast.BasicLit{Kind: token.INT, Value: "1"}
			call := &ast.CallExpr{Fun: ident, Args: []ast.Expr{typeArg, keyArg}, Ellipsis: tt.ellipsis}
			info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{ident: fun, typeArg: gotypes.Universe.Lookup("int")})
			info.Types[keyArg] = gotypes.TypeAndValue{Type: intType}
			for _, typ := range tt.tail {
				arg := &ast.Ident{Name: "value"}
				call.Args = append(call.Args, arg)
				info.Types[arg] = gotypes.TypeAndValue{Type: typ}
			}

			sig, params := ResolveFuncSignatureForCall(info, call, fun)
			bound, ok := BindCallExprParams(info, call, fun, sig, params, 2)
			require.True(t, ok)
			require.Equal(t, 3, bound.Len())
			assert.Same(t, params.At(0), bound.At(0))
			var want gotypes.Type = item
			if tt.wantBound {
				want = intType
			}
			assert.True(t, gotypes.Identical(gotypes.NewSlice(want), bound.At(2).Type()))
		})
	}

	t.Run("BoundReceiver", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/variadic", "variadic")
		markAsXGoPackage(pkg)
		app := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "App", nil), gotypes.NewStruct(nil, nil), nil)
		pkg.Scope().Insert(app.Obj())
		anyType := gotypes.Universe.Lookup("any").Type()
		key := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "Key", nil), anyType)
		item := gotypes.NewTypeParam(gotypes.NewTypeName(token.NoPos, pkg, "Item", nil), anyType)
		tail := gotypes.NewParam(token.NoPos, pkg, "tail", gotypes.NewSlice(item))
		sig := gotypes.NewSignatureType(nil, nil, []*gotypes.TypeParam{key, item}, gotypes.NewTuple(tail), nil, true)
		fun := gotypes.NewFunc(token.NoPos, pkg, "XGot_App_XGox_Collect", sig)
		recv := &ast.Ident{Name: "app"}
		ident := &ast.Ident{Name: "collect"}
		typeArg := &ast.Ident{Name: "int"}
		value := &ast.Ident{Name: "value"}
		call := &ast.CallExpr{Fun: &ast.SelectorExpr{X: recv, Sel: ident}, Args: []ast.Expr{typeArg, value}}
		info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{ident: fun, typeArg: gotypes.Universe.Lookup("int")})
		info.Types[recv] = gotypes.TypeAndValue{Type: app}
		info.Types[value] = gotypes.TypeAndValue{Type: stringType}

		arg, ok := ResolveCallExprArg(info, call, value)
		require.True(t, ok)
		assert.Equal(t, 1, arg.ParamIndex)
		assert.Same(t, tail, arg.Param.Origin())
		assert.Same(t, app, arg.ExpectedType)
	})
}

func TestBindCallExprParamsTemplateReceiver(t *testing.T) {
	const declarations = `package fixture
const XGoPackage = true
type Client[T any] struct{}
var value int
func XGot_Client_Accept(client *Client[int], value int) {}
func XGot_Client_Reject(client string, value int) {}
func XGot_Client_Use[T any](client *Client[T], value T) {}
func XGot_Client_XGox_Select[T any](client Client[T], value T) {}
func XGot_Client_XGox_Require[T ~int](client Client[T], value T) {}
`
	for _, tt := range []struct {
		name, source, function string
		want                   bool
	}{
		{"CompatibleReceiver", "client.accept(value)", "XGot_Client_Accept", true},
		{"IncompatibleReceiver", "client.reject(value)", "XGot_Client_Reject", false},
		{"BeforeFirstArgument", "client.use()", "XGot_Client_Use", true},
		{"MatchingTypeArgument", "client.select(int, value)", "XGot_Client_XGox_Select", true},
		{"ValueAsTypeArgument", "client.select(value, value)", "XGot_Client_XGox_Select", false},
		{"IncompatibleTypeArgument", "client.select(string, value)", "XGot_Client_XGox_Select", false},
		{"UnsatisfiedConstraint", "client.require(string, value)", "XGot_Client_XGox_Require", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := goparser.ParseFile(fset, "fixture.go", declarations, 0)
			require.NoError(t, err)
			pkg, err := new(gotypes.Config).Check("example.com/fixture", fset, []*goast.File{file}, nil)
			require.NoError(t, err)
			intType := gotypes.Typ[gotypes.Int]
			receiver, err := gotypes.Instantiate(nil, pkg.Scope().Lookup("Client").Type(), []gotypes.Type{intType}, true)
			require.NoError(t, err)
			fun, ok := pkg.Scope().Lookup(tt.function).(*gotypes.Func)
			require.True(t, ok)

			expr, err := parser.ParseExpr(tt.source)
			require.NoError(t, err)
			call, ok := expr.(*ast.CallExpr)
			require.True(t, ok)
			sel, ok := call.Fun.(*ast.SelectorExpr)
			require.True(t, ok)
			info := newTestTypeInfo(nil, map[*ast.Ident]gotypes.Object{sel.Sel: fun})
			info.Types[sel.X] = gotypes.TypeAndValue{Type: receiver}
			if len(call.Args) == 2 {
				typeArg, ok := call.Args[0].(*ast.Ident)
				require.True(t, ok)
				obj := pkg.Scope().Lookup(typeArg.Name)
				if obj == nil {
					obj = gotypes.Universe.Lookup(typeArg.Name)
				}
				require.NotNil(t, obj)
				info.Uses[typeArg] = obj
			}

			sig, params := ResolveFuncSignatureForCall(info, call, fun)
			require.NotNil(t, sig)
			bound, ok := BindCallExprParams(info, call, fun, sig, params, -1)
			assert.Equal(t, tt.want, ok)
			if tt.want {
				require.Positive(t, bound.Len())
				assert.Same(t, intType, bound.At(bound.Len()-1).Type())
			} else {
				assert.Same(t, params, bound)
			}
		})
	}
}
