//go:build js && wasm

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"syscall/js"
	"time"

	"github.com/goplus/xgolsw/internal/config"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/internal/server"
	"github.com/goplus/xgolsw/jsonrpc2"
	"github.com/goplus/xgolsw/xgo"
)

// XGoLanguageServer implements a lightweight XGo language server that runs in
// the browser using WebAssembly.
type XGoLanguageServer struct {
	id             int
	messageReplier js.Value
	server         *server.Server

	// filesMu protects the provider snapshot and its invocation order.
	filesMu       sync.Mutex
	filesSequence uint64
	files         map[string]*xgo.File

	revokeCallbacks []js.Value
	disposed        atomic.Bool
}

var (
	// instanceMu guards liveInstances and nextInstanceID.
	instanceMu sync.Mutex

	// nextInstanceID identifies each newly created server.
	nextInstanceID int

	// liveInstances retains servers until their clients dispose them.
	liveInstances = make(map[int]*XGoLanguageServer)

	// instanceCallback is shared by all instances for the lifetime of the WASM runtime.
	instanceCallback = JSFuncOfWithError(callInstance)
)

// NewXGoLanguageServer creates a new instance of [XGoLanguageServer].
func NewXGoLanguageServer(this js.Value, args []js.Value) any {
	if len(args) < 2 || len(args) > 3 {
		return errors.New("NewXGoLanguageServer: expected 2 or 3 arguments")
	}
	if args[0].Type() != js.TypeFunction {
		return errors.New("NewXGoLanguageServer: filesProvider argument must be a function")
	}
	if args[1].Type() != js.TypeFunction {
		return errors.New("NewXGoLanguageServer: messageReplier argument must be a function")
	}
	var options serverOptions
	if len(args) == 3 && !args[2].IsUndefined() {
		var err error
		options, err = parseServerOptions(args[2])
		if err != nil {
			return fmt.Errorf("NewXGoLanguageServer: %w", err)
		}
	}
	s := new(XGoLanguageServer)
	filesProvider := s.wrapCallback(args[0])
	s.messageReplier = s.wrapCallback(args[1])

	fileMapGetter := func() map[string]*xgo.File {
		return s.readFiles(filesProvider)
	}
	project, data, err := config.NewProject(fileMapGetter(), options.project)
	if err != nil {
		return fmt.Errorf("NewXGoLanguageServer: %w", err)
	}
	s.server = server.New(project, s, fileMapGetter, &JSScheduler{}, data.ListPkgs, data.GetPkgDoc, options.supportedDirectImports)
	return s.jsValue()
}

// wrapCallback creates a revocable host callback so disposal also stops copied callback references.
func (s *XGoLanguageServer) wrapCallback(callback js.Value) js.Value {
	wrapped := js.Global().Get("Proxy").Call("revocable", callback, js.ValueOf(map[string]any{}))
	s.revokeCallbacks = append(s.revokeCallbacks, wrapped.Get("revoke"))
	return wrapped.Get("proxy")
}

// readFiles reuses unchanged provider files. JavaScript runs outside filesMu
// so callbacks can reenter or dispose the server without blocking. JavaScript
// errors are ignored only after disposal.
func (s *XGoLanguageServer) readFiles(provider js.Value) (files map[string]*xgo.File) {
	if s.disposed.Load() {
		return nil
	}
	s.filesMu.Lock()
	s.filesSequence++
	sequence := s.filesSequence
	previous := s.files
	s.filesMu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(js.Error); !ok || !s.disposed.Load() {
				panic(r)
			}
		}
	}()
	files = ConvertJSFilesToMap(provider.Invoke(), previous)
	s.filesMu.Lock()
	if sequence == s.filesSequence && !s.disposed.Load() {
		s.files = files
	}
	s.filesMu.Unlock()
	return files
}

