package server

import (
	"fmt"
	gotypes "go/types"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgolsw/xgo/xgoutil"
)

// textDocumentDeclaration locates the symbol at the requested position, preferring its original source
// declaration.
//
// See https://microsoft.github.io/language-server-protocol/specifications/lsp/3.18/specification/#textDocument_declaration
func (s *Server) textDocumentDeclaration(params *DeclarationParams) (any, error) {
	return s.documentSymbolLocation(params.TextDocumentPositionParams, true)
}

// textDocumentDefinition locates the symbol at the requested position, preferring the implementation selected
// for an overloaded call.
//
// See https://microsoft.github.io/language-server-protocol/specifications/lsp/3.18/specification/#textDocument_definition
func (s *Server) textDocumentDefinition(params *DefinitionParams) (any, error) {
	return s.documentSymbolLocation(params.TextDocumentPositionParams, false)
}

// documentSymbolLocation finds a symbol's location or its call implementation. With
// preferDeclaration, it tries the source object first, including overload
// groups and reconstructed static members.
func (s *Server) documentSymbolLocation(params TextDocumentPositionParams, preferDeclaration bool) (any, error) {
	proj := s.requestProject()
	filename, err := s.fromDocumentURI(params.TextDocument.URI)
	if err != nil {
		return nil, fmt.Errorf("failed to get file path from document URI %q: %w", params.TextDocument.URI, err)
	}

	astFile, _ := proj.ASTFile(filename)
	if astFile == nil || !astFile.Pos().IsValid() {
		return nil, nil
	}
	position := ToPosition(proj, astFile, params.Position)
	typeInfo, _ := proj.TypeInfo()
	if typeInfo == nil {
		return nil, nil
	}
	astPkg, _ := proj.ASTPackage()

	ident, obj, kwarg := objectAtPosition(proj, typeInfo, astFile, position)
	if xgoutil.IsBlankIdent(ident) || xgoutil.IsSyntheticThisIdent(proj.Fset, typeInfo, astPkg, ident) {
		return nil, nil
	}
	if kwarg == nil {
		var target gotypes.Object
		if preferDeclaration {
			target = typeInfo.SourceObjectOf(ident)
		} else if typeInfo.Overloads[ident] != nil {
			target = callImplementationForIdent(typeInfo, astFile, ident)
		}
		if target != nil && target != obj {
			if loc := s.objectDefinitionLocation(proj, typeInfo, target); loc != nil {
				return *loc, nil
			}
		}
	}
	if obj == nil {
		return nil, nil
	}
	loc := s.objectDefinitionLocation(proj, typeInfo, obj)
	if loc == nil {
		return nil, nil
	}
	return *loc, nil
}

// textDocumentTypeDefinition locates the type declaration for the symbol at the requested position.
//
// See https://microsoft.github.io/language-server-protocol/specifications/lsp/3.18/specification/#textDocument_typeDefinition
func (s *Server) textDocumentTypeDefinition(params *TypeDefinitionParams) (any, error) {
	proj := s.requestProject()
	filename, err := s.fromDocumentURI(params.TextDocument.URI)
	if err != nil {
		return nil, fmt.Errorf("failed to get file path from document URI %q: %w", params.TextDocument.URI, err)
	}

	astFile, _ := proj.ASTFile(filename)
	if astFile == nil || !astFile.Pos().IsValid() {
		return nil, nil
	}
	position := ToPosition(proj, astFile, params.Position)
	typeInfo, _ := expressionTypeInfo(proj)
	if typeInfo == nil {
		return nil, nil
	}
	ident, obj, kwarg := objectAtPosition(proj, typeInfo, astFile, position)
	if obj == nil {
		return nil, nil
	}
	typ := obj.Type()
	if kwarg == nil && ident != nil {
		// The value of an auto-property can differ from the method's
		// signature, including after overload and generic inference.
		expr := ast.Expr(ident)
		for node := range xgoutil.PathEnclosingIntervalNodes(astFile, ident.Pos(), ident.End(), false) {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel == ident {
				expr = selector
				break
			}
		}
		if valueType := typeInfo.TypeOf(expr); xgoutil.IsValidType(valueType) {
			typ = valueType
		}
	}

	// Follow pointer and container elements without expanding named types or aliases.
	// For maps, follow the value type.
	for {
		var typeName *gotypes.TypeName
		switch objType := typ.(type) {
		case *gotypes.Named:
			typeName = objType.Obj()
		case *gotypes.Alias:
			typeName = objType.Obj()
		case interface{ Elem() gotypes.Type }:
			typ = objType.Elem()
			continue
		default:
			return nil, nil
		}

		file, pos := objectSource(proj, typeName)
		if file == nil {
			return nil, nil
		}
		return s.locationForPos(proj, pos), nil
	}
}
