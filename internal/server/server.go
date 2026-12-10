package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/token"
	"github.com/goplus/xgolsw/internal/analysis"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/jsonrpc2"
	"github.com/goplus/xgolsw/pkgdoc"
	"github.com/goplus/xgolsw/xgo"
)

// MessageReplier is an interface for sending messages back to the client.
type MessageReplier interface {
	// ReplyMessage sends a message back to the client.
	//
	// The message can be one of:
	//   - [jsonrpc2.Response]: sent in response to a call.
	//   - [jsonrpc2.Notification]: sent for server-initiated notifications.
	ReplyMessage(m jsonrpc2.Message) error
}

// FileMapGetter is a function that returns a map of file names to [xgo.File]s.
type FileMapGetter func() map[string]*xgo.File

// Scheduler is an interface for task scheduling.
type Scheduler interface {
	// Sched yields the processor, allowing other routines to run.
	// "routines" here refers to not just goroutines, but also other tasks, for example, Javascript event loop in browsers.
	Sched()
}

// Server is the core language server implementation that handles LSP messages.
type Server struct {
	ctx                context.Context
	cancel             context.CancelCauseFunc
	workspaceRootURI   DocumentURI
	workspaceRootFS    *xgo.Project
	replier            MessageReplier
	analyzers          []*analysis.Analyzer
	fileMapGetter      FileMapGetter // TODO(wyvern): Remove this field.
	cancelCauseFuncs   sync.Map      // Map of request IDs to cancel functions (with cause).
	listPkgs           func() ([]string, error)
	lookupPkgDoc       func(string) (*pkgdoc.PkgDoc, error)
	builtinMethods     func() builtinMethodTable
	scheduler          Scheduler
	initMu             sync.Mutex
	clientCapabilities ClientCapabilities
	initializeCalled   bool
	initialized        bool
	completionDocs     completionDocumentationCache
	projectMu          sync.Mutex
	providerSequence   atomic.Uint64
	providerSnapshot   providerSnapshot
	openFiles          map[string]*xgo.File
	analysisSnapshot   *xgo.Project
	analysisRevision   uint64
	pendingDiagnostics map[DocumentURI]*diagnosticRequest
	diagnosticsRunning bool

	supportedImports []string
}

// New creates a server from a configured project and package data providers.
func New(
	proj *xgo.Project,
	replier MessageReplier,
	fileMapGetter FileMapGetter,
	scheduler Scheduler,
	listPkgs func() ([]string, error),
	lookupPkgDoc func(string) (*pkgdoc.PkgDoc, error),
	supportedImports []string,
) *Server {
	ctx, cancel := context.WithCancelCause(context.Background())
	// Check the bundled methods with the imports configured for this server.
	builtinMethods := sync.OnceValue(func() builtinMethodTable {
		source, err := pkgdata.BuiltinMethodSource()
		if err != nil {
			log.Printf("load XGo builtin methods: %v", err)
			return nil
		}
		if source == "" {
			return nil
		}
		methods, err := loadBuiltinMethods(proj, source)
		if err != nil {
			log.Printf("load XGo builtin methods: %v", err)
		}
		return methods
	})
	proj.RegisterSourceCacheBuilder(enumInfoCacheKind{}, buildEnumInfoCache)
	proj.RegisterSourceCacheBuilder(sourceInfoCacheKind{}, buildSourceInfoCache)
	proj.RegisterSourceCacheBuilder(methodInfoCacheKind{}, buildMethodInfoCache)
	proj.RegisterSourceCacheBuilder(expressionTypesCacheKind{}, func(proj *xgo.Project) (any, error) {
		return buildExpressionTypesCache(proj, builtinMethods)
	})
	// Keep imported method results across rebuilds of the source cache.
	var importedMethodResults sync.Map
	proj.RegisterSourceCacheBuilder(classAutoPropertyCacheKind{}, func(*xgo.Project) (any, error) {
		return &classAutoPropertyCache{importedResults: &importedMethodResults}, nil
	})
	// These lookups can recover independently of the checked source.
	proj.RegisterCacheBuilder(frameworkAdapterCacheKind{}, buildFrameworkAdapterCache)
	proj.RegisterCacheBuilder(fileImportsCacheKind{}, buildFileImportsCache)
	proj.RegisterCacheBuilder(frameworkAnalysisCacheKind{}, buildFrameworkAnalysisCache)
	proj.RegisterCacheBuilder(diagnosticCacheKind{}, buildDiagnosticCache)
	proj.RegisterFileCacheBuilder(notRecommendedFileCacheKind{}, buildNotRecommendedFileCache)
	proj.RegisterFileCacheBuilder(documentCacheKind{}, buildDocumentCache)
	return &Server{
		ctx:              ctx,
		cancel:           cancel,
		workspaceRootURI: "file:///",
		workspaceRootFS:  proj,
		replier:          replier,
		analyzers:        initAnalyzers(true),
		fileMapGetter:    fileMapGetter,
		scheduler:        scheduler,
		listPkgs:         listPkgs,
		lookupPkgDoc:     lookupPkgDoc,
		builtinMethods:   builtinMethods,

		supportedImports: slices.Clone(supportedImports),
	}
}