// jsValue binds native JavaScript methods to an instance ID.
// A single shared callback keeps disposed methods usable without retaining their server.
func (s *XGoLanguageServer) jsValue() js.Value {
	instanceMu.Lock()
	nextInstanceID++
	s.id = nextInstanceID
	liveInstances[s.id] = s
	instanceMu.Unlock()
	return js.ValueOf(map[string]any{
		"handleMessage": instanceCallback.Call("bind", js.Undefined(), s.id, "handleMessage"),
		"dispose":       instanceCallback.Call("bind", js.Undefined(), s.id, "dispose"),
	})
}

// callInstance dispatches bound methods and handles calls after disposal.
func callInstance(this js.Value, args []js.Value) any {
	instanceMu.Lock()
	s := liveInstances[args[0].Int()]
	instanceMu.Unlock()
	if args[1].String() == "dispose" {
		if s != nil {
			s.Dispose()
		}
		return nil
	}
	if s == nil {
		return server.ErrClosed
	}
	return s.HandleMessage(this, args[2:])
}

// Dispose removes the registered instance and closes its server without waiting for analysis.
func (s *XGoLanguageServer) Dispose() {
	if s.disposed.Swap(true) {
		return
	}
	s.filesMu.Lock()
	s.files = nil
	s.filesMu.Unlock()
	instanceMu.Lock()
	delete(liveInstances, s.id)
	instanceMu.Unlock()
	for _, revoke := range s.revokeCallbacks {
		revoke.Invoke()
	}
	s.revokeCallbacks = nil
	s.server.Close()
}

// serverOptions holds the WASM instance settings for the project and server.
type serverOptions struct {
	project                config.Options
	supportedDirectImports []string
}

// parseServerOptions validates the optional JavaScript instance configuration.
func parseServerOptions(value js.Value) (serverOptions, error) {
	var options serverOptions
	if value.Type() != js.TypeObject || value.IsNull() || js.Global().Get("Array").Call("isArray", value).Bool() {
		return options, errors.New("options must be an object")
	}
	if frameworkConfig := value.Get("classFrameworkConfig"); !frameworkConfig.IsUndefined() {
		if frameworkConfig.Type() != js.TypeString {
			return options, errors.New("classFrameworkConfig must be a string")
		}
		options.project.ClassFrameworkConfig = frameworkConfig.String()
	}
	if data := value.Get("pkgDataZip"); !data.IsUndefined() {
		if data.Type() != js.TypeObject || data.IsNull() || !data.InstanceOf(js.Global().Get("Uint8Array")) {
			return options, errors.New("pkgDataZip must be a Uint8Array")
		}
		var err error
		options.project.PkgData, err = pkgdata.NewWithEmbedded(JSUint8ArrayToBytes(data))
		if err != nil {
			return options, fmt.Errorf("invalid package data: %w", err)
		}
	}
	if imports := value.Get("supportedDirectImports"); !imports.IsUndefined() {
		if !js.Global().Get("Array").Call("isArray", imports).Bool() {
			return options, errors.New("supportedDirectImports must be a string array")
		}
		options.supportedDirectImports = make([]string, imports.Length())
		for i := range options.supportedDirectImports {
			path := imports.Index(i)
			if path.Type() != js.TypeString {
				return options, errors.New("supportedDirectImports must be a string array")
			}
			options.supportedDirectImports[i] = path.String()
		}
	}
	return options, nil
}

// HandleMessage handles incoming LSP messages from the client.
func (s *XGoLanguageServer) HandleMessage(this js.Value, args []js.Value) any {
	if s.disposed.Load() {
		return server.ErrClosed
	}
	if len(args) != 1 {
		return errors.New("XGoLanguageServer.HandleMessage: expected 1 argument")
	}
	if args[0].Type() != js.TypeObject {
		return errors.New("XGoLanguageServer.HandleMessage: message argument must be an object")
	}
	rawMessage := js.Global().Get("JSON").Call("stringify", args[0]).String()
	message, err := jsonrpc2.DecodeMessage([]byte(rawMessage))
	if err != nil {
		return fmt.Errorf("XGoLanguageServer.HandleMessage: %w", err)
	}
	if err := s.server.HandleMessage(message); err != nil {
		return fmt.Errorf("XGoLanguageServer.HandleMessage: %w", err)
	}
	return nil
}

