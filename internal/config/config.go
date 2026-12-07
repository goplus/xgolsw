// Package config assembles project configuration for the WebAssembly application.
package config

import (
	"fmt"

	"github.com/goplus/mod/modfile"
	"github.com/goplus/mod/modload"
	"github.com/goplus/mod/xgomod"
	"github.com/goplus/xgolsw/internal"
	"github.com/goplus/xgolsw/internal/pkgdata"
	"github.com/goplus/xgolsw/xgo"
)

// GoxModPath is the relative path of the workspace's XGo module file.
const GoxModPath = "gox.mod"

// Options configures one language server.
type Options struct {
	// ClassFrameworkModules lists module paths whose registrations are loaded
	// from package data after the workspace declarations, in the given order.
	ClassFrameworkModules []string

	// PkgData supplies immutable archives for this instance.
	// Nil selects the embedded package data.
	PkgData *pkgdata.Data
}

// ModuleLoader loads project modules using the dependency frameworks selected at startup.
type ModuleLoader struct {
	dependencyProjects []*modfile.Project
	baseModule         *xgo.Module
}

// NewProject creates a project and prepares its package data and module loader.
func NewProject(files map[string]*xgo.File, options Options) (*xgo.Project, *pkgdata.Data, *ModuleLoader, error) {
	data := options.PkgData
	if data == nil {
		var err error
		data, err = pkgdata.NewWithEmbedded(nil)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("invalid embedded package data: %w", err)
		}
	}

	var dependencyProjects []*modfile.Project
	for _, modulePath := range options.ClassFrameworkModules {
		projects, err := loadDependencyProjects(data, modulePath)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("failed to load class framework module %q: %w", modulePath, err)
		}
		dependencyProjects = append(dependencyProjects, projects...)
	}
	baseModule, err := xgo.NewModule(modload.Module{Opt: &modfile.File{Projects: dependencyProjects}})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to load class framework configuration: %w", err)
	}
	loader := &ModuleLoader{
		dependencyProjects: dependencyProjects,
		baseModule:         baseModule,
	}

	project := xgo.NewProject(nil, files, xgo.FeatAll)
	project.PkgPath = "main"
	project.SetModule(baseModule)
	project.Importer = internal.NewImporter(data.OpenExport)
	return project, data, loader, nil
}

// Load registers the workspace declarations before the dependency frameworks.
// It returns the base module when the workspace file is absent.
func (l *ModuleLoader) Load(file *xgo.File) (*xgo.Module, error) {
	if file == nil {
		return l.baseModule, nil
	}
	goxMod, err := parseGoxMod(GoxModPath, file.Content)
	if err != nil {
		return nil, err
	}
	goxMod.Projects = append(goxMod.Projects, l.dependencyProjects...)
	return xgo.NewModule(modload.Module{Opt: goxMod})
}

// loadDependencyProjects loads a framework module's project declarations from package data.
func loadDependencyProjects(data *pkgdata.Data, modulePath string) ([]*modfile.Project, error) {
	name, contents, err := data.ReadGoxMod(modulePath)
	if err != nil {
		return nil, err
	}
	goxMod, err := parseGoxMod(name, contents)
	if err != nil {
		return nil, err
	}
	if len(goxMod.Projects) == 0 {
		return nil, xgomod.ErrNotClassFileMod
	}
	return goxMod.Projects, nil
}

// parseGoxMod reads standard XGo metadata and reports malformed autolambda declarations as errors.
func parseGoxMod(name string, contents []byte) (_ *modfile.File, err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%s: invalid module syntax", name)
		}
	}()
	return modfile.ParseLax(name, contents, nil)
}
