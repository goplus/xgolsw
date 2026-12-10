package server

import (
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"slices"
	"strconv"
	"sync"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/scanner"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgo/x/typesutil"
	"github.com/goplus/xgolsw/internal/analysis/ast/inspector"
	"github.com/goplus/xgolsw/internal/analysis/passes/inspect"
	"github.com/goplus/xgolsw/internal/analysis/protocol"
	"github.com/goplus/xgolsw/xgo"
	"github.com/goplus/xgolsw/xgo/types"
	"github.com/goplus/xgolsw/xgo/xgoutil"
	xerrors "github.com/qiniu/x/errors"
)

// diagnosticResult contains diagnostic messages for project documents.
// Cached results are immutable after collection.
type diagnosticResult struct {
	// diagnostics stores diagnostic messages for each document.
	diagnostics map[DocumentURI][]Diagnostic

	// seenDiagnostics stores already reported diagnostics to avoid duplicates.
	seenDiagnostics map[DocumentURI]map[string]struct{}

	// hasErrorSeverityDiagnostic is true if the result has any
	// diagnostics with error severity.
	hasErrorSeverityDiagnostic bool
}

// diagnosticCacheKind identifies cached diagnostics for a project state.
type diagnosticCacheKind struct{}

// diagnosticCache shares complete diagnostics for a project state by workspace root.
type diagnosticCache struct {
	mu      sync.Mutex
	results map[DocumentURI]func() (*diagnosticResult, error)
}

// buildDiagnosticCache creates an empty cache without retaining a project or server.
func buildDiagnosticCache(*xgo.Project) (any, error) {
	return &diagnosticCache{results: make(map[DocumentURI]func() (*diagnosticResult, error))}, nil
}

// newDiagnosticResult creates an empty diagnostic result.
func newDiagnosticResult() diagnosticResult {
	return diagnosticResult{diagnostics: make(map[DocumentURI][]Diagnostic)}
}

// addDiagnostics adds diagnostics to the diagnostic result.
func (r *diagnosticResult) addDiagnostics(documentURI DocumentURI, diags ...Diagnostic) {
	if r.seenDiagnostics == nil {
		r.seenDiagnostics = make(map[DocumentURI]map[string]struct{})
	}
	seenDiagnostics := r.seenDiagnostics[documentURI]
	if seenDiagnostics == nil {
		seenDiagnostics = make(map[string]struct{})
		r.seenDiagnostics[documentURI] = seenDiagnostics
	}

	r.diagnostics[documentURI] = slices.Grow(r.diagnostics[documentURI], len(diags))
	for _, diag := range diags {
		fingerprint := fmt.Sprintf("%d\n%v\n%s", diag.Severity, diag.Range, diag.Message)
		if _, ok := seenDiagnostics[fingerprint]; ok {
			continue
		}
		seenDiagnostics[fingerprint] = struct{}{}

		r.diagnostics[documentURI] = append(r.diagnostics[documentURI], diag)
		if diag.Severity == SeverityError {
			r.hasErrorSeverityDiagnostic = true
		}
	}
}

// diagnosticsAt reuses complete diagnostics for stable snapshots across push and pull requests.
// Analysis runs outside projectMu so document updates can supersede its results.
func (s *Server) diagnosticsAt(proj *xgo.Project) (*diagnosticResult, error) {
	data, err := proj.Cache(diagnosticCacheKind{})
	if err != nil {
		return nil, err
	}
	cache := data.(*diagnosticCache)
	cache.mu.Lock()
	result := cache.results[s.workspaceRootURI]
	if result == nil {
		result = sync.OnceValues(func() (*diagnosticResult, error) { return s.collectDiagnostics(proj) })
		cache.results[s.workspaceRootURI] = result
	}
	cache.mu.Unlock()
	return result()
}

// collectDiagnostics combines source, type checking, analyzer, and framework diagnostics.
func (s *Server) collectDiagnostics(proj *xgo.Project) (*diagnosticResult, error) {
	// Finish compiler AST rewrites before inspecting syntax in unchecked push snapshots.
	info, _ := proj.TypeInfo()
	result := newDiagnosticResult()
	if _, err := s.collectPackageSourceDiagnostics(proj, info, &result); err != nil {
		return nil, err
	}
	s.collectTypeDiagnostics(proj, &result)
	frameworkResult, err := analyzeFramework(proj)
	if err != nil {
		return nil, err
	}
	var configurePass func(string, *protocol.Pass)
	if frameworkResult != nil {
		s.collectResourceDiagnostics(&result, frameworkResult.resources)
		if frameworkResult.configurePass != nil {
			configurePass = frameworkResult.configurePass(proj)
		}
	}
	s.inspectDiagnosticsAnalyzers(proj, &result, configurePass)
	result.seenDiagnostics = nil
	return &result, nil
}

