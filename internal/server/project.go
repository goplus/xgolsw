package server

import (
	"bytes"
	"maps"

	"github.com/goplus/xgolsw/internal/config"
	"github.com/goplus/xgolsw/xgo"
)

// providerSnapshot records the invocation order and files from a provider read.
type providerSnapshot struct {
	sequence uint64
	files    map[string]*xgo.File
}

// readProviderFiles invokes the provider outside projectMu so callbacks may
// reenter the server. Sequence numbers keep delayed reads from undoing newer ones.
func (s *Server) readProviderFiles() providerSnapshot {
	if s.ctx.Err() != nil {
		return providerSnapshot{}
	}
	sequence := s.providerSequence.Add(1)
	return providerSnapshot{sequence: sequence, files: s.fileMapGetter()}
}

// getProj returns the mutable workspace used for document updates.
func (s *Server) getProj() *xgo.Project {
	return s.workspaceRootFS
}

// requestProject synchronizes source files and finishes type checking before
// requests can read syntax that the compiler mutates. Requests for the same
// revision share the snapshot and its analysis caches.
func (s *Server) requestProject() *xgo.Project {
	proj := s.syncProject()
	proj.TypeInfo()
	return proj
}

// syncProject returns a stable source snapshot after refreshing provider files.
func (s *Server) syncProject() *xgo.Project {
	proj, _ := s.syncProjectSnapshot()
	return proj
}

// syncProjectSnapshot refreshes provider files and returns a snapshot and its gox.mod diagnostic.
// Provider callbacks and analysis run without holding the document state lock.
func (s *Server) syncProjectSnapshot() (*xgo.Project, *Diagnostic) {
	files := s.readProviderFiles()
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	s.syncFilesLocked(files)
	return s.projectSnapshotLocked(), s.goxModDiagnostic
}

// syncFilesLocked merges provider files with open documents. The caller holds projectMu.
func (s *Server) syncFilesLocked(snapshot providerSnapshot) {
	if snapshot.sequence > s.providerSnapshot.sequence {
		s.providerSnapshot = providerSnapshot{sequence: snapshot.sequence, files: maps.Clone(snapshot.files)}
	}
	provided := s.providerSnapshot.files
	if len(s.openFiles) != 0 {
		provided = make(map[string]*xgo.File, len(provided)+len(s.openFiles))
		maps.Copy(provided, s.providerSnapshot.files)
		maps.Copy(provided, s.openFiles)
	}
	proj := s.getProj()
	revision := proj.Revision()
	proj.UpdateFiles(provided)
	s.syncGoxModLocked()
	if proj.Revision() != revision {
		s.queueOpenDiagnosticsLocked()
	}
}

// syncGoxModLocked reloads class frameworks when the effective gox.mod changes.
// Invalid edits keep the current module and update the gox.mod diagnostic.
// The caller holds projectMu.
func (s *Server) syncGoxModLocked() {
	if s.moduleLoader == nil {
		return
	}
	proj := s.getProj()
	file, _ := proj.File(config.GoxModPath)
	previous := s.goxModFile
	s.goxModFile = file
	if file == previous || (file != nil && previous != nil && bytes.Equal(file.Content, previous.Content)) {
		return
	}

	module, err := s.moduleLoader.Load(file)
	if err == nil && proj.Module() != module {
		proj.SetModule(module)
	}
	hadDiagnostic := s.goxModDiagnostic != nil
	s.goxModDiagnostic = nil
	if err != nil {
		s.goxModDiagnostic = newGoxModDiagnostic(file, err)
	}
	if hadDiagnostic || err != nil {
		s.queueDiagnosticsLocked(s.toDocumentURI(config.GoxModPath), &diagnosticRequest{clear: err == nil})
	}
}

// projectSnapshotLocked reuses the snapshot until workspace files or configuration
// change. Resource edits can reuse checked syntax and its source positions.
// The caller holds projectMu. Returned snapshots must not be modified.
func (s *Server) projectSnapshotLocked() *xgo.Project {
	proj := s.getProj()
	if revision := proj.Revision(); s.analysisSnapshot == nil || s.analysisRevision != revision {
		s.analysisSnapshot = proj.ForkWithSourceCaches(s.analysisSnapshot)
		s.analysisRevision = revision
	}
	return s.analysisSnapshot
}
