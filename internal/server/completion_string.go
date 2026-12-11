package server

import (
	"bytes"
	gotypes "go/types"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/scanner"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/xgo"
	"github.com/goplus/xgolsw/xgo/xgoutil"
)

// analyzeParsedImportPath finds the import literal at the cursor using the
// parsed import specs before expression analysis.
func (ctx *completionContext) analyzeParsedImportPath() bool {
	for _, spec := range slices.Backward(ctx.astFile.Imports) {
		if spec.Path.Pos() < ctx.sourcePos {
			return ctx.analyzeImportPath(spec.Path)
		}
	}
	return false
}

// analyzeImportPath sets the completion context for a single-line import path
// containing the physical cursor.
func (ctx *completionContext) analyzeImportPath(path *ast.BasicLit) bool {
	start := path.Pos() + 1
	if path.Value == "" || ctx.sourcePos < start {
		return false
	}
	literalEnd := basicLitEnd(ctx.proj.Fset, ctx.astFile, path)
	if ctx.sourcePos > literalEnd {
		return false
	}
	content := ctx.astFile.Code[ctx.tokenFile.Offset(start):ctx.tokenFile.Offset(literalEnd)]
	quote := path.Value[0]
	if quote == '"' {
		content = trimLineEnding(content)
	}
	var closingQuote string
	// An escaped quote at the end of an unfinished string belongs to the content.
	if before, ok := bytes.CutSuffix(content, []byte{quote}); ok &&
		(quote == '`' || (len(before)-len(bytes.TrimRight(before, "\\")))%2 == 0) {
		content = before
	} else {
		closingQuote = string(quote)
	}
	if closingQuote == "" {
		// Padding inside a closed quote is part of the replacement.
		pathContent := bytes.Trim(content, " \t")
		// A quote beyond a possible statement boundary may belong to later source.
		if importPathSuffixStart(pathContent) < len(pathContent) {
			return false
		}
	} else {
		content = content[:importPathSuffixStart(content)]
	}
	end := start + token.Pos(len(content))
	if ctx.sourcePos > end {
		return false
	}
	ctx.kind = completionKindImport
	ctx.importPathRange = RangeForPosEnd(ctx.proj, start, end)
	ctx.importPathClosingQuote = closingQuote
	ctx.stringLit = path
	return true
}

// importPathSuffixStart finds the first possible start of surrounding source
// inside a scanned import string, or returns the length of content.
func importPathSuffixStart(content []byte) int {
	for i, char := range content {
		switch char {
		case ' ', '\t', '\r', '\n', ')', ';', '#':
			return i
		case '/':
			if i+1 < len(content) && (content[i+1] == '/' || content[i+1] == '*') {
				return i
			}
		}
	}
	return len(content)
}

// analyzeRecoveredImportPath finds top-level import paths skipped during parser recovery.
func (ctx *completionContext) analyzeRecoveredImportPath() bool {
	src := ctx.astFile.Code
	prefix := src[:ctx.tokenFile.Offset(ctx.sourcePos)]
	lineStart := bytes.LastIndexAny(prefix, "\r\n") + 1
	if !bytes.ContainsAny(prefix[lineStart:], "\"`") {
		return false
	}

	var s scanner.Scanner
	s.Init(ctx.tokenFile, src, nil, 0)
	var previous, last token.Token
	var closers []token.Token
	var inGroup bool
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF || pos >= ctx.sourcePos {
			return false
		}
		switch tok {
		case token.LPAREN:
			if len(closers) == 0 {
				inGroup = last == token.IMPORT
			}
			closers = append(closers, token.RPAREN)
		case token.LBRACK:
			closers = append(closers, token.RBRACK)
		case token.LBRACE:
			closers = append(closers, token.RBRACE)
		case token.RPAREN, token.RBRACK, token.RBRACE:
			// An unmatched closer does not end the surrounding scope.
			if len(closers) > 0 && closers[len(closers)-1] == tok {
				closers = closers[:len(closers)-1]
				inGroup = inGroup && len(closers) > 0
			}
		case token.STRING:
			beforePath := last
			if last == token.IDENT || last == token.PERIOD {
				beforePath = previous
			}
			singleImport := len(closers) == 0 && beforePath == token.IMPORT
			groupedImport := inGroup && len(closers) == 1 && (beforePath == token.LPAREN || beforePath == token.SEMICOLON)
			if (singleImport || groupedImport) &&
				ctx.analyzeImportPath(&ast.BasicLit{ValuePos: pos, Kind: tok, Value: lit}) {
				return true
			}
		}
		previous, last = last, tok
	}
}