// listImportPackages returns package paths available for direct source imports.
func (s *Server) listImportPackages() ([]string, error) {
	paths, err := s.listPkgs()
	if err != nil || s.supportedImports == nil {
		return paths, err
	}
	return slices.DeleteFunc(slices.Clone(paths), func(path string) bool {
		return !slices.Contains(s.supportedImports, path)
	}), nil
}

// Close rejects new messages, cancels queued requests, and stops diagnostics.
// Analysis already running may finish, but its messages are discarded.
func (s *Server) Close() {
	s.cancel(ErrClosed)
	s.completionDocs.clear()
	s.projectMu.Lock()
	clear(s.pendingDiagnostics)
	s.projectMu.Unlock()
}

// InitAnalyzers initializes the analyzers for the server.
func initAnalyzers(staticcheck bool) []*analysis.Analyzer {
	analyzers := slices.Collect(maps.Values(analysis.DefaultAnalyzers))
	if staticcheck {
		analyzers = slices.AppendSeq(analyzers, maps.Values(analysis.StaticcheckAnalyzers))
	}
	return analyzers
}

// HandleMessage handles an incoming LSP message.
func (s *Server) HandleMessage(m jsonrpc2.Message) error {
	if err := context.Cause(s.ctx); err != nil {
		return err
	}
	switch m := m.(type) {
	case *jsonrpc2.Call:
		return s.handleCall(m)
	case *jsonrpc2.Notification:
		return s.handleNotification(m)
	}
	return fmt.Errorf("unsupported message type: %T", m)
}

// handleCall handles a call message.
func (s *Server) handleCall(c *jsonrpc2.Call) error {
	switch c.Method() {
	case "initialize":
		var params InitializeParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		if err := s.beginInitialize(); err != nil {
			return s.replyError(c.ID(), err)
		}
		s.runForCallWithReplyHooks(c, func() (any, error) {
			return s.initialize(&params)
		}, s.finishInitialize, nil)
		return nil
	}

	if !s.isInitialized() {
		return s.replyError(c.ID(), serverNotInitialized)
	}

	switch c.Method() {
	case "shutdown":
		s.runForCall(c, func() (any, error) {
			return nil, nil // Protocol conformance only.
		})
	case "textDocument/hover":
		var params HoverParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentHover(&params)
		})
	case "textDocument/completion":
		var params CompletionParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runCompletionCall(c, &params)
	case "completionItem/resolve":
		// Preserve fields outside the subset of CompletionItem the server emits.
		var item map[string]json.RawMessage
		if err := UnmarshalJSON(c.Params(), &item); err != nil {
			return s.replyError(c.ID(), jsonrpc2.ErrInvalidParams)
		}
		var label *string
		if err := UnmarshalJSON(item["label"], &label); err != nil || label == nil {
			return s.replyError(c.ID(), jsonrpc2.ErrInvalidParams)
		}
		s.runForCall(c, func() (any, error) {
			return s.completionItemResolve(item)
		})
	case "textDocument/signatureHelp":
		var params SignatureHelpParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentSignatureHelp(&params)
		})
	case "textDocument/declaration":
		var params DeclarationParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentDeclaration(&params)
		})
	case "textDocument/definition":
		var params DefinitionParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentDefinition(&params)
		})
	case "textDocument/typeDefinition":
		var params TypeDefinitionParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentTypeDefinition(&params)
		})
	case "textDocument/implementation":
		var params ImplementationParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentImplementation(&params)
		})
	case "textDocument/references":
		var params ReferenceParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentReferences(&params)
		})
	case "textDocument/documentHighlight":
		var params DocumentHighlightParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentDocumentHighlight(&params)
		})
	case "textDocument/documentLink":
		var params DocumentLinkParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentDocumentLink(&params)
		})
	case "textDocument/diagnostic":
		var params DocumentDiagnosticParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentDiagnostic(&params)
		})
	case "workspace/diagnostic":
		var params WorkspaceDiagnosticParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.workspaceDiagnostic(&params)
		})
	case "textDocument/codeAction":
		var params CodeActionParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentCodeAction(&params)
		})
	case "textDocument/formatting":
		var params DocumentFormattingParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentFormatting(&params)
		})
	case "textDocument/prepareRename":
		var params PrepareRenameParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentPrepareRename(&params)
		})
	case "textDocument/rename":
		var params RenameParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentRename(&params)
		})
	case "textDocument/semanticTokens/full":
		var params SemanticTokensParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentSemanticTokensFull(&params)
		})
	case "textDocument/inlayHint":
		var params InlayHintParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.textDocumentInlayHint(&params)
		})
	case "workspace/executeCommand":
		var params ExecuteCommandParams
		if err := UnmarshalJSON(c.Params(), &params); err != nil {
			return s.replyParseError(c.ID(), err)
		}
		s.runForCall(c, func() (any, error) {
			return s.workspaceExecuteCommand(&params)
		})
	default:
		return s.replyMethodNotFound(c.ID(), c.Method())
	}
	return nil
}

