package server

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/goplus/xgolsw/jsonrpc2"
	"github.com/goplus/xgolsw/protocol"
	"github.com/goplus/xgolsw/xgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerCompletionItemResolve(t *testing.T) {
	for _, tt := range []struct {
		name string
		kind MarkupKind
	}{
		{"Markdown", Markdown},
		{"PlainText", PlainText},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, `import f "example.com/framework"
var fn func(f.Item) f.Item = f.Pi|ck[f.Item]
`)
			newServer := func() *Server {
				t.Helper()
				s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
				t.Cleanup(s.Close)
				setImportTestFrameworkMethods(t, s, `
func Pick[A any](value A) A { return value }
`)
				return s
			}

			inlineServer := newServer()
			inlineCall := initializeCompletionClient(t, inlineServer, tt.kind, []string{"detail"}, false)
			want := requestPickCompletion(t, inlineServer, inlineCall, filename, pos)
			require.Contains(t, want, "documentation")
			wantDocumentation := want["documentation"]
			assert.Contains(t, string(wantDocumentation), "f.Item")

			deferredServer := newServer()
			deferredCall := initializeCompletionClient(t, deferredServer, tt.kind, []string{"documentation"}, true)
			directItem := completionItemByLabel(completionItemsAt(t, deferredServer, filename, pos), "Pick")
			require.NotNil(t, directItem)
			directDocumentation, err := json.Marshal(directItem.Documentation)
			require.NoError(t, err)
			assert.JSONEq(t, string(wantDocumentation), string(directDocumentation))
			assert.IsType(t, &XGoCompletionItemData{}, directItem.Data)
			assert.Zero(t, deferredServer.completionDocs.nextID)

			item := requestPickCompletion(t, deferredServer, deferredCall, filename, pos)
			assert.NotContains(t, item, "documentation")

			var data deferredCompletionItemData
			require.NoError(t, json.Unmarshal(item["data"], &data))
			require.NotZero(t, data.DocumentationID)
			normalized := maps.Clone(item)
			encoded, err := json.Marshal(data.XGoCompletionItemData)
			require.NoError(t, err)
			normalized["data"] = encoded
			delete(want, "documentation")
			assert.Equal(t, want, normalized)

			edited := strings.ReplaceAll(strings.Replace(source, "import f ", "import g ", 1), "f.", "g.")
			deferredServer.fileMapGetter = func() map[string]*xgo.File {
				return map[string]*xgo.File{
					filename: {Content: []byte(edited), ModTime: time.Unix(2, 0)},
				}
			}
			newItem := requestPickCompletion(t, deferredServer, deferredCall, filename, pos)
			assert.NotEqual(t, item["data"], newItem["data"])

			// Resolve must preserve fields the server does not interpret.
			item["clientMetadata"] = json.RawMessage(`{"id":9007199254740993}`)
			var opaqueData map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(item["data"], &opaqueData))
			opaqueData["definition"] = json.RawMessage(`{"name":17}`)
			item["data"], err = json.Marshal(opaqueData)
			require.NoError(t, err)

			response := deferredCall("completionItem/resolve", item)
			require.NoError(t, response.Err())
			var resolved map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Result(), &resolved))
			assert.Equal(t, wantDocumentation, resolved["documentation"])
			delete(resolved, "documentation")
			assert.Equal(t, item, resolved)

			response = deferredCall("completionItem/resolve", newItem)
			require.NoError(t, response.Err())
			var updated map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Result(), &updated))
			assert.Contains(t, string(updated["documentation"]), "g.Item")
		})
	}

	t.Run("UnchangedItem", func(t *testing.T) {
		for _, tt := range []struct{ name, input string }{
			{"ExternalItem", `{"label":"for","data":7}`},
			{"UnknownReference", `{"label":"for","data":{"documentationId":"2"}}`},
			{"InvalidReference", `{"label":"for","data":{"documentationId":2}}`},
			{"InlineDocumentation", `{"label":"for","documentation":"already present"}`},
		} {
			t.Run(tt.name, func(t *testing.T) {
				s := newTestServer(t, nil)
				t.Cleanup(s.Close)
				call := initializeCompletionClient(t, s, Markdown, []string{"documentation"}, true)
				response := call("completionItem/resolve", json.RawMessage(tt.input))
				require.NoError(t, response.Err())
				assert.JSONEq(t, tt.input, string(response.Result()))
			})
		}
	})

	t.Run("AcrossInstances", func(t *testing.T) {
		newInstance := func(description string) (*Server, func(string, any) *jsonrpc2.Response, map[string]json.RawMessage) {
			t.Helper()
			source, pos := typeDisplayTestSource(t, "// Pick "+description+` the value.
func Pick(value int) int { return value }
var fn func(int) int = Pi|ck
`)
			s := newImportTestServer(t, map[string][]byte{"main.xgo": []byte(source)})
			t.Cleanup(s.Close)
			call := initializeCompletionClient(t, s, Markdown, []string{"documentation"}, true)
			return s, call, requestPickCompletion(t, s, call, "main.xgo", pos)
		}

		original, _, oldItem := newInstance("first preserves")
		original.Close()
		_, call, currentItem := newInstance("now returns")
		response := call("completionItem/resolve", currentItem)
		require.NoError(t, response.Err())
		assert.Contains(t, string(response.Result()), "now returns the value")

		response = call("completionItem/resolve", oldItem)
		require.NoError(t, response.Err())
		want, err := json.Marshal(oldItem)
		require.NoError(t, err)
		assert.JSONEq(t, string(want), string(response.Result()))
	})

	t.Run("InvalidParams", func(t *testing.T) {
		for _, tt := range []struct{ name, input string }{
			{"NullItem", `null`},
			{"ArrayItem", `[]`},
			{"MissingLabel", `{"data":{"documentationId":"2"}}`},
			{"NullLabel", `{"label":null}`},
			{"NumericLabel", `{"label":7}`},
		} {
			t.Run(tt.name, func(t *testing.T) {
				s := newTestServer(t, nil)
				t.Cleanup(s.Close)
				call := initializeCompletionClient(t, s, Markdown, []string{"documentation"}, true)
				response := call("completionItem/resolve", json.RawMessage(tt.input))
				assert.ErrorIs(t, response.Err(), jsonrpc2.ErrInvalidParams)
			})
		}
	})
}