// collectPackageSourceDiagnostics checks direct imports and collects parse
// errors, including errors from files without an AST.
func (s *Server) collectPackageSourceDiagnostics(proj *xgo.Project, info *types.Info, result *diagnosticResult) (*ast.Package, error) {
	astPkg, err := proj.ASTPackage()
	if astPkg == nil {
		return nil, err
	}
	for filename := range proj.Files() {
		if proj.IsSourceFile(filename) {
			astFile := s.collectSyntaxDiagnostics(proj, filename, result)
			if astFile != nil && s.supportedDirectImports != nil {
				s.collectUnsupportedImportDiagnostics(proj, info, filename, astFile, result)
			}
		}
	}
	return astPkg, nil
}

// collectUnsupportedImportDiagnostics checks imports written in this source file.
func (s *Server) collectUnsupportedImportDiagnostics(proj *xgo.Project, info *types.Info, filename string, file *ast.File, result *diagnosticResult) {
	uri := s.toDocumentURI(filename)
	for _, spec := range file.Imports {
		sourcePath, err := strconv.Unquote(spec.Path.Value)
		if err != nil || sourcePath == "" {
			continue
		}
		path := sourcePath
		if info != nil {
			if name := importPackageName(info, spec); name != nil {
				path = name.Imported().Path()
			} else if failedPath := info.FailedImportPaths[spec.Pos()]; failedPath != "" {
				path = failedPath
			}
		}
		if slices.Contains(s.supportedDirectImports, path) {
			continue
		}
		result.addDiagnostics(uri, Diagnostic{
			Severity: SeverityError,
			Range:    RangeForASTFileNode(proj, file, spec.Path),
			Message:  fmt.Sprintf("import %q is not supported in this environment", sourcePath),
		})
	}
}

// collectSyntaxDiagnostics collects parse errors and returns the possibly incomplete AST.
func (s *Server) collectSyntaxDiagnostics(proj *xgo.Project, filename string, result *diagnosticResult) *ast.File {
	uri := s.toDocumentURI(filename)
	result.diagnostics[uri] = []Diagnostic{}
	astFile, err := proj.ASTFile(filename)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return astFile
	}
	if errorList, ok := errors.AsType[scanner.ErrorList](err); ok && astFile != nil && astFile.Pos().IsValid() {
		file := xgoutil.NodeTokenFile(proj.Fset, astFile)
		for _, e := range errorList {
			position := file.PositionFor(file.Pos(e.Pos.Offset), false)
			result.addDiagnostics(uri, Diagnostic{
				Severity: SeverityError,
				Range:    RangeForASTFilePosition(proj, astFile, position),
				Message:  e.Msg,
			})
		}
	} else {
		result.addDiagnostics(uri, Diagnostic{
			Severity: SeverityError,
			Message:  fmt.Sprintf("failed to parse source file: %v", err),
		})
	}
	return astFile
}

// collectTypeDiagnostics collects type errors and returns the project's type information.
func (s *Server) collectTypeDiagnostics(proj *xgo.Project, result *diagnosticResult) *types.Info {
	handleErr := func(err error) {
		typeErr, ok := err.(typesutil.Error)
		if !ok {
			return
		}
		if !typeErr.Pos.IsValid() {
			// Package-wide failures, including implicit import errors, have no
			// source span. Report them at the start of each source document.
			for filename := range proj.Files() {
				if proj.IsSourceFile(filename) {
					result.addDiagnostics(s.toDocumentURI(filename), Diagnostic{
						Severity: SeverityError,
						Message:  typeErr.Msg,
					})
				}
			}
			return
		}
		span, ok := diagnosticRange(proj, typeErr.Pos, typeErr.End)
		if !ok {
			// Ignore positions outside this source snapshot.
			return
		}
		position := typeErr.Fset.PositionFor(typeErr.Pos, false)
		result.addDiagnostics(s.toDocumentURI(position.Filename), Diagnostic{
			Severity: SeverityError,
			Range:    span,
			Message:  typeErr.Msg,
		})
	}
	typeInfo, err := proj.TypeInfo()
	switch err := err.(type) {
	case xerrors.List:
		for _, e := range err {
			handleErr(e)
		}
	default:
		handleErr(err)
	}
	return typeInfo
}

