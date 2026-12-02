package protocol

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDocumentChangeJSON(t *testing.T) {
	const uri = "file:///main.xgo"
	cases := []struct {
		name     string
		wantJSON string
		want     DocumentChange
	}{
		{
			name:     "TextDocumentEdit",
			wantJSON: `{"textDocument":{"uri":"file:///main.xgo","version":0},"edits":[]}`,
			want: DocumentChange{
				TextDocumentEdit: &TextDocumentEdit{
					TextDocument: OptionalVersionedTextDocumentIdentifier{
						TextDocumentIdentifier: TextDocumentIdentifier{URI: uri},
					},
					Edits: []Or_TextDocumentEdit_edits_Elem{},
				},
			},
		},
		{
			name:     "CreateFile",
			wantJSON: `{"kind":"create","uri":"file:///main.xgo","options":{"ignoreIfExists":true}}`,
			want: DocumentChange{
				CreateFile: &CreateFile{
					Kind:    "create",
					URI:     uri,
					Options: &CreateFileOptions{IgnoreIfExists: true},
				},
			},
		},
		{
			name:     "RenameFile",
			wantJSON: `{"kind":"rename","oldUri":"file:///main.xgo","newUri":"file:///renamed.xgo"}`,
			want: DocumentChange{
				RenameFile: &RenameFile{
					Kind:   "rename",
					OldURI: uri,
					NewURI: "file:///renamed.xgo",
				},
			},
		},
		{
			name:     "DeleteFile",
			wantJSON: `{"kind":"delete","uri":"file:///main.xgo","options":{"ignoreIfNotExists":true}}`,
			want: DocumentChange{
				DeleteFile: &DeleteFile{
					Kind:    "delete",
					URI:     uri,
					Options: &DeleteFileOptions{IgnoreIfNotExists: true},
				},
			},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			assert.True(t, tt.want.Valid())
			raw, err := json.Marshal(&tt.want)
			require.NoError(t, err)
			assert.JSONEq(t, tt.wantJSON, string(raw))

			var got DocumentChange
			require.NoError(t, json.Unmarshal([]byte(tt.wantJSON), &got))
			assert.True(t, got.Valid())
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("ReusedReceiver", func(t *testing.T) {
		got := cases[len(cases)-1].want
		for _, tt := range cases {
			require.NoError(t, json.Unmarshal([]byte(tt.wantJSON), &got), tt.name)
			assert.True(t, got.Valid(), tt.name)
			assert.Equal(t, tt.want, got, tt.name)
		}
	})

	t.Run("TextDocumentEditWithChanges", func(t *testing.T) {
		edit := TextEdit{
			Range: Range{
				Start: Position{Line: 1, Character: 2},
				End:   Position{Line: 1, Character: 5},
			},
			NewText: "count",
		}
		change := DocumentChange{
			TextDocumentEdit: &TextDocumentEdit{
				TextDocument: OptionalVersionedTextDocumentIdentifier{
					Version:                7,
					TextDocumentIdentifier: TextDocumentIdentifier{URI: uri},
				},
				Edits: []Or_TextDocumentEdit_edits_Elem{{Value: edit}},
			},
		}
		const wantJSON = `{
			"textDocument": {"uri": "file:///main.xgo", "version": 7},
			"edits": [{
				"range": {
					"start": {"line": 1, "character": 2},
					"end": {"line": 1, "character": 5}
				},
				"newText": "count"
			}]
		}`
		raw, err := json.Marshal(&change)
		require.NoError(t, err)
		assert.JSONEq(t, wantJSON, string(raw))

		var got DocumentChange
		require.NoError(t, json.Unmarshal([]byte(wantJSON), &got))
		assert.Equal(t, change, got)
	})

	t.Run("InvalidChange", func(t *testing.T) {
		var empty DocumentChange
		assert.False(t, empty.Valid())
		assert.False(t, DocumentChange{CreateFile: new(CreateFile), DeleteFile: new(DeleteFile)}.Valid())
		_, err := json.Marshal(&empty)
		assert.ErrorContains(t, err, "empty DocumentChanges")
		assert.ErrorContains(t, json.Unmarshal([]byte(`{"kind":"copy"}`), &empty), "unexpected kind")
		assert.Error(t, json.Unmarshal([]byte("[]"), &empty))
	})

	t.Run("MalformedEdits", func(t *testing.T) {
		want := DocumentChange{CreateFile: &CreateFile{Kind: "create", URI: uri}}
		got := want
		var typeErr *json.UnmarshalTypeError
		err := json.Unmarshal([]byte(`{"textDocument":{"uri":"file:///main.xgo","version":7},"edits":{}}`), &got)
		require.ErrorAs(t, err, &typeErr)
		assert.Equal(t, "edits", typeErr.Field)
		assert.Equal(t, want, got)
	})
}

func TestTextDocumentEditElementJSON(t *testing.T) {
	const editRangeJSON = `"range":{"start":{"line":1,"character":2},"end":{"line":1,"character":5}}`
	const snippetJSON = `"snippet":{"kind":"snippet","value":"count($0)"}`
	const annotationJSON = `"annotationId":"rename"`
	editRange := Range{
		Start: Position{Line: 1, Character: 2},
		End:   Position{Line: 1, Character: 5},
	}
	plain := TextEdit{Range: editRange, NewText: "count"}
	snippet := StringValue{Kind: "snippet", Value: "count($0)"}
	wrap := func(value any) jsonUnion { return &Or_TextDocumentEdit_edits_Elem{Value: value} }
	testJSONUnion(t, wrap, []jsonUnionVariant{
		{
			name:     "Plain",
			value:    plain,
			wantJSON: `{` + editRangeJSON + `,"newText":"count"}`,
		},
		{
			name:     "Deletion",
			value:    TextEdit{Range: editRange},
			wantJSON: `{` + editRangeJSON + `,"newText":""}`,
		},
		{
			name:     "Annotated",
			value:    AnnotatedTextEdit{AnnotationID: new("rename"), TextEdit: plain},
			wantJSON: `{` + editRangeJSON + `,"newText":"count",` + annotationJSON + `}`,
		},
		{
			name:     "Snippet",
			value:    SnippetTextEdit{Range: editRange, Snippet: snippet},
			wantJSON: `{` + editRangeJSON + `,` + snippetJSON + `}`,
		},
		{
			name: "AnnotatedSnippet",
			value: SnippetTextEdit{
				Range:        editRange,
				Snippet:      snippet,
				AnnotationID: new("rename"),
			},
			wantJSON: `{` + editRangeJSON + `,` + snippetJSON + `,` + annotationJSON + `}`,
		},
	})

	t.Run("MalformedEdit", func(t *testing.T) {
		const wantMissingContent = "unmarshal failed to match one of [AnnotatedTextEdit SnippetTextEdit TextEdit]"
		for _, tt := range []struct{ name, data, wantField string }{
			{"MissingContent", `{` + editRangeJSON + `}`, ""},
			{"NullText", `{` + editRangeJSON + `,"newText":null}`, ""},
			{"MalformedRange", `{"range":"invalid","newText":"count"}`, "range"},
			{"MalformedAnnotation", `{` + editRangeJSON + `,"newText":"count","annotationId":false}`, "annotationId"},
			{"MalformedSnippet", `{` + editRangeJSON + `,"snippet":{"kind":"snippet","value":1}}`, "snippet.value"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				got := Or_TextDocumentEdit_edits_Elem{Value: plain}
				err := json.Unmarshal([]byte(tt.data), &got)
				var unmarshalErr *UnmarshalError
				assert.ErrorAs(t, err, &unmarshalErr)
				if tt.wantField == "" {
					assert.EqualError(t, err, wantMissingContent)
				} else {
					assert.ErrorContains(t, err, tt.wantField)
				}
				assert.Equal(t, plain, got.Value)
			})
		}
	})
}

func TestUnionJSON(t *testing.T) {
	documentation := []jsonUnionVariant{
		{
			name:     "MarkupContent",
			value:    MarkupContent{Kind: Markdown, Value: "**value**"},
			wantJSON: `{"kind":"markdown","value":"**value**"}`,
		},
		{name: "String", value: "plain value", wantJSON: `"plain value"`},
	}
	location := Location{
		URI: "file:///main.xgo",
		Range: Range{
			Start: Position{Line: 1, Character: 2},
			End:   Position{Line: 1, Character: 5},
		},
	}
	const locationJSON = `{"uri":"file:///main.xgo","range":{"start":{"line":1,"character":2},"end":{"line":1,"character":5}}}`
	for _, tt := range []struct {
		name     string
		wrap     func(any) jsonUnion
		variants []jsonUnionVariant
	}{
		{
			name: "CancelRequestID",
			wrap: func(value any) jsonUnion { return &Or_CancelParams_id{Value: value} },
			variants: []jsonUnionVariant{
				{name: "Integer", value: int32(7), wantJSON: "7"},
				{name: "String", value: "request-7", wantJSON: `"request-7"`},
			},
		},
		{
			name:     "CompletionDocumentation",
			wrap:     func(value any) jsonUnion { return &Or_CompletionItem_documentation{Value: value} },
			variants: documentation,
		},
		{
			name:     "SignatureDocumentation",
			wrap:     func(value any) jsonUnion { return &Or_SignatureInformation_documentation{Value: value} },
			variants: documentation,
		},
		{
			name: "DiagnosticCode",
			wrap: func(value any) jsonUnion { return &Or_Diagnostic_code{Value: value} },
			variants: []jsonUnionVariant{
				{name: "Integer", value: int32(12), wantJSON: "12"},
				{name: "String", value: "unknown-property", wantJSON: `"unknown-property"`},
			},
		},
		{
			name: "Definition",
			wrap: func(value any) jsonUnion { return &Or_Definition{Value: value} },
			variants: []jsonUnionVariant{
				{name: "Location", value: location, wantJSON: locationJSON},
				{name: "Locations", value: []Location{location}, wantJSON: "[" + locationJSON + "]"},
			},
		},
		{
			name: "InlayHintLabel",
			wrap: func(value any) jsonUnion { return &Or_InlayHint_label{Value: value} },
			variants: []jsonUnionVariant{
				{
					name:     "LabelParts",
					value:    []InlayHintLabelPart{{Value: "name", Location: &location}},
					wantJSON: `[{"value":"name","location":` + locationJSON + `}]`,
				},
				{name: "String", value: "name:", wantJSON: `"name:"`},
			},
		},
		{
			name:     "InlayHintTooltip",
			wrap:     func(value any) jsonUnion { return &OrPTooltip_textDocument_inlayHint{Value: value} },
			variants: documentation,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testJSONUnion(t, tt.wrap, tt.variants)
		})
	}
}

