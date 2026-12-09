package server

import (
	"fmt"
	godoc "go/doc"
	gotypes "go/types"
	"strings"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgolsw/xgo"
	"github.com/goplus/xgolsw/xgo/types"
	"github.com/goplus/xgolsw/xgo/xgoutil"
)

// textDocumentHover returns type information, documentation, or a resource preview at the requested position.
//
// See https://microsoft.github.io/language-server-protocol/specifications/lsp/3.18/specification#textDocument_hover
func (s *Server) textDocumentHover(params *HoverParams) (*Hover, error) {
	markupKind := Markdown
	if capabilities, ok := s.hoverClientCapabilities(); ok {
		markupKind = preferredMarkupKind(capabilities.ContentFormat)
	}

	filename, err := s.fromDocumentURI(params.TextDocument.URI)
	if err != nil {
		return nil, fmt.Errorf("failed to get file path from document URI %q: %w", params.TextDocument.URI, err)
	}
	proj := s.requestProject()
	astPkg, _ := proj.ASTPackage()
	if astPkg == nil {
		return nil, nil
	}
	astFile := astPkg.Files[filename]
	if astFile == nil || !astFile.Pos().IsValid() {
		return nil, nil
	}
	position := ToPosition(proj, astFile, params.Position)
	if hover, err := hoverForResource(proj, position, markupKind); hover != nil || err != nil {
		return hover, err
	}
	typeInfo, _ := expressionTypeInfo(proj)
	if typeInfo == nil {
		return nil, nil
	}
	enums, err := enumInfoForProject(proj)
	if err != nil {
		return nil, err
	}
	ctx := &definitionContext{
		proj:         proj,
		typeDisplay:  newTypeDisplay(proj, astFile, PosAt(proj, astFile, params.Position)),
		enumInfo:     enums,
		lookupPkgDoc: s.lookupPkgDoc,
	}
	if hover := hoverForXGoUnit(proj, typeInfo, astFile, position, markupKind); hover != nil {
		return hover, nil
	}
	if tokenFile := xgoutil.NodeTokenFile(proj.Fset, astFile); tokenFile != nil {
		pos := tokenFile.Pos(position.Offset)
		if member := ctx.enumInfo.declarationMemberAt(pos); member != nil {
			def := ctx.definitionForEnumMembers(member)
			return hoverForDefinitions(proj, []symbolDefinition{def}, member.ident, markupKind), nil
		}
		if ident, obj := ctx.enumInfo.regularConstDeclarationAt(pos); ident != nil {
			return hoverForDefinitions(proj, ctx.definitionsFor(obj, ""), ident, markupKind), nil
		}
	}
	ident, obj, kwargTarget := objectAtPosition(proj, typeInfo, astFile, position)
	if kwargTarget != nil {
		return hoverForDefinitions(
			proj, ctx.definitionsForSelection(obj, kwargTarget.receiver), kwargTarget.ident, markupKind,
		), nil
	}
	if ident == nil {
		// Check if the position is within an import declaration.
		// If so, return the package documentation.
		pkgDoc, imp := ctx.importDocumentationAtPosition(typeInfo, astFile, position)
		if pkgDoc == nil {
			return nil, nil
		}
		return &Hover{
			Contents: MarkupContent{
				Kind:  markupKind,
				Value: godoc.Synopsis(pkgDoc.Doc),
			},
			Range: RangeForNode(proj, imp),
		}, nil
	}
	if ident.Name == "this" && xgoutil.IsSyntheticThisIdent(proj.Fset, typeInfo, astPkg, ident) {
		return nil, nil
	}
	defs := ctx.definitionsForIdent(ident)
	_, builtin := obj.(*gotypes.Builtin)
	if len(defs) > 0 && (defs[0].Implementation != nil || builtin) {
		s.describeHoverCallable(ctx, typeInfo, astFile, ident, defs)
	}
	return hoverForDefinitions(proj, defs, ident, markupKind), nil
}

// describeHoverCallable presents source signatures for builtin methods and
// unbound selectors while retaining the declaration's identity.
func (s *Server) describeHoverCallable(ctx *definitionContext, info *types.Info, file *ast.File, ident *ast.Ident, defs []symbolDefinition) {
	callee, selector := callableExprForIdent(file, ident)
	if selector == nil {
		return
	}
	if method, ok := lookupBuiltinMethod(info, selector, s.builtinMethods); ok {
		sig := method.function.Signature()
		defs[0].setOverview(ctx.functionOverview(ident.Name, sig, sig.Params(), 0))
		defs[0].Detail = method.doc
		return
	}
	if isType, _ := xgoutil.IsTypeExpr(info, selector.X); !isType {
		return
	}
	call := &ast.CallExpr{Fun: callee}
	for i := range defs {
		def := &defs[i]
		if def.staticMemberName != "" {
			continue
		}
		if sig, params := xgoutil.ResolveCallableSignatureForCall(info, call, def.Implementation, def.parameterBinding); sig != nil {
			def.Overview = ctx.functionOverview(ident.Name, sig, params, xgoutil.NormalizedCallExprTypeArgCount(def.function(), params))
		}
	}
}

// hoverForDefinitions renders symbol definitions into a hover at node.
func hoverForDefinitions(proj *xgo.Project, defs []symbolDefinition, node ast.Node, markupKind MarkupKind) *Hover {
	if len(defs) == 0 {
		return nil
	}

	separator := ""
	if markupKind == PlainText {
		separator = "\n\n"
	}
	var hoverContent strings.Builder
	for i, def := range defs {
		if i > 0 {
			hoverContent.WriteString(separator)
		}
		hoverContent.WriteString(def.markupContent(markupKind).Value)
	}
	return &Hover{
		Contents: MarkupContent{
			Kind:  markupKind,
			Value: hoverContent.String(),
		},
		Range: RangeForNode(proj, node),
	}
}
