package server

import (
	"encoding/json"
	"math/rand/v2"
	"sync"

	"github.com/goplus/xgolsw/jsonrpc2"
)

// completionItemResolve fills documentation while preserving all other fields
// of the client-provided item, including its opaque data.
func (s *Server) completionItemResolve(item map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if current := item["documentation"]; len(current) > 0 && string(current) != "null" {
		return item, nil
	}
	var ref completionDocumentationReference
	if err := UnmarshalJSON(item["data"], &ref); err != nil || ref.DocumentationID == 0 {
		return item, nil
	}
	source, kind := s.completionDocs.lookup(ref.DocumentationID)
	if source == nil {
		return item, nil
	}
	documentation, err := json.Marshal(source.renderDocumentation(kind))
	if err != nil {
		return nil, err
	}
	item["documentation"] = documentation
	return item, nil
}

// runCompletionCall assigns documentation references before encoding the reply,
// exposes them during delivery, and retains them after successful delivery.
func (s *Server) runCompletionCall(call *jsonrpc2.Call, params *CompletionParams) {
	var batch completionDocumentationBatch
	s.runForCallWithReplyHooks(call, func() (any, error) {
		list, deferredKind, err := s.collectCompletion(params, true)
		if deferredKind != "" {
			batch = s.prepareCompletionDocumentation(list.Items, deferredKind)
		}
		return list.lspResult(), err
	}, func(err error) {
		if err == nil && len(batch.items) > 0 {
			s.beginCompletionReply(batch)
		}
	}, func(err error) {
		if len(batch.items) > 0 {
			s.finishCompletionReply(batch.firstID, err)
		}
	})
}

// completionDocumentationReference is the part of item data used to resolve documentation.
type completionDocumentationReference struct {
	DocumentationID uint64 `json:"documentationId,string,omitempty"`
}

// importDocLookup returns the name and documentation for an import candidate.
type importDocLookup func(pkgPath string) (name, detail string)

// deferredCompletionItemData holds a symbol item's reference and the source
// needed to render its documentation.
type deferredCompletionItemData struct {
	completionDefinitionData
	completionDocumentationReference

	overview        string
	detail          string
	lookupImportDoc importDocLookup
}

// renderDocumentation produces the same documentation as an inline symbol item.
func (d *deferredCompletionItemData) renderDocumentation(kind MarkupKind) *Or_CompletionItem_documentation {
	def := symbolDefinition{ID: *d.Definition, Overview: d.overview, Detail: d.detail}
	if d.lookupImportDoc != nil {
		def.setImportDocumentation(d.lookupImportDoc(*def.ID.Package))
	}
	return completionDocumentation(def.markupContent(kind))
}

const (
	maxCompletionDocumentationItems = 4096
	maxCompletionDocumentationBytes = 1 << 20
)

// shortCompletionDocumentationBytes is a rough cutoff based on the overhead of
// a reference relative to plaintext documentation. The reference adds up to
// 20 decimal digits and two field name bytes.
const shortCompletionDocumentationBytes = 22

// prepareCompletionDocumentation assigns references before encoding the reply.
// Short single-item and oversized results carry inline documentation.
func (s *Server) prepareCompletionDocumentation(items []CompletionItem, kind MarkupKind) completionDocumentationBatch {
	if len(items) > maxCompletionDocumentationItems {
		inlineCompletionDocumentation(items, kind)
		return completionDocumentationBatch{}
	}

	var sources []*deferredCompletionItemData
	var sourceBytes int
	for i, item := range items {
		data, ok := item.Data.(*deferredCompletionItemData)
		if !ok {
			continue
		}
		if sources == nil {
			sources = make([]*deferredCompletionItemData, 0, len(items)-i)
		}
		sources = append(sources, data)
		sourceBytes += len(data.overview) + len(data.detail)
	}
	if len(sources) == 0 {
		return completionDocumentationBatch{}
	}
	// Inline a single item with known short documentation to save a resolve round trip.
	shortSingleItem := len(items) == 1 && sources[0].lookupImportDoc == nil && sourceBytes <= shortCompletionDocumentationBytes
	if shortSingleItem || sourceBytes > maxCompletionDocumentationBytes {
		inlineCompletionDocumentation(items, kind)
		return completionDocumentationBatch{}
	}

	cache := &s.completionDocs
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if s.ctx.Err() != nil {
		return completionDocumentationBatch{}
	}
	if cache.nextID == 0 {
		// Start each instance at a separate point in the reference space.
		cache.nextID = rand.Uint64() >> 1
	}
	for _, data := range sources {
		cache.nextID++
		data.DocumentationID = cache.nextID
	}
	return completionDocumentationBatch{firstID: sources[0].DocumentationID, kind: kind, items: sources}
}

// inlineCompletionDocumentation renders the documentation in the reply.
func inlineCompletionDocumentation(items []CompletionItem, kind MarkupKind) {
	for i := range items {
		item := &items[i]
		data, ok := item.Data.(*deferredCompletionItemData)
		if !ok {
			continue
		}
		item.Documentation = data.renderDocumentation(kind)
		item.Data = &data.XGoCompletionItemData
		// The inline item still points into this allocation.
		data.overview, data.detail = "", ""
		data.lookupImportDoc = nil
	}
}

// completionDocumentationBatch holds immutable documentation for one reply.
type completionDocumentationBatch struct {
	firstID uint64
	kind    MarkupKind
	items   []*deferredCompletionItemData
}

// lookup finds a documentation reference in the batch's consecutive IDs.
func (b completionDocumentationBatch) lookup(id uint64) *deferredCompletionItemData {
	if id >= b.firstID && id-b.firstID < uint64(len(b.items)) {
		return b.items[id-b.firstID]
	}
	return nil
}

const maxRecentCompletionBatches = 4

// completionDocumentationCache keeps in-flight and recently delivered
// documentation batches. Its lock protects publication, lookup, and close.
type completionDocumentationCache struct {
	mu       sync.Mutex
	nextID   uint64
	pending  map[uint64]completionDocumentationBatch
	recent   [maxRecentCompletionBatches]completionDocumentationBatch
	nextSlot int
}

// beginCompletionReply makes the batch available to reentrant resolve calls.
func (s *Server) beginCompletionReply(batch completionDocumentationBatch) {
	cache := &s.completionDocs
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	if cache.pending == nil {
		cache.pending = make(map[uint64]completionDocumentationBatch)
	}
	cache.pending[batch.firstID] = batch
}

// finishCompletionReply clears the pending entry and retains the batch after successful delivery.
func (s *Server) finishCompletionReply(firstID uint64, deliveryErr error) {
	cache := &s.completionDocs
	cache.mu.Lock()
	defer cache.mu.Unlock()
	batch, ok := cache.pending[firstID]
	delete(cache.pending, firstID)
	if !ok || deliveryErr != nil || s.ctx.Err() != nil {
		return
	}
	cache.recent[cache.nextSlot] = batch
	cache.nextSlot = (cache.nextSlot + 1) % len(cache.recent)
}

// lookup returns the documentation source and markup kind for a completion item.
func (c *completionDocumentationCache) lookup(id uint64) (*deferredCompletionItemData, MarkupKind) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, batch := range c.recent {
		if source := batch.lookup(id); source != nil {
			return source, batch.kind
		}
	}
	for _, batch := range c.pending {
		if source := batch.lookup(id); source != nil {
			return source, batch.kind
		}
	}
	return nil, ""
}

// clear releases the documentation batches when the server closes.
func (c *completionDocumentationCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending = nil
	clear(c.recent[:])
}