func TestServerCapabilitiesUnionJSON(t *testing.T) {
	t.Run("TextDocumentSync", func(t *testing.T) {
		wrap := func(value any) jsonUnion { return &Or_ServerCapabilities_textDocumentSync{Value: value} }
		testJSONUnion(t, wrap, []jsonUnionVariant{
			{name: "Kind", value: Incremental, wantJSON: "2"},
			{
				name:     "Options",
				value:    TextDocumentSyncOptions{OpenClose: true, Change: Incremental},
				wantJSON: `{"openClose":true,"change":2}`,
			},
		})
	})

	t.Run("SaveNotification", func(t *testing.T) {
		wrap := func(value any) jsonUnion { return &Or_TextDocumentSyncOptions_save{Value: value} }
		testJSONUnion(t, wrap, []jsonUnionVariant{
			{name: "Options", value: SaveOptions{IncludeText: true}, wantJSON: `{"includeText":true}`},
			{name: "Boolean", value: false, wantJSON: "false"},
		})
	})

	progress := WorkDoneProgressOptions{WorkDoneProgress: true}
	const progressJSON = `{"workDoneProgress":true}`
	for _, tt := range []struct {
		name     string
		wrap     func(any) jsonUnion
		options  any
		wantJSON string
		enabled  bool
	}{
		{
			name:     "HoverProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_hoverProvider{Value: value} },
			options:  HoverOptions{WorkDoneProgressOptions: progress},
			wantJSON: progressJSON,
			enabled:  true,
		},
		{
			name:     "DefinitionProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_definitionProvider{Value: value} },
			options:  DefinitionOptions{WorkDoneProgressOptions: progress},
			wantJSON: progressJSON,
			enabled:  true,
		},
		{
			name:     "TypeDefinitionProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_typeDefinitionProvider{Value: value} },
			options:  TypeDefinitionOptions{WorkDoneProgressOptions: progress},
			wantJSON: progressJSON,
			enabled:  true,
		},
		{
			name:     "ImplementationProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_implementationProvider{Value: value} },
			options:  ImplementationOptions{WorkDoneProgressOptions: progress},
			wantJSON: progressJSON,
			enabled:  true,
		},
		{
			name:     "ReferencesProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_referencesProvider{Value: value} },
			options:  ReferenceOptions{WorkDoneProgressOptions: progress},
			wantJSON: progressJSON,
			enabled:  true,
		},
		{
			name:     "DocumentHighlightProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_documentHighlightProvider{Value: value} },
			options:  DocumentHighlightOptions{WorkDoneProgressOptions: progress},
			wantJSON: progressJSON,
			enabled:  true,
		},
		{
			name:     "CodeActionProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_codeActionProvider{Value: value} },
			options:  CodeActionOptions{CodeActionKinds: []CodeActionKind{QuickFix}},
			wantJSON: `{"codeActionKinds":["quickfix"]}`,
		},
		{
			name:     "DocumentFormattingProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_documentFormattingProvider{Value: value} },
			options:  DocumentFormattingOptions{WorkDoneProgressOptions: progress},
			wantJSON: progressJSON,
			enabled:  true,
		},
		{
			name:     "RenameProvider",
			wrap:     func(value any) jsonUnion { return &Or_ServerCapabilities_renameProvider{Value: value} },
			options:  RenameOptions{PrepareProvider: true},
			wantJSON: `{"prepareProvider":true}`,
			enabled:  true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testJSONUnion(t, tt.wrap, []jsonUnionVariant{
				{name: "Options", value: tt.options, wantJSON: tt.wantJSON},
				{name: "Boolean", value: tt.enabled, wantJSON: strconv.FormatBool(tt.enabled)},
			})
		})
	}
}