func TestServerTextDocumentCompletionShortDocumentation(t *testing.T) {
	for _, tt := range []struct {
		name string
		kind MarkupKind
	}{
		{"Markdown", Markdown},
		{"PlainText", PlainText},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const filename = "main.xgo"
			source, pos := typeDisplayTestSource(t, "var sample struct { Pick bool }\necho sample.|Pick\n")
			s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
			t.Cleanup(s.Close)
			call := initializeCompletionClient(t, s, tt.kind, []string{"documentation"}, true)
			item := requestPickCompletion(t, s, call, filename, pos)
			assert.Contains(t, string(item["documentation"]), "field Pick bool")
			var ref completionDocumentationReference
			require.NoError(t, json.Unmarshal(item["data"], &ref))
			assert.Zero(t, ref.DocumentationID)
		})
	}
}

func TestServerCompletionReply(t *testing.T) {
	t.Run("IncompleteList", func(t *testing.T) {
		const filename = "main.xgo"
		source, pos := typeDisplayTestSource(t, `import f "example.com/framework"
func move(distance f.Distance) {}
move 1|
`)
		s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		setImportTestFrameworkMethods(t, s, `
type Distance int
const XGou_Distance = "mm=1,cm=10"
`)
		call := initializeCompletionClient(t, s, PlainText, []string{"documentation"}, true)
		response := call("textDocument/completion", CompletionParams{TextDocumentPositionParams: TextDocumentPositionParams{
			TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
			Position:     pos,
		}})
		require.NoError(t, response.Err())

		var list CompletionList
		require.NoError(t, json.Unmarshal(response.Result(), &list))
		assert.True(t, list.IsIncomplete)
		item := completionItemByLabel(list.Items, "cm")
		require.NotNil(t, item)
		require.NotNil(t, item.Documentation)
		assert.Equal(t, "Multiplier: 10", item.Documentation.Value)
		assert.Nil(t, item.Data)
		assert.Zero(t, s.completionDocs.nextID)
	})

	const filename = "main.xgo"
	source, pos := typeDisplayTestSource(t, `func Pick(value int) int { return value }
var fn func(int) int = Pi|ck
`)

	newServerWithFullCache := func(t *testing.T) (*Server, func(string, any) *jsonrpc2.Response, map[string]json.RawMessage) {
		t.Helper()
		s := newImportTestServer(t, map[string][]byte{filename: []byte(source)})
		t.Cleanup(s.Close)
		call := initializeCompletionClient(t, s, Markdown, []string{"documentation"}, true)
		oldItem := requestPickCompletion(t, s, call, filename, pos)
		// Let each reply enter the cache before sending the next request.
		synctest.Wait()
		for range maxRecentCompletionBatches - 1 {
			requestPickCompletion(t, s, call, filename, pos)
			synctest.Wait()
		}
		return s, call, oldItem
	}

	t.Run("Cancelled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, call, oldItem := newServerWithFullCache(t)

			replier := requireValueAs[*mockReplier](t, s.replier)
			s.replier = &cancelCompletionReplier{mockReplier: replier, server: s}
			request, err := jsonrpc2.NewCall(jsonrpc2.NewStringID("cancelled"), "textDocument/completion",
				CompletionParams{TextDocumentPositionParams: TextDocumentPositionParams{
					TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
					Position:     pos,
				}})
			require.NoError(t, err)
			require.NoError(t, s.HandleMessage(request))
			response := replier.waitForResponse(request.ID(), 5*time.Second)
			require.NotNil(t, response)
			assert.ErrorIs(t, response.Err(), requestCancelled)

			response = call("completionItem/resolve", oldItem)
			require.NoError(t, response.Err())
			var resolved map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Result(), &resolved))
			assert.Contains(t, resolved, "documentation")
		})
	})

	t.Run("DeliveryFailed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, call, oldItem := newServerWithFullCache(t)

			replier := requireValueAs[*mockReplier](t, s.replier)
			failedID := jsonrpc2.NewStringID("failed-delivery")
			deliveryErr := errors.New("completion delivery failed")
			var failedItem map[string]json.RawMessage
			var duringReply json.RawMessage
			s.replier = &completionResponseReplier{
				mockReplier: replier,
				id:          failedID,
				deliver: func(response *jsonrpc2.Response) error {
					var items []map[string]json.RawMessage
					if err := json.Unmarshal(response.Result(), &items); err != nil {
						return err
					}
					for _, item := range items {
						if string(item["label"]) == `"Pick"` {
							failedItem = item
							resolved, err := s.completionItemResolve(maps.Clone(item))
							if err != nil {
								return err
							}
							duringReply = resolved["documentation"]
							break
						}
					}
					return deliveryErr
				},
			}
			request, err := jsonrpc2.NewCall(failedID, "textDocument/completion",
				CompletionParams{TextDocumentPositionParams: TextDocumentPositionParams{
					TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
					Position:     pos,
				}})
			require.NoError(t, err)
			require.NoError(t, s.HandleMessage(request))
			response := replier.waitForResponse(request.ID(), 5*time.Second)
			require.NotNil(t, response)
			require.ErrorIs(t, response.Err(), deliveryErr)
			require.Contains(t, failedItem, "data")
			assert.Contains(t, string(duringReply), "(value int) int")

			response = call("completionItem/resolve", oldItem)
			require.NoError(t, response.Err())
			var resolvedOld map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Result(), &resolvedOld))
			assert.Contains(t, resolvedOld, "documentation")

			response = call("completionItem/resolve", failedItem)
			require.NoError(t, response.Err())
			var resolvedFailed map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Result(), &resolvedFailed))
			assert.Equal(t, failedItem, resolvedFailed)
		})
	})
}