// importPathFilter matches package paths using the spelling of an import prefix.
type importPathFilter struct {
	source            string
	path              string
	componentBoundary bool
}

// textForPath returns filter text for a path matching the import prefix.
func (filter importPathFilter) textForPath(path string) string {
	suffix, ok := strings.CutPrefix(path, filter.path)
	if !ok {
		for prefix := filter.path; prefix != ""; {
			char, size := utf8.DecodeRuneInString(prefix)
			_, width := utf8.DecodeRuneInString(suffix)
			if char == utf8.RuneError && size == 1 {
				// A byte escape can consume part of a UTF-8 character.
				if suffix == "" || suffix[0] != prefix[0] {
					return ""
				}
				width = 1
			} else if !strings.EqualFold(suffix[:width], prefix[:size]) {
				return ""
			}
			prefix, suffix = prefix[size:], suffix[width:]
		}
	}
	if filter.componentBoundary && suffix != "" && !strings.HasPrefix(suffix, "/") {
		return ""
	}
	if suffix != "" && !utf8.RuneStart(suffix[0]) {
		// Spell the remaining bytes as escapes in the UTF-8 filter text.
		quoted := strconv.Quote(suffix)
		suffix = quoted[1 : len(quoted)-1]
	}
	return filter.source + suffix
}

// importPathFilterPrefix preserves escape spelling for client-side matching.
func (ctx *completionContext) importPathFilterPrefix() importPathFilter {
	lit := ctx.stringLit
	if lit.Value[0] != '"' {
		return importPathFilter{}
	}
	cursor := int(ctx.sourcePos - lit.Pos())
	end := 1
	for end < cursor {
		escape := strings.IndexByte(lit.Value[end:cursor], '\\')
		if escape < 0 {
			break
		}
		// Include the entire escape when the cursor falls inside it.
		_, _, tail, err := strconv.UnquoteChar(lit.Value[end+escape:], '"')
		if err != nil {
			return importPathFilter{}
		}
		end = len(lit.Value) - len(tail)
	}
	if end == 1 {
		return importPathFilter{}
	}
	// Keep typed padding in the filter text.
	if end < cursor && (lit.Value[cursor-1] == ' ' || lit.Value[cursor-1] == '\t') {
		end = cursor
	}
	source := lit.Value[1:end]
	decoded, err := strconv.Unquote(`"` + strings.Trim(source, " \t") + `"`)
	if err != nil {
		return importPathFilter{}
	}
	return ctx.canonicalImportFilterPrefix(importPathFilter{source: source, path: decoded})
}

// canonicalImportFilterPrefix matches escaped shorthand against canonical package paths.
func (ctx *completionContext) canonicalImportFilterPrefix(filter importPathFilter) importPathFilter {
	literalPath, err := strconv.Unquote(ctx.stringLit.Value)
	if err != nil {
		return filter
	}
	suffix, ok := strings.CutPrefix(literalPath, filter.path)
	if !ok {
		return filter
	}
	for _, spec := range ctx.astFile.Imports {
		if spec.Path != ctx.stringLit {
			continue
		}
		// Use import paths recorded in the checked snapshot, even after a type error.
		info, _ := ctx.proj.TypeInfo()
		path := compilerImportPath(info, spec)
		if path == "" || path == literalPath {
			break
		}
		componentBoundary := !strings.ContainsRune(filter.path, '/')
		var sourceSuffix string
		// Include the rest of a shorthand component when the cursor splits it.
		if componentBoundary {
			sourceSuffix, _, _ = strings.Cut(suffix, "/")
			suffix = suffix[len(sourceSuffix):]
		}
		if canonical, ok := strings.CutSuffix(path, suffix); ok && canonical != "" {
			return importPathFilter{
				source:            filter.source + sourceSuffix,
				path:              canonical,
				componentBoundary: componentBoundary,
			}
		}
		break
	}
	return filter
}

