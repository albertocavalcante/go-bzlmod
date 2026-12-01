package gobzlmod

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	ast "github.com/albertocavalcante/go-bzlmod-ast"
	"github.com/albertocavalcante/go-bzlmod-ast/buildutil"
	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// parseModuleFile reads a MODULE.bazel from disk and follows its include()
// calls. ignoreDev skips dev_dependency includes, as the root module does
// with --ignore_dev_dependency and as a module with a non-registry override
// always does (Bazel 8.5+ lets such modules include files).
func parseModuleFile(filename string, ignoreDev bool) (*ModuleInfo, error) {
	data, err := os.ReadFile(filename) // #nosec G304 -- intentional file read by caller-provided path
	if err != nil {
		return nil, fmt.Errorf("read module file: %w", err)
	}
	f, err := build.ParseModule(filename, data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filename, err)
	}
	if hasInclude(f) {
		f, err = spliceIncludes(filename, data, ignoreDev)
		if err != nil {
			return nil, err
		}
	}
	return extractModuleInfo(f, "")
}

func hasInclude(f *build.File) bool {
	for _, stmt := range f.Stmt {
		if call, ok := stmt.(*build.CallExpr); ok && buildutil.FuncName(call) == directiveInclude {
			return true
		}
	}
	return false
}

// spliceIncludes returns the statements of the module file at filename with
// each include() call replaced by the statements of the file it names, as
// Bazel evaluates them (the include() global of ModuleFileGlobals, Bazel
// 9.3.3:
// https://github.com/bazelbuild/bazel/blob/9.3.3/src/main/java/com/google/devtools/build/lib/bazel/bzlmod/ModuleFileGlobals.java).
// go-bzlmod-ast's ExpandIncludes reads the files and enforces Bazel's
// rules: labels inside the module, no cycles, no module() in an included
// file, and size limits. Included files are read through os.Root, so a
// symlink cannot lead outside the module directory.
func spliceIncludes(filename string, data []byte, ignoreDev bool) (*build.File, error) {
	parsed, err := ast.ParseContent(filepath.Base(filename), data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filename, err)
	}
	dir, err := os.OpenRoot(filepath.Dir(filename))
	if err != nil {
		return nil, fmt.Errorf("open module directory: %w", err)
	}
	defer func() { _ = dir.Close() }()

	expanded, err := ast.ExpandIncludes(context.Background(), parsed, dir.FS(),
		ast.IncludeOptions{Role: ast.RootModule, IgnoreDevDependency: ignoreDev})
	if err != nil {
		return nil, err
	}
	if expanded.HasErrors() {
		return nil, expanded.Errors[0]
	}

	files := make(map[string]*build.File, len(expanded.Files))
	for _, mf := range expanded.Files {
		files[mf.Path] = mf.Raw()
	}
	var stmts []build.Expr
	var splice func(f *build.File) error
	splice = func(f *build.File) error {
		for _, stmt := range f.Stmt {
			call, ok := stmt.(*build.CallExpr)
			if !ok || buildutil.FuncName(call) != directiveInclude {
				stmts = append(stmts, stmt)
				continue
			}
			if ignoreDev && buildutil.Bool(call, attributeDevDependency) {
				continue
			}
			// ExpandIncludes accepted the call, so its first argument is the label.
			label, _ := call.List[0].(*build.StringExpr)
			path, _ := ast.IncludePath(label.Value)
			included, ok := files[path]
			if !ok {
				return fmt.Errorf("include in %s: %q was not expanded", filename, label.Value)
			}
			if err := splice(included); err != nil {
				return err
			}
		}
		return nil
	}
	if err := splice(expanded.Files[0].Raw()); err != nil {
		return nil, err
	}
	return &build.File{Path: filename, Type: build.TypeModule, Stmt: stmts}, nil
}