type cancelCompletionReplier struct {
	*mockReplier
	server *Server
}

func (r *cancelCompletionReplier) ReplyMessage(message jsonrpc2.Message) error {
	if notification, ok := message.(*jsonrpc2.Notification); ok && notification.Method() == "telemetry/event" {
		var params struct {
			Call struct {
				ID json.RawMessage
			}
		}
		if err := json.Unmarshal(notification.Params(), &params); err != nil {
			return err
		}
		if string(params.Call.ID) == `"cancelled"` {
			if err := r.server.cancelRequest(&CancelParams{ID: "cancelled"}); err != nil {
				return err
			}
		}
	}
	return r.mockReplier.ReplyMessage(message)
}

type completionResponseReplier struct {
	*mockReplier
	id      jsonrpc2.ID
	deliver func(*jsonrpc2.Response) error
}

func (r *completionResponseReplier) ReplyMessage(message jsonrpc2.Message) error {
	if response, ok := message.(*jsonrpc2.Response); ok && response.ID() == r.id && response.Err() == nil {
		return r.deliver(response)
	}
	return r.mockReplier.ReplyMessage(message)
}

func TestServerCompletionDocumentationCache(t *testing.T) {
	const overview = "var cachedCompletionValue int"

	t.Run("RecentResults", func(t *testing.T) {
		s := newTestServer(t, nil)
		t.Cleanup(s.Close)
		var sources []*deferredCompletionItemData
		for range maxRecentCompletionBatches + 1 {
			items := []CompletionItem{(symbolDefinition{Overview: overview}).completionItem(Markdown, true, nil)}
			batch := s.prepareCompletionDocumentation(items, Markdown)
			s.beginCompletionReply(batch)
			s.finishCompletionReply(batch.firstID, nil)
			source := requireValueAs[*deferredCompletionItemData](t, items[0].Data)
			require.NotZero(t, source.DocumentationID)
			sources = append(sources, source)
		}
		batch := s.prepareCompletionDocumentation([]CompletionItem{{Label: "for"}}, Markdown)
		assert.Empty(t, batch.items)
		expired, _ := s.completionDocs.lookup(sources[0].DocumentationID)
		assert.Nil(t, expired)
		for _, want := range sources[1:] {
			source, kind := s.completionDocs.lookup(want.DocumentationID)
			assert.Same(t, want, source)
			assert.Equal(t, Markdown, kind)
		}
	})

	t.Run("Close", func(t *testing.T) {
		s := newTestServer(t, nil)
		t.Cleanup(s.Close)
		def := symbolDefinition{Overview: overview}
		published := s.prepareCompletionDocumentation([]CompletionItem{def.completionItem(Markdown, true, nil)}, Markdown)
		s.beginCompletionReply(published)
		s.finishCompletionReply(published.firstID, nil)
		source, _ := s.completionDocs.lookup(published.firstID)
		require.NotNil(t, source)

		pending := s.prepareCompletionDocumentation([]CompletionItem{def.completionItem(Markdown, true, nil)}, Markdown)
		s.beginCompletionReply(pending)
		source, _ = s.completionDocs.lookup(pending.firstID)
		require.NotNil(t, source)

		s.Close()
		s.finishCompletionReply(pending.firstID, nil)
		source, _ = s.completionDocs.lookup(pending.firstID)
		assert.Nil(t, source)
		source, _ = s.completionDocs.lookup(published.firstID)
		assert.Nil(t, source)
		items := []CompletionItem{def.completionItem(Markdown, true, nil)}
		batch := s.prepareCompletionDocumentation(items, Markdown)
		assert.Empty(t, batch.items)
		assert.Zero(t, requireValueAs[*deferredCompletionItemData](t, items[0].Data).DocumentationID)
	})

	t.Run("ConcurrentResults", func(t *testing.T) {
		s := newTestServer(t, nil)
		t.Cleanup(s.Close)
		results := make([][]CompletionItem, maxRecentCompletionBatches)
		var group sync.WaitGroup
		for i := range results {
			items := []CompletionItem{(symbolDefinition{Overview: overview}).completionItem(Markdown, true, nil)}
			results[i] = items
			group.Go(func() {
				batch := s.prepareCompletionDocumentation(items, Markdown)
				s.beginCompletionReply(batch)
				s.finishCompletionReply(batch.firstID, nil)
			})
		}
		group.Wait()

		for _, items := range results {
			want := requireValueAs[*deferredCompletionItemData](t, items[0].Data)
			require.NotZero(t, want.DocumentationID)
			source, _ := s.completionDocs.lookup(want.DocumentationID)
			assert.Same(t, want, source)
		}
	})

	for _, tt := range []struct {
		name            string
		count           int
		bytes           int
		lookupImportDoc importDocLookup
	}{
		{name: "TooManyItems", count: maxCompletionDocumentationItems + 1},
		{name: "TooMuchDocumentation", count: 1, bytes: maxCompletionDocumentationBytes},
		{
			name:  "TooManyImportItems",
			count: maxCompletionDocumentationItems + 1,
			lookupImportDoc: func(string) (name, detail string) {
				return "versioned", "Exports a value."
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t, nil)
			t.Cleanup(s.Close)
			def := symbolDefinition{
				ID:       XGoDefinitionIdentifier{Package: new("example.com/versioned/v2")},
				Overview: overview,
				Detail:   strings.Repeat("x", tt.bytes),
			}
			items := make([]CompletionItem, tt.count)
			items[0] = def.completionItem(PlainText, true, tt.lookupImportDoc)
			require.Nil(t, items[0].Documentation)
			data := requireValueAs[*deferredCompletionItemData](t, items[0].Data)
			s.prepareCompletionDocumentation(items, PlainText)
			assert.Equal(t, def.completionItem(PlainText, false, tt.lookupImportDoc), items[0])
			assert.Zero(t, len(data.overview)+len(data.detail))
			assert.Nil(t, data.lookupImportDoc)
			assert.Zero(t, s.completionDocs.nextID)
		})
	}
}

