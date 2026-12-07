package server

import (
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goplus/xgolsw/internal/config"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/internal/testframework"
	"github.com/goplus/xgolsw/protocol"
	"github.com/goplus/xgolsw/xgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerSyncGoxMod(t *testing.T) {
	const goxModURI = "file:///" + config.GoxModPath
	const definition = `project main.actor App example.com/framework
class -embed *.actor Item
import helper example.com/framework
`
	files := newFileMap(map[string][]byte{
		"main.actor":     []byte("var Limit = helper.Limit\n"),
		"nested/gox.mod": []byte(definition),
	})
	var goxMod atomic.Pointer[xgo.File]
	var modTime int64
	setGoxMod := func(contents string) {
		modTime++
		goxMod.Store(&xgo.File{Content: []byte(contents), ModTime: time.UnixMilli(modTime)})
	}
	provider := func() map[string]*xgo.File {
		provided := maps.Clone(files)
		if file := goxMod.Load(); file != nil {
			provided[config.GoxModPath] = file
		}
		return provided
	}
	data, err := pkgdata.New(testframework.NewPkgDataZip(t))
	require.NoError(t, err)
	proj, _, loader, err := config.NewProject(files, config.Options{PkgData: data})
	require.NoError(t, err)
	replier := newMockReplier()
	s := New(proj, loader, replier, provider, &MockScheduler{}, data.ListPkgs, data.GetPkgDoc)
	t.Cleanup(s.Close)

	initial := s.requestProject()
	assert.False(t, initial.Module().IsClass(".actor"))
	setGoxMod(definition)
	loaded := s.requestProject()
	assert.True(t, loaded.Module().IsClass(".actor"))
	requireNoDiagnostics(t, s)
	setGoxMod(definition)
	assert.Same(t, loaded.Module(), s.requestProject().Module())

	document := TextDocumentIdentifier{URI: goxModURI}
	for _, tt := range []struct {
		source   string
		message  string
		position Position
	}{
		{"xgo 1.7.5\n\nproject\n", "usage: project", Position{Line: 2}},
		{"xgo 1.7.5\n\nproject \"\U0001f600\n", "unexpected newline in string", Position{Line: 2, Character: 11}},
	} {
		setGoxMod(tt.source)
		report, err := s.textDocumentDiagnostic(&DocumentDiagnosticParams{TextDocument: document})
		require.NoError(t, err)
		items := requireRelatedFullDocumentDiagnosticReport(t, report).Items
		require.Len(t, items, 1)
		assert.Contains(t, items[0].Message, tt.message)
		assert.Equal(t, tt.position, items[0].Range.Start)
		assert.Equal(t, items, requirePublishedDiagnostics(t, replier, goxModURI))
		assert.Same(t, loaded.Module(), s.requestProject().Module())

		workspaceReport, err := s.workspaceDiagnostic(&WorkspaceDiagnosticParams{})
		require.NoError(t, err)
		diagnostics := make(map[DocumentURI][]Diagnostic, len(workspaceReport.Items))
		for _, item := range workspaceReport.Items {
			fullReport := requireWorkspaceFullDocumentDiagnosticReport(t, item)
			diagnostics[fullReport.URI] = fullReport.Items
		}
		assert.Equal(t, map[DocumentURI][]Diagnostic{
			goxModURI:            items,
			"file:///main.actor": {},
		}, diagnostics)
	}

	require.NoError(t, s.didOpen(&DidOpenTextDocumentParams{
		TextDocument: protocol.TextDocumentItem{URI: goxModURI, Version: 1, Text: definition},
	}))
	requireNoDiagnostics(t, s)
	assert.Empty(t, requirePublishedDiagnostics(t, replier, goxModURI))
	require.NoError(t, s.didChange(&DidChangeTextDocumentParams{
		TextDocument: protocol.VersionedTextDocumentIdentifier{
			TextDocumentIdentifier: document,
			Version:                2,
		},
		ContentChanges: []protocol.TextDocumentContentChangeEvent{{Text: "xgo 1.7.5\n"}},
	}))
	assert.False(t, s.requestProject().Module().IsClass(".actor"))
	assert.Empty(t, requirePublishedDiagnostics(t, replier, goxModURI))

	require.NoError(t, s.didClose(&DidCloseTextDocumentParams{TextDocument: document}))
	report, err := s.textDocumentDiagnostic(&DocumentDiagnosticParams{TextDocument: document})
	require.NoError(t, err)
	items := requireRelatedFullDocumentDiagnosticReport(t, report).Items
	require.Len(t, items, 1)
	assert.Equal(t, items, requirePublishedDiagnostics(t, replier, goxModURI))

	goxMod.Store(nil)
	assert.Same(t, initial.Module(), s.requestProject().Module())
	assert.True(t, loaded.Module().IsClass(".actor"))
}