type jsonUnion interface {
	json.Marshaler
	json.Unmarshaler
}

type jsonUnionVariant struct {
	name     string
	value    any
	wantJSON string
}

func testJSONUnion(t *testing.T, wrap func(any) jsonUnion, variants []jsonUnionVariant) {
	t.Helper()

	for _, tt := range variants {
		t.Run(tt.name, func(t *testing.T) {
			want := wrap(tt.value)
			data, err := json.Marshal(want)
			require.NoError(t, err)
			assert.JSONEq(t, tt.wantJSON, string(data))

			got := wrap(nil)
			require.NoError(t, json.Unmarshal([]byte(tt.wantJSON), got))
			assert.Equal(t, want, got)
		})
	}

	t.Run("Null", func(t *testing.T) {
		want := wrap(nil)
		data, err := json.Marshal(want)
		require.NoError(t, err)
		assert.JSONEq(t, "null", string(data))

		got := wrap(variants[0].value)
		require.NoError(t, json.Unmarshal([]byte("null"), got))
		assert.Equal(t, want, got)
	})

	t.Run("InvalidType", func(t *testing.T) {
		_, err := json.Marshal(wrap(struct{}{}))
		var marshalErr *json.MarshalerError
		assert.ErrorAs(t, err, &marshalErr)

		var unmarshalErr *UnmarshalError
		assert.ErrorAs(t, json.Unmarshal([]byte("0.5"), wrap(nil)), &unmarshalErr)
	})
}
