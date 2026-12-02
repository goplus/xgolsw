package protocol

import (
	gotypes "go/types"
	"testing"

	"github.com/goplus/xgo/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnalyzerString(t *testing.T) {
	analyzer := &Analyzer{Name: "propertyname"}
	assert.Equal(t, "propertyname", analyzer.String())
}

func TestPassReportRangef(t *testing.T) {
	expr, err := parser.ParseExpr(`play("unknown")`)
	require.NoError(t, err)
	var diagnostics []Diagnostic
	pass := &Pass{
		Report: func(d Diagnostic) { diagnostics = append(diagnostics, d) },
	}

	pass.ReportRangef(expr, "unknown resource %q", "unknown")
	assert.Equal(t, []Diagnostic{{
		Pos:     expr.Pos(),
		End:     expr.End(),
		Message: `unknown resource "unknown"`,
	}}, diagnostics)
}

func TestPassString(t *testing.T) {
	pass := &Pass{
		Analyzer: &Analyzer{Name: "propertyname"},
		Pkg:      gotypes.NewPackage("example.com/game", "game"),
	}
	assert.Equal(t, "propertyname@example.com/game", pass.String())
}
