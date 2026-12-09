package xgo

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgo/x/typesutil"
	"github.com/qiniu/x/errors"
)

// IsUnsupportedImport reports whether path is excluded from direct source imports.
func (p *Project) IsUnsupportedImport(path string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return slices.Contains(p.unsupportedImports, path)
}

// SetUnsupportedImports replaces the restricted source import paths.
// As with SetModule, finish work on this project or use a snapshot before reconfiguring it.
func (p *Project) SetUnsupportedImports(paths []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if slices.Equal(p.unsupportedImports, paths) {
		return
	}
	p.unsupportedImports = slices.Clone(paths)
	p.invalidateConfiguration()
}

// fileForTypeCheck omits restricted source imports from the compiler's input.
// The source AST retains the imports for editor features. The compiler still
// uses the regular importer for framework packages and their dependencies.
func (p *Project) fileForTypeCheck(file *ast.File, diagnostics *errors.List) *ast.File {
	var restricted map[*ast.ImportSpec]struct{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || !p.IsUnsupportedImport(path) {
			continue
		}
		if restricted == nil {
			restricted = make(map[*ast.ImportSpec]struct{})
		}
		restricted[spec] = struct{}{}
		diagnostics.Add(typesutil.Error{
			Fset: p.Fset,
			Pos:  spec.Path.Pos(),
			End:  spec.Path.End(),
			Msg:  fmt.Sprintf("cannot import %q: package is not supported in this environment", path),
		})
	}
	if len(restricted) == 0 {
		return file
	}

	input := *file
	input.Imports = slices.DeleteFunc(slices.Clone(file.Imports), func(spec *ast.ImportSpec) bool {
		_, denied := restricted[spec]
		return denied
	})
	input.Decls = slices.Clone(file.Decls)
	for i, decl := range input.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.IMPORT {
			continue
		}
		allowed := slices.DeleteFunc(slices.Clone(group.Specs), func(spec ast.Spec) bool {
			imp, ok := spec.(*ast.ImportSpec)
			_, denied := restricted[imp]
			return ok && denied
		})
		if len(allowed) == len(group.Specs) {
			continue
		}
		filtered := *group
		filtered.Specs = allowed
		if !filtered.Rparen.IsValid() {
			// An empty group preserves the source span, including in import-only files.
			filtered.Lparen = group.Pos() + token.Pos(len("import"))
			filtered.Rparen = group.End() - 1
		}
		input.Decls[i] = &filtered
	}
	return &input
}