// diagnosticRange converts physical positions only while their source version
// is still present in the project.
func diagnosticRange(proj *xgo.Project, pos, end token.Pos) (Range, bool) {
	astFile := sourceASTFile(proj, pos)
	if astFile == nil {
		return Range{}, false
	}
	// Recovery nodes can end past EOF. Keep their ranges in the original
	// token file instead of resolving the endpoint in an adjacent source file.
	file := proj.Fset.File(pos)
	end = min(max(end, pos), file.Pos(file.Size()))
	return Range{
		Start: FromPosition(proj, astFile, file.PositionFor(pos, false)),
		End:   FromPosition(proj, astFile, file.PositionFor(end, false)),
	}, true
}

// textDocumentDiagnostic returns a full diagnostic report for the requested document.
//
// See https://microsoft.github.io/language-server-protocol/specifications/lsp/3.18/specification#textDocument_diagnostic
func (s *Server) textDocumentDiagnostic(params *DocumentDiagnosticParams) (*DocumentDiagnosticReport, error) {
	path, err := s.fromDocumentURI(params.TextDocument.URI)
	if err != nil {
		return nil, err
	}
	result, err := s.diagnosticsAt(s.requestProject())
	if err != nil {
		return nil, err
	}

	return &DocumentDiagnosticReport{Value: RelatedFullDocumentDiagnosticReport{
		FullDocumentDiagnosticReport: FullDocumentDiagnosticReport{
			Kind:  string(DiagnosticFull),
			Items: append([]Diagnostic{}, result.diagnostics[s.toDocumentURI(path)]...),
		},
	}}, nil
}

// workspaceDiagnostic returns the workspace diagnostics grouped by document.
//
// See https://microsoft.github.io/language-server-protocol/specifications/lsp/3.18/specification#workspace_diagnostic
func (s *Server) workspaceDiagnostic(params *WorkspaceDiagnosticParams) (*WorkspaceDiagnosticReport, error) {
	result, err := s.diagnosticsAt(s.requestProject())
	if err != nil {
		return nil, err
	}

	items := make([]WorkspaceDocumentDiagnosticReport, 0, len(result.diagnostics))
	for uri, diagnostics := range result.diagnostics {
		items = append(items, WorkspaceDocumentDiagnosticReport{
			Value: WorkspaceFullDocumentDiagnosticReport{
				URI: uri,
				FullDocumentDiagnosticReport: FullDocumentDiagnosticReport{
					Kind:  string(DiagnosticFull),
					Items: append([]Diagnostic{}, diagnostics...),
				},
			},
		})
	}
	return &WorkspaceDiagnosticReport{Items: items}, nil
}

// inspectDiagnosticsAnalyzers runs registered analyzers on project source files.
func (s *Server) inspectDiagnosticsAnalyzers(proj *xgo.Project, result *diagnosticResult, configurePass func(string, *protocol.Pass)) {
	fset := proj.Fset
	typeInfo, _ := expressionTypeInfo(proj)
	if typeInfo == nil {
		return
	}
	astPkg, _ := proj.ASTPackage()
	if astPkg == nil {
		return
	}
	for filename, astFile := range astPkg.Files {
		var diagnostics []Diagnostic
		pass := &protocol.Pass{
			Fset:      fset,
			Files:     []*ast.File{astFile},
			Pkg:       typeInfo.Pkg,
			TypesInfo: typeInfo,
			Report: func(d protocol.Diagnostic) {
				span, ok := diagnosticRange(proj, d.Pos, d.End)
				if !ok {
					return
				}
				diagnostics = append(diagnostics, Diagnostic{
					Range:    span,
					Severity: SeverityError,
					Message:  d.Message,
				})
			},
			ResultOf: map[*protocol.Analyzer]any{
				inspect.Analyzer: inspector.New([]*ast.File{astFile}),
			},
			ResolvedCallExprArgs: func(call *ast.CallExpr) iter.Seq[xgoutil.ResolvedCallExprArg] {
				return resolvedCallExprArgs(typeInfo, call)
			},
		}

		if configurePass != nil {
			configurePass(filename, pass)
		}

		for _, analyzer := range s.analyzers {
			an := analyzer.Analyzer()
			if _, err := an.Run(pass); err != nil {
				diagnostics = append(diagnostics, Diagnostic{
					Severity: SeverityError,
					Message:  fmt.Sprintf("analyzer %q failed: %v", an.Name, err),
				})
			}
		}

		if len(diagnostics) > 0 {
			documentURI := s.toDocumentURI(filename)
			result.addDiagnostics(documentURI, diagnostics...)
		}
	}
}