func initializeCompletionClient(t *testing.T, s *Server, kind MarkupKind, properties []string, wantResolve bool) func(string, any) *jsonrpc2.Response {
	t.Helper()
	replier := newMockReplier()
	s.replier = replier
	var id int64
	call := func(method string, params any) *jsonrpc2.Response {
		t.Helper()
		id++
		request, err := jsonrpc2.NewCall(jsonrpc2.NewIntID(id), method, params)
		require.NoError(t, err)
		require.NoError(t, s.HandleMessage(request))
		response := replier.waitForResponse(request.ID(), 5*time.Second)
		require.NotNil(t, response)
		return response
	}

	response := call("initialize", InitializeParams{XInitializeParams: protocol.XInitializeParams{
		RootURI: "file:///",
		Capabilities: ClientCapabilities{
			TextDocument: protocol.TextDocumentClientCapabilities{
				Completion: CompletionClientCapabilities{CompletionItem: protocol.ClientCompletionItemOptions{
					DocumentationFormat: []MarkupKind{kind},
					ResolveSupport:      &protocol.ClientCompletionItemResolveOptions{Properties: properties},
				}},
			},
		},
	}})
	require.NoError(t, response.Err())
	var result InitializeResult
	require.NoError(t, json.Unmarshal(response.Result(), &result))
	require.NotNil(t, result.Capabilities.CompletionProvider)
	require.Equal(t, wantResolve, result.Capabilities.CompletionProvider.ResolveProvider)
	return call
}

func requestPickCompletion(t *testing.T, s *Server, call func(string, any) *jsonrpc2.Response, filename string, pos Position) map[string]json.RawMessage {
	t.Helper()
	response := call("textDocument/completion", CompletionParams{TextDocumentPositionParams: TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: s.toDocumentURI(filename)},
		Position:     pos,
	}})
	require.NoError(t, response.Err())
	var items []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Result(), &items))
	for _, item := range items {
		if string(item["label"]) == `"Pick"` {
			return item
		}
	}
	require.FailNow(t, "Missing Pick completion")
	return nil
}
