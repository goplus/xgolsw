package main

import (
	"archive/zip"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/analysis/ast/astutil"
	"github.com/goplus/xgolsw/xgo/xgoutil"
)

// writeBuiltinMethods generates probes from builtin/doc.xgo in the selected
// XGo module. The documentation directory has no Go package to export.
func writeBuiltinMethods(zw *zip.Writer) error {
	dir, err := execGo("list", "-mod=readonly", "-m", "-f", "{{.Dir}}", "github.com/goplus/xgo")
	if err != nil {
		return fmt.Errorf("failed to locate XGo builtin documentation: %w", err)
	}
	xgoDir := strings.TrimSpace(string(dir))
	if xgoDir == "" {
		return fmt.Errorf("source directory for the selected XGo module is unavailable")
	}
	source, err := builtinMethodCalls(filepath.Join(xgoDir, "builtin", "doc.xgo"))
	if err != nil {
		return err
	}

	file, err := zw.Create("builtin_methods.xgo")
	if err != nil {
		return err
	}
	_, err = io.WriteString(file, source)
	return err
}

// builtinMethodCalls generates calls with the signatures and comments of the
// documented methods. The server uses these calls to check compiler bindings.
func builtinMethodCalls(filename string) (string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, nil, parser.ParseComments)
	if err != nil {
		return "", fmt.Errorf("failed to parse XGo builtin documentation: %w", err)
	}
	positions := fset.File(file.Pos())
	text := func(start, end token.Pos) string {
		return string(file.Code[positions.Offset(start):positions.Offset(end)])
	}
	importNames := make([]string, len(file.Imports))
	var ioName string
	for i, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return "", fmt.Errorf("invalid import in XGo builtin documentation: %w", err)
		}
		var name string
		if spec.Name != nil {
			name = spec.Name.Name
		} else {
			output, err := execGo("list", "-f", "{{.Name}}", importPath)
			if err != nil {
				return "", fmt.Errorf("failed to resolve XGo builtin documentation import %q: %w", importPath, err)
			}
			name = strings.TrimSpace(string(output))
		}
		importNames[i] = name
		if importPath == "io" {
			ioName = name
		}
	}

	var methods strings.Builder
	count := 0
	imports := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil {
			continue
		}

		if len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 || fn.Recv.List[0].Names[0].Name == "_" {
			return "", fmt.Errorf("%s: builtin method %q requires one named receiver", fset.Position(fn.Pos()), fn.Name.Name)
		}
		if fn.Type.Results.NumFields() == 0 {
			return "", fmt.Errorf("%s: builtin method %q requires a result", fset.Position(fn.Pos()), fn.Name.Name)
		}
		field := fn.Recv.List[0]
		receiver := text(field.Type.Pos(), field.Type.End())
		collectBuiltinMethodImports(fn.Type, imports)
		if fn.Name.Name == "XGo_Enum" && isBuiltinReader(field.Type, ioName) {
			// Gogen registers the documented enumeration protocol on *os.File.
			receiver = "*os.File"
			imports["os"] = true
		} else {
			collectBuiltinMethodImports(field.Type, imports)
		}
		name := xgoutil.MemberAliasName(fn.Name.Name)
		params := fn.Type.Params
		paramText := strings.TrimSpace(text(params.Opening+1, params.Closing))
		if paramText != "" {
			paramText = ", " + paramText
		}
		results := text(params.End(), fn.Type.End())
		var args []string
		for _, param := range params.List {
			if len(param.Names) == 0 {
				return "", fmt.Errorf("%s: builtin method %q has an unnamed parameter", fset.Position(param.Pos()), fn.Name.Name)
			}
			for _, ident := range param.Names {
				if ident.Name == "_" {
					return "", fmt.Errorf("%s: builtin method %q has a blank parameter", fset.Position(ident.Pos()), fn.Name.Name)
				}
				args = append(args, ident.Name)
			}
			if _, variadic := param.Type.(*ast.Ellipsis); variadic {
				args[len(args)-1] += "..."
			}
		}
		receiverName := field.Names[0].Name
		arguments := strings.Join(args, ", ")
		appendCall := func(receiver string) {
			if fn.Doc != nil {
				methods.WriteString(text(fn.Doc.Pos(), fn.Doc.End()))
				methods.WriteByte('\n')
			}
			fmt.Fprintf(&methods, "func BuiltinMethod%d(%s %s%s)%s { return %s.%s(%s) }\n\n",
				count, receiverName, receiver, paramText, results, receiverName, name, arguments)
			count++
		}

		appendCall(receiver)
		if (name == "len" || name == "cap") && isBuiltinStringSlice(field.Type) {
			// The same size methods also apply to other slice types.
			appendCall("[]int")
			if name == "len" {
				appendCall("chan int")
			}
		}
	}
	if count == 0 {
		return "", fmt.Errorf("no builtin methods in %q", filename)
	}

	var source strings.Builder
	source.WriteString("package builtin\n\n")
	for i, spec := range file.Imports {
		name := importNames[i]
		if imports[name] {
			fmt.Fprintln(&source, "import "+text(spec.Pos(), spec.End()))
			delete(imports, name)
		}
	}
	if imports["os"] {
		fmt.Fprintln(&source, `import "os"`)
	}
	source.WriteByte('\n')
	source.WriteString(methods.String())
	return source.String(), nil
}

// isBuiltinReader reports whether expr denotes the documented io.Reader receiver.
func isBuiltinReader(expr ast.Expr, ioName string) bool {
	sel, ok := astutil.Unparen(expr).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Reader" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == ioName
}

// isBuiltinStringSlice reports whether expr is the documented []string receiver.
func isBuiltinStringSlice(expr ast.Expr) bool {
	slice, ok := astutil.Unparen(expr).(*ast.ArrayType)
	if !ok || slice.Len != nil {
		return false
	}
	elem, ok := astutil.Unparen(slice.Elt).(*ast.Ident)
	return ok && elem.Name == "string"
}

// collectBuiltinMethodImports finds package qualifiers referenced by a method's types.
func collectBuiltinMethodImports(node ast.Node, imports map[string]bool) {
	ast.Inspect(node, func(node ast.Node) bool {
		if sel, ok := node.(*ast.SelectorExpr); ok {
			if ident, ok := sel.X.(*ast.Ident); ok {
				imports[ident.Name] = true
			}
		}
		return true
	})
}
