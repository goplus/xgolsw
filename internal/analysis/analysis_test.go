package analysis

import (
	"testing"

	"github.com/goplus/xgolsw/internal/analysis/passes/appends"
	"github.com/goplus/xgolsw/internal/analysis/passes/propertyname"
	"github.com/goplus/xgolsw/internal/analysis/protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnalyzerSeverity(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		analyzer := &Analyzer{}
		assert.Equal(t, protocol.SeverityWarning, analyzer.Severity())
	})

	t.Run("Configured", func(t *testing.T) {
		analyzer := &Analyzer{severity: protocol.SeverityError}
		assert.Equal(t, protocol.SeverityError, analyzer.Severity())
	})
}

func TestDefaultAnalyzers(t *testing.T) {
	for _, tt := range []struct {
		name     string
		key      string
		analyzer *protocol.Analyzer
	}{
		{name: "Appends", key: "appends", analyzer: appends.Analyzer},
		{name: "PropertyName", key: "propertyname", analyzer: propertyname.Analyzer},
	} {
		t.Run(tt.name, func(t *testing.T) {
			registered := DefaultAnalyzers[tt.key]
			require.NotNil(t, registered)
			assert.Same(t, tt.analyzer, registered.Analyzer())
			assert.Equal(t, tt.key, registered.String())
			assert.True(t, registered.EnabledByDefault())
			assert.Equal(t, protocol.SeverityWarning, registered.Severity())
		})
	}
}
