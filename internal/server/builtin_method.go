package server

import (
	"errors"
	"fmt"
	gotypes "go/types"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/cl"
	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgo/x/typesutil"
	"github.com/goplus/xgolsw/xgo"
	"github.com/goplus/xgolsw/xgo/types"
	"github.com/goplus/xgolsw/xgo/xgoutil"
)

// builtinMethod pairs the documented source signature with the compiler binding.
type builtinMethod struct {
	function       *gotypes.Func
	implementation gotypes.Object
	doc            string

	// receiverParam is the first parameter of the promoted builtin's
	// implementation function.
	receiverParam gotypes.Type
}

// builtinMethodGroup contains the bindings checked on a representative receiver.
// The file group also records how to resolve the method through embedding.
type builtinMethodGroup struct {
	methods      map[string]builtinMethod
	fileReceiver gotypes.Type
	pkgPathOsx   string
}

// needsPromotion reports whether the file binding needs to be checked on receiver.
func (g builtinMethodGroup) needsPromotion(receiver gotypes.Type) bool {
	return g.fileReceiver != nil && !gotypes.Identical(receiver, g.fileReceiver)
}

// methodForBinding finds the documented method selected by the compiler under
// its alias name.
func (g builtinMethodGroup) methodForBinding(receiver gotypes.Type, name string, binding gotypes.Object) (builtinMethod, bool) {
	method, ok := g.methods[name]
	if !ok || method.implementation != binding ||
		(g.needsPromotion(receiver) && !gotypes.AssignableTo(receiver, method.receiverParam)) {
		return builtinMethod{}, false
	}
	return method, true
}

// builtinMethodTable indexes the methods by receiver group.
type builtinMethodTable map[string]builtinMethodGroup

const builtinFileReceiverGroup = "*os.File"

// lookupBuiltinMethod finds the documented method selected on a source value.
func lookupBuiltinMethod(info *types.Info, sel *ast.SelectorExpr, load func() builtinMethodTable) (builtinMethod, bool) {
	binding := info.ObjectOf(sel.Sel)
	switch obj := binding.(type) {
	case *gotypes.Builtin:
	case *gotypes.Func:
		if obj.Signature().Recv() != nil {
			return builtinMethod{}, false
		}
	default:
		return builtinMethod{}, false
	}
	receiver := info.TypeOf(sel.X)
	if !xgoutil.IsValidType(receiver) {
		return builtinMethod{}, false
	}
	if isType, _ := xgoutil.IsTypeExpr(info, sel.X); isType {
		return builtinMethod{}, false
	}
	key := builtinMethodReceiver(receiver)
	if key == "" {
		return builtinMethod{}, false
	}
	return load()[key].methodForBinding(receiver, xgoutil.MemberAliasName(sel.Sel.Name), binding)
}

// loadBuiltinMethods checks documented calls against the configured compiler
// and returns the valid bindings alongside any probe or compiler errors.
func loadBuiltinMethods(proj *xgo.Project, source string) (builtinMethodTable, error) {
	const filename = "builtin_methods.xgo"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, source, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	info := typesutil.Info{
		Defs:  make(map[*ast.Ident]gotypes.Object),
		Uses:  make(map[*ast.Ident]gotypes.Object),
		Types: make(map[ast.Expr]gotypes.TypeAndValue),
	}
	_, checkErr := cl.NewPackage("builtin", &ast.Package{Name: "builtin", Files: map[string]*ast.File{filename: file}}, &cl.Config{
		Fset:          fset,
		Importer:      proj,
		Recorder:      typesutil.NewRecorder(&info),
		NoAutoGenMain: true,
	})

	var failures []error
	if checkErr != nil {
		failures = append(failures, checkErr)
	}
	methods := make(builtinMethodTable)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		call, sel := builtinMethodProbeCall(fn)
		if call == nil {
			failures = append(failures, fmt.Errorf("%s: invalid builtin method probe %s", fset.Position(fn.Pos()), fn.Name.Name))
			continue
		}
		implementation := info.Uses[sel.Sel]
		function, ok := info.Defs[fn.Name].(*gotypes.Func)
		result := info.TypeOf(call)
		if !ok || implementation == nil || result == nil {
			// An unavailable optional package may only affect this method.
			if checkErr == nil {
				failures = append(failures, fmt.Errorf("%s: unresolved builtin method probe %s", fset.Position(fn.Pos()), fn.Name.Name))
			}
			continue
		}

		checked := function.Signature()
		sig := builtinMethodSignature(checked, call, result)
		if sig == nil {
			failures = append(failures, fmt.Errorf("%s: signature mismatch in builtin method probe %s", fset.Position(fn.Pos()), fn.Name.Name))
			continue
		}
		receiver := checked.Params().At(0).Type()
		key := builtinMethodReceiver(receiver)
		if key == "" {
			failures = append(failures, fmt.Errorf("%s: unsupported builtin method receiver %s", fset.Position(fn.Pos()), receiver))
			continue
		}
		name := sel.Sel.Name
		group := methods[key]
		if _, exists := group.methods[name]; exists {
			failures = append(failures, fmt.Errorf("%s: duplicate builtin method %s.%s", fset.Position(fn.Pos()), key, name))
			continue
		}

		method := builtinMethod{
			function:       gotypes.NewFunc(token.NoPos, nil, name, sig),
			implementation: implementation,
			doc:            fn.Doc.Text(),
		}
		if key == builtinFileReceiverGroup {
			// Gogen lowers the enumeration protocol to a package function
			// whose first argument receives the file or its enclosing value.
			impl, ok := implementation.(*gotypes.Func)
			if !ok || impl.Pkg() == nil || impl.Signature().Recv() != nil || impl.Signature().Params().Len() == 0 {
				failures = append(failures, fmt.Errorf("%s: invalid file builtin implementation for %s", fset.Position(sel.Pos()), name))
				continue
			}
			method.receiverParam = impl.Signature().Params().At(0).Type()
			group.fileReceiver = receiver
			group.pkgPathOsx = impl.Pkg().Path()
		}
		if group.methods == nil {
			group.methods = make(map[string]builtinMethod)
		}
		group.methods[name] = method
		methods[key] = group
	}
	if len(methods) == 0 && len(failures) == 0 {
		return nil, fmt.Errorf("no builtin method probes in %s", filename)
	}
	return methods, errors.Join(failures...)
}

