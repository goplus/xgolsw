/*
 * Copyright (c) 2025 The XGo Authors (xgo.dev). All rights reserved.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package xgo

import (
	gotypes "go/types"
	"io/fs"
	"iter"
	"maps"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goplus/xgo/token"
	"golang.org/x/sync/singleflight"
)

const (
	// FeatASTCache enables AST cache building.
	FeatASTCache = 1 << iota

	// FeatTypeInfoCache enables TypeInfo cache building.
	FeatTypeInfoCache

	// FeatPkgDocCache enables PkgDoc cache building.
	FeatPkgDocCache

	// FeatAll enables all features.
	FeatAll = FeatASTCache | FeatTypeInfoCache | FeatPkgDocCache
)

// cacheFeature represents a cache feature configuration that maps feature
// flags to their corresponding cache builders.
type cacheFeature struct {
	flag    uint
	kind    CacheKind
	builder any
}

// builtinCacheFeatures defines the built-in cache features and their configurations.
var builtinCacheFeatures = []cacheFeature{
	{FeatASTCache, astFileCacheKind{}, buildASTFileCache},
	{FeatASTCache, astPackageCacheKind{}, buildASTPackageCache},
	{FeatTypeInfoCache, typeInfoCacheKind{}, buildTypeInfoCache},
	{FeatPkgDocCache, pkgDocCacheKind{}, buildPkgDocCache},
}

// File represents a file in an XGo project.
type File struct {
	Content []byte
	// ModTime tracks changes from the external file map used by [Project.UpdateFiles].
	ModTime time.Time
	// Version tracks LSP document updates independently of ModTime.
	Version int
}

// Project represents an XGo project.
type Project struct {
	PkgPath  string
	Importer gotypes.Importer
	Fset     *token.FileSet

	mu                 sync.RWMutex
	module             *Module
	unsupportedImports []string // Immutable once assigned.
	files              map[string]*File
	filesSnapshot      atomic.Pointer[map[string]*File] // Immutable snapshot for lock-free file reads.

	// astMu serializes package initialization and type checking across snapshots
	// sharing an importer. It also excludes documentation reads while the compiler
	// mutates syntax.
	astMu *sync.Mutex

	cacheBuilders map[CacheKind]cacheRegistration
	caches        map[CacheKind]dataOrErr
	cacheSFG      singleflight.Group
	cacheRevision uint64 // Changes whenever files or module configuration invalidate caches.
	sharedAST     bool   // Cached syntax is shared with another project instance.

	// sourceRevision is shared by forks with the same source and module.
	sourceRevision *byte

	fileCacheBuilders map[CacheKind]FileCacheBuilder
	fileCaches        map[fileCacheKey]dataOrErr
	fileCacheSFG      singleflight.Group
}

// NewProject creates a project with XGo's builtin class frameworks, optional static
// files, and features. Use SetModule to configure additional frameworks.
func NewProject(fset *token.FileSet, files map[string]*File, feats uint) *Project {
	if fset == nil {
		fset = token.NewFileSet()
	}
	proj := &Project{
		module:            defaultModule,
		Fset:              fset,
		files:             make(map[string]*File),
		astMu:             new(sync.Mutex),
		cacheBuilders:     make(map[CacheKind]cacheRegistration),
		caches:            make(map[CacheKind]dataOrErr),
		sourceRevision:    new(byte),
		fileCacheBuilders: make(map[CacheKind]FileCacheBuilder),
		fileCaches:        make(map[fileCacheKey]dataOrErr),
	}
	if files != nil {
		maps.Copy(proj.files, files)
	}
	proj.updateFilesSnapshot()
	for _, feat := range builtinCacheFeatures {
		if feat.flag&feats != 0 {
			switch builder := feat.builder.(type) {
			case CacheBuilder:
				proj.cacheBuilders[feat.kind] = cacheRegistration{build: builder, sourceOnly: true}
			case FileCacheBuilder:
				proj.fileCacheBuilders[feat.kind] = builder
			}
		}
	}
	return proj
}

// Snapshot creates a snapshot of the project. Completed analysis can be shared,
// but syntax awaiting type checking must be rebuilt because the compiler mutates it.
// Sharing checked syntax marks both projects so their next edits rebuild the ASTs.
func (p *Project) Snapshot() *Project {
	p.mu.Lock()
	defer p.mu.Unlock()

	proj := &Project{
		PkgPath:            p.PkgPath,
		module:             p.module,
		unsupportedImports: p.unsupportedImports,
		Importer:           p.Importer,
		Fset:               p.Fset,
		files:              maps.Clone(p.files),
		astMu:              p.astMu,
		cacheBuilders:      maps.Clone(p.cacheBuilders),
		caches:             maps.Clone(p.caches),
		sourceRevision:     p.sourceRevision,
		fileCacheBuilders:  maps.Clone(p.fileCacheBuilders),
		fileCaches:         maps.Clone(p.fileCaches),
	}
	if _, typeChecking := p.cacheBuilders[typeInfoCacheKind{}]; typeChecking {
		for key := range p.fileCaches {
			if key.kind != (astFileCacheKind{}) {
				continue
			}
			if _, checked := p.caches[typeInfoCacheKind{}]; checked {
				p.sharedAST = true
				proj.sharedAST = true
			} else {
				clear(proj.caches)
				clear(proj.fileCaches)
			}
			break
		}
	}
	proj.filesSnapshot.Store(p.filesSnapshot.Load())
	return proj
}

// SnapshotWithOverlay creates a snapshot with overlay files applied.
func (p *Project) SnapshotWithOverlay(overlay map[string]*File) *Project {
	snapshot := p.Snapshot()
	for path, file := range overlay {
		snapshot.PutFile(path, file)
	}
	return snapshot
}

// Fork creates a project with the same files and configuration but a fresh file
// set and empty analysis caches. Type checking remains serialized with the
// original project and its snapshots because they share an importer.
func (p *Project) Fork() *Project {
	p.mu.RLock()
	defer p.mu.RUnlock()
	proj := &Project{
		PkgPath:            p.PkgPath,
		Importer:           p.Importer,
		Fset:               token.NewFileSet(),
		module:             p.module,
		unsupportedImports: p.unsupportedImports,
		files:              maps.Clone(p.files),
		astMu:              p.astMu,
		cacheBuilders:      maps.Clone(p.cacheBuilders),
		caches:             make(map[CacheKind]dataOrErr),
		sourceRevision:     p.sourceRevision,
		fileCacheBuilders:  maps.Clone(p.fileCacheBuilders),
		fileCaches:         make(map[fileCacheKey]dataOrErr),
	}
	proj.filesSnapshot.Store(p.filesSnapshot.Load())
	return proj
}

// ForkWithSourceCaches forks p and reuses checked source from an earlier fork of
// p with the same source, module, package path, and comparable configured
// importer. The default importer and failed imports prevent reuse.
//
// Each fork owns its file set and shares position records only for checked
// source. Non-source caches are built afresh. After reuse, the next file change
// in either fork discards that fork's cached syntax.
func (p *Project) ForkWithSourceCaches(previous *Project) *Project {
	proj := p.Fork()
	if previous == nil {
		return proj
	}

	previous.mu.Lock()
	defer previous.mu.Unlock()
	if previous.sourceRevision != proj.sourceRevision || previous.PkgPath != proj.PkgPath ||
		!sameImporter(previous.Importer, proj.Importer) {
		return proj
	}
	checked, ok := previous.caches[typeInfoCacheKind{}].(*typeInfoCache)
	if !ok || checked.importFailed {
		return proj
	}

	files := make([]*token.File, 0, len(checked.astPkg.Files))
	for _, file := range checked.astPkg.Files {
		if entry := previous.Fset.File(file.Pos()); entry != nil {
			files = append(files, entry)
		}
	}
	proj.Fset.AddExistingFiles(files...)
	for kind, registration := range proj.cacheBuilders {
		if data, ok := previous.caches[kind]; registration.sourceOnly && ok {
			if _, err := decodeDataOrErr(data); err == nil {
				proj.caches[kind] = data
			}
		}
	}
	for key, data := range previous.fileCaches {
		if key.kind == (astFileCacheKind{}) && proj.module.isSourceFile(key.path) {
			proj.fileCaches[key] = data
		}
	}
	previous.sharedAST = true
	proj.sharedAST = true
	return proj
}

// sameImporter reports whether forks can share a configured importer. The
// filesystem importer is recreated for each check and uses that fork's file set.
func sameImporter(a, b gotypes.Importer) bool {
	return a != nil && b != nil && reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable() && a == b
}

// Revision returns this project instance's file and module revision.
func (p *Project) Revision() uint64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cacheRevision
}

// Files returns an iterator over all file path-content pairs in the project.
func (p *Project) Files() iter.Seq2[string, *File] {
	snapshot := p.filesSnapshot.Load()
	return maps.All(*snapshot)
}

// File gets a file from the project.
func (p *Project) File(path string) (file *File, ok bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	file, ok = p.files[path]
	return
}

// PutFile puts a file into the project.
func (p *Project) PutFile(path string, file *File) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.files[path] = file
	p.updateFilesSnapshot()
	p.deleteFileCache(path)
}

// DeleteFile deletes a file from the project.
func (p *Project) DeleteFile(path string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.files[path]; ok {
		delete(p.files, path)
		p.updateFilesSnapshot()
		p.deleteFileCache(path)
		return nil
	}
	return fs.ErrNotExist
}

// RenameFile renames a file in the project.
func (p *Project) RenameFile(oldPath, newPath string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	file, ok := p.files[oldPath]
	if !ok {
		return fs.ErrNotExist
	}
	if _, ok := p.files[newPath]; ok {
		return fs.ErrExist
	}

	p.files[newPath] = file
	delete(p.files, oldPath)
	p.updateFilesSnapshot()
	p.deleteFileCache(oldPath, newPath)
	return nil
}

// UpdateFiles updates all files in the project with the provided map of files.
// It removes existing files not present in the new map and updates files from
// the new map. Existing files retain their LSP document versions.
func (p *Project) UpdateFiles(newFiles map[string]*File) {
	p.mu.Lock()
	defer p.mu.Unlock()

	revision := p.cacheRevision
	// Delete files that are not in the new map.
	maps.DeleteFunc(p.files, func(path string, _ *File) bool {
		_, ok := newFiles[path]
		if !ok {
			p.deleteFileCache(path)
		}
		return !ok
	})

	// Add or update files from the new map.
	for path, newFile := range newFiles {
		if oldFile, ok := p.files[path]; ok {
			// Only update if ModTime changed.
			if !oldFile.ModTime.Equal(newFile.ModTime) {
				updated := *newFile
				updated.Version = oldFile.Version
				p.files[path] = &updated
				p.deleteFileCache(path)
			}
		} else {
			// New file, always add.
			p.files[path] = newFile
			p.deleteFileCache(path)
		}
	}

	if p.cacheRevision != revision {
		p.updateFilesSnapshot()
	}
}

// updateFilesSnapshot updates the atomic snapshot of files.
func (p *Project) updateFilesSnapshot() {
	snapshot := maps.Clone(p.files)
	p.filesSnapshot.Store(&snapshot)
}
