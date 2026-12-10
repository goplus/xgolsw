/*
 * Copyright (c) 2026 The XGo Authors (xgo.dev). All rights reserved.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package server

import (
	gotypes "go/types"
	"iter"
	"slices"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/analysis/ast/astutil"
	"github.com/goplus/xgolsw/xgo/types"
	"github.com/goplus/xgolsw/xgo/xgoutil"
)

// callableExprForIdent returns the callable spelling around ident, preserving
// its selector and explicit type arguments.
func callableExprForIdent(file *ast.File, ident *ast.Ident) (ast.Expr, *ast.SelectorExpr) {
	var callee ast.Expr = ident
	var selector *ast.SelectorExpr
	for node := range xgoutil.PathEnclosingIntervalNodes(file, ident.Pos(), ident.End(), false) {
		expr, ok := node.(ast.Expr)
		if !ok || xgoutil.CallExprFunIdent(&ast.CallExpr{Fun: expr}) != ident {
			break
		}
		callee = expr
		if sel, ok := expr.(*ast.SelectorExpr); ok {
			selector = sel
		}
	}
	return callee, selector
}

// callImplementationForIdent returns the implementation when ident names the
// callee of an explicit or implicit call.
func callImplementationForIdent(info *types.Info, file *ast.File, ident *ast.Ident) gotypes.Object {
	if selected := info.SelectedOverloads[ident]; selected.Implementation != nil {
		return selected.Implementation
	}
	for node := range xgoutil.PathEnclosingIntervalNodes(file, ident.Pos(), ident.End(), false) {
		call := callExprFromNode(info, node)
		if call == nil {
			continue
		}
		if xgoutil.CallExprFunIdent(call) == ident {
			return xgoutil.CallExprImplementation(info, call)
		}
		break
	}
	return nil
}

// callExprFromNode returns the call expression represented by node.
func callExprFromNode(typeInfo *types.Info, node ast.Node) *ast.CallExpr {
	switch node := node.(type) {
	case *ast.CallExpr:
		return node
	case *ast.FuncDecorator:
		return &node.CallExpr
	case *ast.BranchStmt:
		return xgoutil.CreateCallExprFromBranchStmt(typeInfo, node)
	default:
		return nil
	}
}

// funcDecoratorParams returns the source-visible parameters of a valid
// decorator function signature.
func funcDecoratorParams(sig *gotypes.Signature) (*gotypes.Tuple, bool) {
	params := sig.Params()
	if params.Len() == 0 {
		return nil, false
	}

	fn, ok := gotypes.Unalias(params.At(params.Len() - 1).Type()).(*gotypes.Signature)
	if !ok || fn.Params().Len() != 0 {
		return nil, false
	}
	switch fn.Results().Len() {
	case 0:
	case 1:
		errorType := gotypes.Universe.Lookup("error").Type()
		if gotypes.Unalias(fn.Results().At(0).Type()) != errorType {
			return nil, false
		}
	default:
		return nil, false
	}

	visible := make([]*gotypes.Var, params.Len()-1)
	for i := range visible {
		visible[i] = params.At(i)
	}
	return gotypes.NewTuple(visible...), true
}

// callArgValueTypes yields call argument values and their resolved target types,
// including elements of XGo collection and tuple literals.
func callArgValueTypes(typeInfo *types.Info, call *ast.CallExpr) iter.Seq2[ast.Expr, gotypes.Type] {
	return func(yield func(ast.Expr, gotypes.Type) bool) {
		for expr, typ := range builtinArgValueTypes(typeInfo, call) {
			if !yield(astutil.Unparen(expr), typ) {
				return
			}
		}
		for arg := range resolvedCallExprArgs(typeInfo, call) {
			for expr, typ := range valueElementTypes(typeInfo, arg.Arg, arg.ExpectedType) {
				if !yield(astutil.Unparen(expr), typ) {
					return
				}
			}
		}
	}
}

// callOverload is one implementation and its source-visible call signature.
type callOverload struct {
	object    gotypes.Object
	signature *gotypes.Signature
	params    *gotypes.Tuple
}

// function returns the implementation's function declaration, if it has one.
func (o callOverload) function() *gotypes.Func {
	fun, _ := o.object.(*gotypes.Func)
	return fun
}

// args maps the written arguments to the candidate's parameters.
func (o callOverload) args(info *types.Info, call *ast.CallExpr) iter.Seq[xgoutil.ResolvedCallExprArg] {
	return xgoutil.ResolvedCallExprArgsForSignature(info, call, o.function(), o.signature, o.params)
}

// bindTypeArgs resolves the candidate's value parameter types from the call.
func (o callOverload) bindTypeArgs(info *types.Info, call *ast.CallExpr, skipArgIndex int) (callOverload, bool) {
	params, ok := xgoutil.BindCallExprParams(info, call, o.function(), o.signature, o.params, skipArgIndex)
	o.params = params
	return o, ok
}

// withInstance applies an instantiated signature to the source-visible
// parameter slots of the original call.
func (o callOverload) withInstance(sig *gotypes.Signature) callOverload {
	o.params = xgoutil.InstantiatedCallExprParams(o.function(), o.params, sig)
	o.signature = sig
	return o
}

// expandsCallResults reports whether a single written argument can supply
// several values to this signature.
func (o callOverload) expandsCallResults(info *types.Info, call *ast.CallExpr) bool {
	typeArgs := xgoutil.NormalizedCallExprTypeArgCount(o.function(), o.params)
	count := o.params.Len() - typeArgs
	variadic := o.signature.Variadic()
	if count < 2 && !variadic {
		return false
	}
	// Gogen checks arity during inference before it expands the sole operand.
	if o.signature.TypeParams().Len() > typeArgs && (!variadic || count > 2) {
		return false
	}
	// Bound templates insert a receiver before the written argument.
	if _, bound := xgoutil.CallExprTemplateReceiver(info, call, o.function(), o.signature, o.params); bound {
		return false
	}
	// Builtin methods also insert a receiver before the written argument.
	if info.BuiltinMethodSignatures[call] != nil {
		return false
	}
	if _, autoclosure := xgoutil.AutoclosureParamResultType(o.params.At(typeArgs)); autoclosure {
		return false
	}
	// Gogen adds missing optional arguments before checking for a sole tuple.
	fixed := count
	if variadic {
		fixed--
	}
	return fixed <= 1 || xgoutil.RequiredParamCount(info, o.signature, o.params, typeArgs)-typeArgs > 1
}

// acceptsAnyCallResults reports whether a variadic signature imposes no
// constraints on the types or number of a nested call's results.
func (o callOverload) acceptsAnyCallResults() bool {
	typeArgs := xgoutil.NormalizedCallExprTypeArgCount(o.function(), o.params)
	if !o.signature.Variadic() || o.params.Len()-typeArgs != 1 || o.signature.TypeParams().Len() > typeArgs {
		return false
	}
	slice, ok := o.params.At(typeArgs).Type().(*gotypes.Slice)
	return ok && gotypes.AssignableTo(gotypes.Universe.Lookup("any").Type(), slice.Elem())
}

// matchesCallResults checks the nested call as an argument to the candidate.
// Generic inference receives multiple results as one operand before expansion.
func (o callOverload) matchesCallResults(info *types.Info, inferer *xgoutil.CallExprSignatureInferer, call *ast.CallExpr, arg ast.Expr, results *gotypes.Tuple) bool {
	count := results.Len()
	typeArgs := xgoutil.NormalizedCallExprTypeArgCount(o.function(), o.params)
	paramCount := o.params.Len() - typeArgs
	if count == 0 || paramCount == 0 {
		return false
	}
	if count == 1 {
		bound, want, ok := o.matchSourceArgs(info, inferer, call, arg, true, nil)
		return ok && bound.matchesArgumentResult(info, inferer, call, arg, results.At(0).Type(), want)
	}
	args, _ := xgoutil.CallExprArgsForSignature(info, call, o.signature, o.params)
	if len(args) != typeArgs+1 || !o.expandsCallResults(info, call) || (!o.signature.Variadic() && count != paramCount) ||
		(o.signature.Variadic() && count < paramCount-1) {
		return false
	}
	if o.signature.TypeParams().Len() > typeArgs {
		operand := results
		var values []*gotypes.Var
		for i := range count {
			if _, pending := results.At(i).Type().(*unresolvedCallResult); pending {
				if values == nil {
					values = slices.Collect(results.Variables())
				}
				values[i] = gotypes.NewVar(token.NoPos, nil, "", gotypes.Typ[gotypes.Invalid])
			}
		}
		if values != nil {
			// Preserve the tuple shape for inference and check pending results below.
			operand = gotypes.NewTuple(values...)
		}
		instance, _ := inferer.Infer(info, call, o.function(), o.signature, o.params, arg, operand)
		if instance == nil || values == nil {
			return instance != nil
		}
		o = o.withInstance(instance)
	}
	return callResultTupleMatches(info, results, func(i int) gotypes.Type {
		return callExprParamType(o.signature, o.params, typeArgs+i, true)
	}, callResultRequirements{})
}

// matchesArgumentResult checks a replacement against the inferred call or its
// expected argument type when inference is unavailable.
func (o callOverload) matchesArgumentResult(info *types.Info, inferer *xgoutil.CallExprSignatureInferer,
	call *ast.CallExpr, arg ast.Expr, result, want gotypes.Type,
) bool {
	if _, unresolved := result.(*unresolvedCallResult); unresolved {
		return callResultValueMatches(info, result, want, nil)
	}
	if sig := o.signature; sig != nil {
		if instance, checked := inferer.Infer(info, call, o.function(), sig, o.params, arg, result); checked {
			return instance != nil
		}
	}
	return xgoutil.CallValueTypeMatches(info, gotypes.TypeAndValue{Type: result}, want)
}

// pendingArgumentType uses independently typed operands before a pending
// argument. Later operands can still be affected by the edited result.
func (o callOverload) pendingArgumentType(info *types.Info, inferer *xgoutil.CallExprSignatureInferer, call *ast.CallExpr, arg ast.Expr, want gotypes.Type) gotypes.Type {
	sig := o.signature
	if sig == nil || sig.TypeParams().Len() == 0 {
		return want
	}
	args, _ := xgoutil.CallExprArgsForSignature(info, call, sig, o.params)
	index := xgoutil.SourceExprIndex(args, arg)
	if index < 0 || slices.ContainsFunc(args[:index], func(operand ast.Expr) bool {
		return !hasIndependentCallOperandType(info, operand)
	}) {
		return want
	}
	inferred, mayChange := inferer.InferPartial(info, call, o.function(), sig, o.params, arg, nil)
	if inferred != nil && !mayChange {
		for param := range o.withInstance(inferred).args(info, call) {
			if param.Arg == arg {
				return param.ExpectedType
			}
		}
	}
	return want
}

// callExprOverloads returns the resolved candidates of a reconstructed
// overload or static callable, in compiler resolution order.
func callExprOverloads(typeInfo *types.Info, callExpr *ast.CallExpr) []callOverload {
	implementations := xgoutil.CallExprOverloadImplementations(typeInfo, callExpr)
	if implementations == nil {
		return nil
	}
	var overloads []callOverload
	for obj, binding := range implementations {
		if sig, params := xgoutil.ResolveCallableSignatureForCall(typeInfo, callExpr, obj, binding); sig != nil {
			overloads = append(overloads, callOverload{object: obj, signature: sig, params: params})
		}
	}
	return overloads
}

// callOverloadsForResultArity mirrors Gogen's two-result check when the outer
// call can select an overload with that arity.
func callOverloadsForResultArity(overloads []callOverload, call *ast.CallExpr, path []ast.Node) []callOverload {
	if len(overloads) < 2 {
		return overloads
	}
	index := slices.Index(path, ast.Node(call))
	if index < 0 || compilerCallLHS(path[index:]) != 2 {
		return overloads
	}
	matches := overloads[:0]
	for _, overload := range overloads {
		if overload.signature.Results().Len() == 2 {
			matches = append(matches, overload)
		}
	}
	if len(matches) != 0 {
		return matches
	}
	return overloads
}

// matchArgs checks the call against the candidate and returns the bound
// parameters and the expected type of the edited argument. A nil edited
// expression checks every argument. Each candidate resolves the argument position.
func (o callOverload) matchArgs(typeInfo *types.Info, call *ast.CallExpr, edited ast.Expr) (callOverload, gotypes.Type, bool) {
	var inferer xgoutil.CallExprSignatureInferer
	return o.matchSourceArgs(typeInfo, &inferer, call, edited, false, nil)
}

// matchSourceArgs also checks the minimum arity when the written argument list
// is complete. Argument completion and signature help allow missing operands.
// A custom matcher uses the parameter types already bound by the caller.
func (o callOverload) matchSourceArgs(typeInfo *types.Info, inferer *xgoutil.CallExprSignatureInferer,
	call *ast.CallExpr, edited ast.Expr, complete bool, matchValue func(*types.Info, xgoutil.ResolvedCallExprArg) bool,
) (callOverload, gotypes.Type, bool) {
	args, _ := xgoutil.CallExprArgsForSignature(typeInfo, call, o.signature, o.params)
	ellipsis := call.Ellipsis.IsValid()
	count := callArgumentSlots(call, args)
	if ellipsis && (!o.signature.Variadic() || count != o.params.Len()) {
		return o, nil, false
	}
	skipArgIndex := -1
	if edited != nil {
		skipArgIndex = xgoutil.SourceExprIndex(args, edited)
		if skipArgIndex < 0 {
			if i := slices.IndexFunc(call.Kwargs, func(kwarg *ast.KwargExpr) bool { return kwarg.Value == edited }); i >= 0 {
				skipArgIndex = len(args) + i
			}
		}
	}
	if typeInfo != nil && skipArgIndex != 0 && len(args) == 1 && len(call.Kwargs) == 0 && !ellipsis {
		if results, ok := typeInfo.TypeOf(args[0]).(*gotypes.Tuple); ok && results.Len() > 1 {
			return o, nil, o.matchesCallResults(typeInfo, inferer, call, args[0], results)
		}
	}
	if !o.signature.Variadic() && count > o.params.Len() {
		return o, nil, false
	}
	bound := o
	if matchValue == nil {
		var ok bool
		bound, ok = o.bindTypeArgs(typeInfo, call, skipArgIndex)
		if !ok {
			return o, nil, false
		}
		matchValue = callArgumentMatches
	}
	if complete {
		typeArgs := xgoutil.NormalizedCallExprTypeArgCount(bound.function(), bound.params)
		if count < xgoutil.RequiredParamCount(typeInfo, bound.signature, bound.params, typeArgs) {
			return bound, nil, false
		}
	}

	argCount := 0
	var expectedType gotypes.Type
	for arg := range bound.args(typeInfo, call) {
		argCount++
		if arg.ArgIndex == skipArgIndex {
			expectedType = arg.ExpectedType
			continue
		}
		if arg.IsTypeArg() {
			continue
		}
		if !matchValue(typeInfo, arg) {
			return bound, nil, false
		}
	}
	return bound, expectedType, argCount == len(args)+len(call.Kwargs)
}

// callArgumentMatches checks a value against its resolved parameter.
func callArgumentMatches(info *types.Info, arg xgoutil.ResolvedCallExprArg) bool {
	return callValueArgMatchesType(info, arg.Arg, arg.ExpectedType, arg.KwargTarget)
}

// callArgumentSlots counts the lowered operands after any tuple literal
// expansion. All keyword arguments share one slot.
func callArgumentSlots(call *ast.CallExpr, args []ast.Expr) int {
	if len(call.Kwargs) != 0 {
		return len(args) + 1
	}
	return len(args)
}

// matchArgumentType resolves the edited argument for result filtering.
func (o callOverload) matchArgumentType(info *types.Info, call *ast.CallExpr, arg ast.Expr, tuple *ast.TupleLit) gotypes.Type {
	target := arg
	if tuple != nil {
		args, _ := xgoutil.CallExprArgsForSignature(info, call, o.signature, o.params)
		if xgoutil.SourceExprIndex(args, tuple) >= 0 {
			target = tuple
		}
	}
	_, want, ok := o.matchArgs(info, call, target)
	if !ok && target == arg && o.signature.TypeParams().Len() != 0 {
		// A replacement can bind the types used to check the other operands.
		for param := range o.args(info, call) {
			if param.Arg == arg && !param.IsTypeArg() {
				return param.ExpectedType
			}
		}
	}
	if !ok {
		return nil
	}
	if target == arg {
		return want
	}
	for i, element := range tuple.Elts {
		if element != arg && !callValueArgMatchesType(info, element, tupleElementType(want, i), nil) {
			return nil
		}
	}
	return tupleElementType(want, xgoutil.SourceExprIndex(tuple.Elts, arg))
}

// callValueArgMatchesType checks a written value argument during candidate filtering.
func callValueArgMatchesType(typeInfo *types.Info, arg ast.Expr, want gotypes.Type, keyword *xgoutil.ResolvedCallExprKwargTarget) bool {
	if want == nil {
		return false
	}
	switch arg := arg.(type) {
	case *ast.CompositeLit:
		if arg.Type != nil {
			typ := typeInfo.TypeOf(arg.Type)
			if !xgoutil.IsValidType(typ) {
				typ = typeInfo.TypeOf(arg)
			}
			if xgoutil.IsValidType(typ) {
				value := gotypes.TypeAndValue{Type: xgoutil.CallCompositeLiteralType(typ, want)}
				return xgoutil.CallValueTypeMatches(typeInfo, value, want)
			}
		} else {
			container := want.Underlying()
			if ptr, ok := want.(*gotypes.Pointer); ok {
				if structure, ok := ptr.Elem().Underlying().(*gotypes.Struct); ok {
					container = structure
				}
			}
			switch container.(type) {
			case *gotypes.Struct, *gotypes.Map:
				var recordedStruct bool
				if actual := xgoutil.DerefType(typeInfo.TypeOf(arg)); xgoutil.IsValidType(actual) {
					_, recordedStruct = actual.Underlying().(*gotypes.Struct)
				}
				for i, element := range arg.Elts {
					keyType, valueType := compositeElementTypes(container, i, element)
					if pair, ok := element.(*ast.KeyValueExpr); ok {
						// A recorded struct field name does not describe the
						// value it would have as a map key.
						if keyType != nil && !recordedStruct && !callValueArgMatchesType(typeInfo, pair.Key, keyType, nil) {
							return false
						}
						element = pair.Value
					} else if keyType != nil {
						return false
					}
					if !callValueArgMatchesType(typeInfo, element, valueType, nil) {
						return false
					}
				}
				return true
			}
		}
	case *ast.TupleLit:
		if tuple, ok := want.Underlying().(*gotypes.Struct); ok {
			if len(arg.Elts) != 0 && len(arg.Elts) != tuple.NumFields() {
				return false
			}
			for i, elt := range arg.Elts {
				value := typeInfo.Types[elt]
				value.Type = typeInfo.TypeOf(elt)
				if xgoutil.IsValidType(value.Type) && !xgoutil.CallValueTypeMatches(typeInfo, value, tuple.Field(i).Type()) {
					return false
				}
			}
			return true
		}
	case *ast.SliceLit:
		if slice, ok := want.Underlying().(*gotypes.Slice); ok {
			// XGo rebuilds the literal with the candidate's slice type.
			for _, elt := range arg.Elts {
				value := typeInfo.Types[elt]
				value.Type = typeInfo.TypeOf(elt)
				if xgoutil.IsValidType(value.Type) && !xgoutil.CallValueTypeMatches(typeInfo, value, slice.Elem()) {
					return false
				}
			}
			return true
		}
	case *ast.LambdaExpr:
		// XGo lowers both lambda forms to non-variadic closures.
		sig := signatureType(want)
		return sig != nil && !sig.Variadic() && len(arg.Lhs) == sig.Params().Len()
	case *ast.ArrowExpr:
		sig := signatureType(want)
		if sig == nil || sig.Variadic() || len(arg.Lhs) != sig.Params().Len() || len(arg.Rhs) != sig.Results().Len() {
			return false
		}
		if typeInfo == nil {
			return true
		}
		for i, result := range arg.Rhs {
			// A literal keeps its type across compiler attempts with different callback parameters.
			if lit, ok := astutil.Unparen(result).(*ast.BasicLit); ok &&
				!callValueArgMatchesType(typeInfo, lit, sig.Results().At(i).Type(), nil) {
				return false
			}
		}
		return true
	case *ast.NumberUnitLit:
		typ := xgoUnitArgumentType(want, keyword)
		if _, unbound := typ.(*gotypes.TypeParam); unbound {
			return true
		}
		_, found := xgoutil.UnitSpecForType(typ, arg.Unit)
		return found
	}
	if isType, _ := xgoutil.IsTypeExpr(typeInfo, arg); isType {
		// Gogen materializes a type expression as a reflect.Type argument.
		named, ok := want.(*gotypes.Named)
		return ok && named.Obj().Name() == "Type" && xgoutil.PkgPath(named.Obj().Pkg()) == "reflect"
	}

	actual := typeInfo.Types[arg]
	actual.Type = typeInfo.TypeOf(arg)
	if !xgoutil.IsValidType(actual.Type) {
		return true
	}
	return xgoutil.CallValueTypeMatches(typeInfo, actual, want)
}

// expectedTypesForCallArg returns expected types when target is a direct
// call argument.
func expectedTypesForCallArg(
	typeInfo *types.Info,
	call *ast.CallExpr,
	target ast.Expr,
) ([]gotypes.Type, bool) {
	expected := builtinArgTypes(typeInfo, call, xgoutil.SourceExprIndex(call.Args, target))

	if arg, ok := xgoutil.ResolveCallExprArg(typeInfo, call, target); ok {
		expected = append(expected, validExpectedType(arg.ExpectedType)...)
	} else if _, sig, _ := xgoutil.ResolveCallExprSignature(typeInfo, call); sig == nil {
		for _, overload := range callExprOverloads(typeInfo, call) {
			if _, typ, matches := overload.matchArgs(typeInfo, call, target); matches {
				expected = append(expected, validExpectedType(typ)...)
			}
		}
	}
	allowConversion := false
	if len(call.Args) == 1 && call.Args[0] == target {
		if tv := typeInfo.Types[xgoutil.CallExprFun(call)]; tv.IsType() && xgoutil.IsValidType(tv.Type) {
			expected = append(expected, gotypes.Unalias(tv.Type))
			allowConversion = true
		}
	}
	return deduplicateTypes(expected), allowConversion
}