// setCompletionStringValue configures a literal string candidate, replacing the
// enclosing literal when present so escapes and suffixes are replaced together.
// It reports whether the replacement can use non-overlapping LSP edits.
func (ctx *completionContext) setCompletionStringValue(item *CompletionItem, value string) bool {
	quoted := strconv.Quote(value)
	item.Label = quoted
	// Dollar signs introduce interpolation and dollar escapes in XGo strings.
	quoted = strings.ReplaceAll(quoted, "$", `\x24`)
	item.InsertText = quoted
	item.InsertTextFormat = new(PlainTextTextFormat)
	if !ctx.inStringLit {
		return true
	}
	item.Label = value
	item.InsertText = quoted[1 : len(quoted)-1]
	lit := ctx.stringLit
	// Match the source prefix, including the delimiter covered by the edit.
	delimiter := string(lit.Value[0])
	item.FilterText = delimiter + value + delimiter
	typed := string(ctx.astFile.Code[ctx.tokenFile.Offset(lit.Pos()):ctx.tokenFile.Offset(ctx.sourcePos)])
	if expr, err := parser.ParseExpr(typed + delimiter); err == nil {
		if prefix, ok := xgoutil.StringLitOrConstValue(expr, gotypes.TypeAndValue{}); ok && strings.HasPrefix(value, prefix) {
			item.FilterText = typed + value[len(prefix):] + delimiter
		}
	}
	if delimiter == "`" && strconv.CanBackquote(value) && !strings.ContainsRune(value, '$') {
		quoted = "`" + value + "`"
		item.InsertText = value
	}
	end := basicLitEnd(ctx.proj.Fset, ctx.astFile, lit)
	startPosition := FromPosition(ctx.proj, ctx.astFile, ctx.tokenFile.PositionFor(lit.Pos(), false))
	endPosition := FromPosition(ctx.proj, ctx.astFile, ctx.tokenFile.PositionFor(end, false))
	edit := TextEdit{Range: Range{Start: startPosition, End: endPosition}, NewText: quoted}
	// Completion text edits must stay on the cursor line. Delete the remaining
	// portions of a multiline literal with non-overlapping additional edits.
	position := FromPosition(ctx.proj, ctx.astFile, ctx.tokenFile.PositionFor(ctx.sourcePos, false))
	if startPosition.Line < position.Line {
		edit.Range.Start = Position{Line: position.Line}
		item.FilterText = value
		item.AdditionalTextEdits = append(item.AdditionalTextEdits, TextEdit{Range: Range{Start: startPosition, End: edit.Range.Start}})
	}
	if endPosition.Line > position.Line {
		offsets := ctx.proj.ASTFileLineOffsets(ctx.astFile)
		lineContent := sourceLine(ctx.astFile.Code, offsets, int(position.Line))
		edit.Range.End = Position{Line: position.Line, Character: uint32(UTF16Len(string(lineContent)))}
		item.AdditionalTextEdits = append(item.AdditionalTextEdits, TextEdit{Range: Range{Start: edit.Range.End, End: endPosition}})
	}
	// On an empty interior line, the insertion would overlap the trailing
	// deletion at the same position, which completion edits do not permit.
	if edit.Range.Start == edit.Range.End && len(item.AdditionalTextEdits) > 0 {
		return false
	}
	item.TextEdit = &Or_CompletionItem_textEdit{Value: edit}
	return true
}

// completionASTPosition keeps lookup inside raw literals whose AST end omits
// carriage returns. The original cursor position is retained for source edits.
func completionASTPosition(proj *xgo.Project, astFile *ast.File, pos token.Pos) token.Pos {
	if !bytes.ContainsRune(astFile.Code, '\r') {
		return pos
	}
	astPos := pos
	ast.Inspect(astFile, func(node ast.Node) bool {
		lit, ok := node.(*ast.BasicLit)
		if ok && lit.Kind == token.STRING && strings.HasPrefix(lit.Value, "`") &&
			lit.End() < pos && pos <= basicLitEnd(proj.Fset, astFile, lit) {
			astPos = lit.End()
		}
		return true
	})
	return astPos
}