// minSplitResultBytes is the minimum encoded result size to parse separately
// from the response envelope. Small results use one parse to limit JavaScript
// calls.
const minSplitResultBytes = 256

// ReplyMessage sends a message back to the client via s.messageReplier.
func (s *XGoLanguageServer) ReplyMessage(m jsonrpc2.Message) (err error) {
	if s.disposed.Load() {
		return server.ErrClosed
	}

	var result json.RawMessage
	if response, ok := m.(*jsonrpc2.Response); ok && response != nil &&
		response.Err() == nil && len(response.Result()) >= minSplitResultBytes {
		// Use a null result when encoding the envelope to avoid rescanning
		// and copying the already encoded payload.
		result = response.Result()
		m, _ = jsonrpc2.NewResponse(response.ID(), nil, nil)
	}
	rawMessage, err := json.Marshal(m)
	if err != nil {
		return err
	}

	// Catch potential panics during JavaScript execution.
	defer func() {
		if r := recover(); r != nil {
			if s.disposed.Load() {
				err = server.ErrClosed
				return
			}
			if jsErr, ok := r.(js.Error); ok {
				err = fmt.Errorf("client error: %w", jsErr)
			} else {
				err = fmt.Errorf("client panic: %v", r)
			}
		}
	}()

	parser := js.Global().Get("JSON")
	message := parser.Call("parse", string(rawMessage))
	if result != nil && !s.disposed.Load() {
		message.Set("result", parser.Call("parse", string(result)))
	}
	if s.disposed.Load() {
		return server.ErrClosed
	}
	s.messageReplier.Invoke(message)
	return nil
}

// JSScheduler implements [server.Scheduler]
type JSScheduler struct{}

// Sched yields the processor in browsers to allow JavaScript event loop to run.
// We use `setTimeout` to ensure microtask queue is processed, which is
// necessary for the browser to handle incoming messages and other events.
func (s *JSScheduler) Sched() {
	done := make(chan bool, 1)
	callback := js.FuncOf(func(this js.Value, p []js.Value) any {
		done <- true
		return nil
	})
	defer callback.Release()
	js.Global().Get("setTimeout").Invoke(callback, js.ValueOf(0))
	<-done
}

// JSFuncOfWithError returns a function to be used by JavaScript that can return
// an error.
func JSFuncOfWithError(fn func(this js.Value, args []js.Value) any) js.Func {
	return js.FuncOf(func(this js.Value, args []js.Value) any {
		result := fn(this, args)
		if err, ok := result.(error); ok {
			return js.Global().Get("Error").New(err.Error())
		}
		return result
	})
}

// JSUint8ArrayToBytes converts a JavaScript Uint8Array to a []byte.
func JSUint8ArrayToBytes(uint8Array js.Value) []byte {
	b := make([]byte, uint8Array.Length())
	js.CopyBytesToGo(b, uint8Array)
	return b
}

// ConvertJSFilesToMap converts provider files, reusing immutable Go copies when
// their paths and modification times match the previous provider snapshot.
func ConvertJSFilesToMap(files js.Value, previous map[string]*xgo.File) map[string]*xgo.File {
	if files.Type() != js.TypeObject {
		return nil
	}
	object := js.Global().Get("Object")
	keys := object.Call("keys", files)
	count := keys.Length()
	result := make(map[string]*xgo.File, count)
	for i := range count {
		key := keys.Index(i).String()
		value := files.Get(key)
		if value.InstanceOf(object) {
			modTime := time.UnixMilli(int64(value.Get("modTime").Int()))
			if old, ok := previous[key]; ok && old.ModTime.Equal(modTime) {
				result[key] = old
				continue
			}
			result[key] = &xgo.File{
				Content: JSUint8ArrayToBytes(value.Get("content")),
				ModTime: modTime,
			}
		}
	}
	return result
}

func main() {
	js.Global().Set("NewXGoLanguageServer", JSFuncOfWithError(NewXGoLanguageServer))
	select {}
}