// handleNotification handles a notification message.
func (s *Server) handleNotification(n *jsonrpc2.Notification) error {
	switch n.Method() {
	case "exit":
		return nil
	}
	if !s.isInitialized() {
		return nil
	}

	switch n.Method() {
	case "$/cancelRequest":
		var params CancelParams
		if err := UnmarshalJSON(n.Params(), &params); err != nil {
			return fmt.Errorf("failed to parse cancelRequest params: %w", err)
		}
		s.runForNotification(n, func() error {
			return s.cancelRequest(&params)
		})
	case "initialized":
		var params InitializedParams
		if err := UnmarshalJSON(n.Params(), &params); err != nil {
			return fmt.Errorf("failed to parse initialized params: %w", err)
		}
		s.runForNotification(n, func() error {
			return nil
		})
	case "textDocument/didOpen":
		var params DidOpenTextDocumentParams
		if err := UnmarshalJSON(n.Params(), &params); err != nil {
			return fmt.Errorf("failed to parse didOpen params: %w", err)
		}
		s.runForNotification(n, func() error {
			return s.didOpen(&params)
		})
	case "textDocument/didChange":
		var params DidChangeTextDocumentParams
		if err := UnmarshalJSON(n.Params(), &params); err != nil {
			return fmt.Errorf("failed to parse didChange params: %w", err)
		}
		s.runForNotification(n, func() error {
			return s.didChange(&params)
		})
	case "textDocument/didSave":
		var params DidSaveTextDocumentParams
		if err := UnmarshalJSON(n.Params(), &params); err != nil {
			return fmt.Errorf("failed to parse didSave params: %w", err)
		}
		s.runForNotification(n, func() error {
			return s.didSave(&params)
		})
	case "textDocument/didClose":
		var params DidCloseTextDocumentParams
		if err := UnmarshalJSON(n.Params(), &params); err != nil {
			return fmt.Errorf("failed to parse didClose params: %w", err)
		}
		s.runForNotification(n, func() error {
			return s.didClose(&params)
		})
	}
	return nil
}

// beginInitialize marks the initialize request as started.
func (s *Server) beginInitialize() error {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	if s.initializeCalled {
		return fmt.Errorf("%w: initialize request may only be sent once", jsonrpc2.ErrInvalidRequest)
	}
	s.initializeCalled = true
	return nil
}

// setClientCapabilities records the client capabilities from initialize params.
func (s *Server) setClientCapabilities(capabilities ClientCapabilities) {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	s.clientCapabilities = capabilities
}

// finishInitialize records successful completion of the initialize request.
func (s *Server) finishInitialize(err error) {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	if err == nil {
		s.initialized = true
	}
}

// isInitialized reports whether the initialize request completed successfully.
func (s *Server) isInitialized() bool {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	return s.initialized
}

// clientCapabilitiesAfterInitialize returns the client capabilities after initialize completes.
func (s *Server) clientCapabilitiesAfterInitialize() (ClientCapabilities, bool) {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	if !s.initialized {
		return ClientCapabilities{}, false
	}
	return s.clientCapabilities, true
}