// builtinMethodProbeCall validates the generated call's receiver and arguments
// against the probe's parameter list.
func builtinMethodProbeCall(fn *ast.FuncDecl) (*ast.CallExpr, *ast.SelectorExpr) {
	params := fn.Type.Params.List
	if fn.Recv != nil || len(params) == 0 || len(params[0].Names) == 0 || fn.Body == nil || len(fn.Body.List) != 1 {
		return nil, nil
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil, nil
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok || fn.Type.Params.NumFields() != len(call.Args)+1 {
		return nil, nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, nil
	}
	firstParam := params[0].Names[0]
	receiver, ok := sel.X.(*ast.Ident)
	if !ok || receiver.Name != firstParam.Name {
		return nil, nil
	}

	i := 0
	for _, field := range params {
		for _, param := range field.Names {
			if param == firstParam {
				continue
			}
			arg, ok := call.Args[i].(*ast.Ident)
			if !ok || arg.Name != param.Name {
				return nil, nil
			}
			i++
		}
	}
	return call, sel
}

// builtinMethodSignature removes the probe's first parameter after verifying
// the result recorded for the call. XGo records that result before checking
// whether the return statement accepts it.
func builtinMethodSignature(probe *gotypes.Signature, call *ast.CallExpr, result gotypes.Type) *gotypes.Signature {
	if probe.Variadic() != call.Ellipsis.IsValid() {
		return nil
	}
	results := probe.Results()
	var want gotypes.Type = results
	if results.Len() == 1 {
		want = results.At(0).Type()
	}
	if results.Len() == 0 || !gotypes.Identical(result, want) {
		return nil
	}
	params := probe.Params()
	methodParams := make([]*gotypes.Var, params.Len()-1)
	for i := range methodParams {
		methodParams[i] = params.At(i + 1)
	}
	return gotypes.NewSignatureType(nil, nil, nil, gotypes.NewTuple(methodParams...), results, probe.Variadic())
}

// builtinMethodReceiver selects the same group for checked probes and source
// selectors. The generator probes []int and chan int for general slice and
// channel size methods, and *os.File for the file enumeration protocol.
func builtinMethodReceiver(receiver gotypes.Type) string {
	receiver = gotypes.Unalias(receiver)
	switch typ := receiver.Underlying().(type) {
	case *gotypes.Basic:
		return gotypes.Default(typ).(*gotypes.Basic).Name()
	case *gotypes.Slice:
		// Gogen recognizes the exact string element type for []string methods.
		if typ.Elem() == gotypes.Typ[gotypes.String] {
			return "[]string"
		}
		return "[]"
	case *gotypes.Chan:
		return "chan"
	case *gotypes.Struct, *gotypes.Pointer:
		if hasOSFileReceiver(receiver, make(map[*gotypes.Struct]bool)) {
			return builtinFileReceiverGroup
		}
	}
	return ""
}

// hasOSFileReceiver finds os.File on the receiver or in its embedded fields.
func hasOSFileReceiver(receiver gotypes.Type, seen map[*gotypes.Struct]bool) bool {
	typ := gotypes.Unalias(xgoutil.DerefType(gotypes.Unalias(receiver)))
	if named, ok := typ.(*gotypes.Named); ok && named.Obj().Name() == "File" && xgoutil.PkgPath(named.Obj().Pkg()) == "os" {
		return true
	}
	structure, ok := typ.Underlying().(*gotypes.Struct)
	if !ok || seen[structure] {
		return false
	}
	seen[structure] = true
	for field := range structure.Fields() {
		if field.Embedded() && hasOSFileReceiver(field.Type(), seen) {
			return true
		}
	}
	return false
}