// completionClientCapabilities returns the completion capabilities after initialize.
func (s *Server) completionClientCapabilities() (CompletionClientCapabilities, bool) {
	capabilities, ok := s.clientCapabilitiesAfterInitialize()
	if !ok {
		return CompletionClientCapabilities{}, false
	}
	return capabilities.TextDocument.Completion, true
}

// hoverClientCapabilities returns the hover capabilities after initialize.
func (s *Server) hoverClientCapabilities() (HoverClientCapabilities, bool) {
	capabilities, ok := s.clientCapabilitiesAfterInitialize()
	if !ok {
		return HoverClientCapabilities{}, false
	}
	if capabilities.TextDocument.Hover == nil {
		return HoverClientCapabilities{}, true
	}
	return *capabilities.TextDocument.Hover, true
}

// sendTelemetryEvent sends a telemetry event to the client.
func (s *Server) sendTelemetryEvent(data map[string]any) error {
	n, err := jsonrpc2.NewNotification("telemetry/event", data)
	if err != nil {
		return fmt.Errorf("failed to create telemetry notification: %v", err)
	}
	return s.replyMessage(n)
}

// publishDiagnostics sends diagnostic notifications to the client.
// The diagnostics slice is read-only and is marshaled before invoking the client.
func (s *Server) publishDiagnostics(uri DocumentURI, diagnostics []Diagnostic) error {
	if diagnostics == nil {
		diagnostics = []Diagnostic{}
	}
	params := &PublishDiagnosticsParams{
		URI:         uri,
		Diagnostics: diagnostics,
	}
	n, err := jsonrpc2.NewNotification("textDocument/publishDiagnostics", params)
	if err != nil {
		return fmt.Errorf("failed to create diagnostic notification: %w", err)
	}
	return s.replyMessage(n)
}

// replyMessage delivers a message unless the server has been closed.
// Client callbacks run without locks so they may close or reenter the server.
func (s *Server) replyMessage(message jsonrpc2.Message) error {
	if err := context.Cause(s.ctx); err != nil {
		return err
	}
	return s.replier.ReplyMessage(message)
}

// wrapWithMetrics is a helper function to wrap a function with telemetry metrics
func (s *Server) wrapWithMetrics(msg jsonrpc2.Message, fn func() (any, error)) func() (any, error) {
	initTime := time.Now()
	telemetryMsg := make(map[string]any)

	switch m := msg.(type) {
	case *jsonrpc2.Call:
		id := m.ID()
		telemetryMsg = map[string]any{
			"call": map[string]any{
				"id":     &id,
				"method": m.Method(),
				"params": m.Params(),
			},
		}
	case *jsonrpc2.Notification:
		telemetryMsg = map[string]any{
			"notification": map[string]any{
				"method": m.Method(),
				"params": m.Params(),
			},
		}
	}

	return func() (any, error) {
		startTime := time.Now()
		result, err := fn()
		endTime := time.Now()

		telemetryMsg["initTimestamp"] = initTime.UnixMilli()
		telemetryMsg["startTimestamp"] = startTime.UnixMilli()
		telemetryMsg["endTimestamp"] = endTime.UnixMilli()
		telemetryMsg["success"] = err == nil

		s.sendTelemetryEvent(telemetryMsg)
		return result, err
	}
}

// runForCall runs a function for a call message and replies with the result or error.
func (s *Server) runForCall(call *jsonrpc2.Call, fn func() (any, error)) {
	s.runForCallWithReplyHooks(call, fn, nil, nil)
}

// runForCallWithReplyHooks runs a function and replies with its result or error.
// The optional beforeReply hook receives the call error, cancellation cause,
// or encoding error before delivery. If the call produces an encoded response,
// the optional afterReply hook receives its delivery error after the send attempt.
func (s *Server) runForCallWithReplyHooks(call *jsonrpc2.Call, fn func() (any, error), beforeReply, afterReply func(error)) {
	id := call.ID()
	ctx, cancelCauseFunc := context.WithCancelCause(s.ctx)
	s.cancelCauseFuncs.Store(id, cancelCauseFunc)
	wrap := s.wrapWithMetrics(call, fn)
	go func() {
		defer cancelCauseFunc(nil)
		response, callErr := func() (*jsonrpc2.Response, error) {
			// A reply can start another request with the same ID.
			defer s.cancelCauseFuncs.Delete(id)

			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			s.scheduler.Sched() // Allow cancellation notifications to run.
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}

			result, callErr := wrap()
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			response, err := jsonrpc2.NewResponse(id, result, callErr)
			if err != nil {
				return nil, err
			}
			return response, callErr
		}()

		if beforeReply != nil {
			beforeReply(callErr)
		}
		if response == nil {
			s.replyError(id, callErr)
			return
		}
		err := s.replyMessage(response)
		if afterReply != nil {
			afterReply(err)
		}
		if err != nil {
			s.replyError(id, err)
		}
	}()
}

// runForNotification runs a function for a notification message without expecting a response.
func (s *Server) runForNotification(notify *jsonrpc2.Notification, fn func() error) {
	s.wrapWithMetrics(notify, func() (any, error) {
		return nil, fn()
	})()
}

var (
	// ErrClosed is returned when an operation targets a closed server.
	ErrClosed = errors.New("language server is closed")

	// serverNotInitialized is returned for requests received before initialize completes.
	serverNotInitialized = jsonrpc2.NewError(int64(ServerNotInitialized), "Server not initialized")
	// requestCancelled is returned when a request is cancelled.
	requestCancelled = jsonrpc2.NewError(int64(RequestCancelled), "Request cancelled")
)

// cancelRequest signals cancellation to the pending request with the given ID.
//
// See https://microsoft.github.io/language-server-protocol/specifications/lsp/3.17/specification/#cancelRequest
func (s *Server) cancelRequest(params *CancelParams) error {
	if params == nil {
		return fmt.Errorf("cancelRequest: missing or invalid parameters")
	}
	id, err := jsonrpc2.MakeID(params.ID)
	if err != nil {
		return fmt.Errorf("cancelRequest: %w", err)
	}
	if cancelCauseFunc, ok := s.cancelCauseFuncs.Load(id); ok {
		cancelCauseFunc.(context.CancelCauseFunc)(requestCancelled)
	}
	return nil
}

// replyError replies to the client with an error response.
func (s *Server) replyError(id jsonrpc2.ID, err error) error {
	resp, err := jsonrpc2.NewResponse(id, nil, err)
	if err != nil {
		return err
	}
	return s.replyMessage(resp)
}

// replyMethodNotFound replies to the client with a method not found error response.
func (s *Server) replyMethodNotFound(id jsonrpc2.ID, method string) error {
	return s.replyError(id, fmt.Errorf("%w: %s", jsonrpc2.ErrMethodNotFound, method))
}

// replyParseError replies to the client with a parse error response.
func (s *Server) replyParseError(id jsonrpc2.ID, err error) error {
	return s.replyError(id, fmt.Errorf("%w: %s", jsonrpc2.ErrParse, err))
}

// fromDocumentURI returns the relative path from a [DocumentURI].
func (s *Server) fromDocumentURI(documentURI DocumentURI) (string, error) {
	uri := string(documentURI)
	rootURI := string(s.workspaceRootURI)
	if !strings.HasPrefix(uri, rootURI) {
		return "", fmt.Errorf("document URI %q does not have workspace root URI %q as prefix", uri, rootURI)
	}
	path, err := url.PathUnescape(strings.TrimPrefix(uri, rootURI))
	if err != nil {
		return "", fmt.Errorf("failed to decode document URI %q: %w", uri, err)
	}
	return path, nil
}

// toDocumentURI returns the [DocumentURI] for a relative path.
func (s *Server) toDocumentURI(path string) DocumentURI {
	return DocumentURI(string(s.workspaceRootURI) + (&url.URL{Path: path}).EscapedPath())
}

// posDocumentURI returns the physical document URI for pos, ignoring line directives.
func (s *Server) posDocumentURI(proj *xgo.Project, pos token.Pos) DocumentURI {
	return s.toDocumentURI(proj.Fset.PositionFor(pos, false).Filename)
}

// nodeDocumentURI returns the [DocumentURI] for the given node in the project.
func (s *Server) nodeDocumentURI(proj *xgo.Project, node ast.Node) DocumentURI {
	return s.posDocumentURI(proj, node.Pos())
}

// locationForPos returns the [Location] for the given position in the project.
func (s *Server) locationForPos(proj *xgo.Project, pos token.Pos) Location {
	return Location{
		URI:   s.posDocumentURI(proj, pos),
		Range: RangeForPos(proj, pos),
	}
}

// locationForNode returns the [Location] for the given node in the project.
func (s *Server) locationForNode(proj *xgo.Project, node ast.Node) Location {
	return Location{
		URI:   s.nodeDocumentURI(proj, node),
		Range: RangeForNode(proj, node),
	}
}
