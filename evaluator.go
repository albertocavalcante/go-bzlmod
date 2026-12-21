package gobzlmod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	ast "github.com/albertocavalcante/go-bzlmod-ast"
	"github.com/albertocavalcante/go-bzlmod-ast/buildutil"
	"github.com/albertocavalcante/go-bzlmod-ast/third_party/buildtools/build"
)

// ModuleEvaluator is an optional fallback for computations the static parser
// cannot resolve. It receives the original module file and its role, and emits
// one literal selecting directive at a time, in execution order. Source
// positions count from one. readInclude is nil for sources without a filesystem
// (including registries). For filesystem sources it accepts only valid
// workspace-local include labels.
//
// Implementations must be safe to call concurrently, honor context cancellation,
// enforce their own execution budgets, and call readInclude and emit
// synchronously within each invocation. They must validate the entire file
// before returning success, including directives that do not affect selection.
type ModuleEvaluator func(
	ctx context.Context,
	filename string,
	content []byte,
	bazelVersion string,
	registryModule, ignoreDev bool,
	readInclude func(label string) (filename string, content []byte, err error),
	emit func(filename string, line, column int, literalDirective string) error,
) error

// WithModuleEvaluator sets an opt-in computation fallback. The static parser
// always runs first. No fallback occurs for syntax or normal validation errors.
func WithModuleEvaluator(evaluator ModuleEvaluator) Option {
	return func(o *ResolutionOptions) error {
		o.ModuleEvaluator = evaluator
		return nil
	}
}

// SourcePosition identifies an original module declaration. Computed dependency
// positions refer to the call site, and may identify several dependencies when a
// single expression generated them.
type SourcePosition struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// ParseRootModuleContentWithEvaluator is ParseRootModuleContent with an
// optional evaluator. The content source cannot read included files.
func ParseRootModuleContentWithEvaluator(ctx context.Context, content, bazelVersion string, evaluator ModuleEvaluator) (*ModuleInfo, error) {
	return parseEvaluatedContent(ctx, "MODULE.bazel", []byte(content), "", false, false, false, bazelVersion, evaluator)
}

// ParseModuleFileWithEvaluator is ParseModuleFile with an optional evaluator.
// Includes are confined to the module directory.
func ParseModuleFileWithEvaluator(ctx context.Context, filename, bazelVersion string, evaluator ModuleEvaluator) (*ModuleInfo, error) {
	return parseEvaluatedFile(ctx, filename, false, true, false, bazelVersion, evaluator)
}

func parseEvaluatedContent(ctx context.Context, filename string, data []byte, registryVersion string, requireModule, ignoreDev, registryRoot bool, bazelVersion string, evaluator ModuleEvaluator) (*ModuleInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sourceOverrides := sourceOverridesForRole(registryVersion != "" && !registryRoot, bazelVersion)
	info, err := parseModuleContentWithRegistryRole(filename, data, requireModule, registryVersion, registryRoot && evaluator != nil, sourceOverrides)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if !shouldEvaluate(evaluator, err) {
		return info, err
	}
	return evaluateModule(ctx, filename, data, registryVersion, requireModule, ignoreDev, sourceOverrides, bazelVersion, evaluator, nil)
}

func shouldEvaluate(evaluator ModuleEvaluator, err error) bool {
	var unsupported *UnsupportedInputError
	return evaluator != nil && errors.As(err, &unsupported)
}

func parseEvaluatedFile(ctx context.Context, filename string, ignoreDev, requireModule, inactiveSourceOverrides bool, bazelVersion string, evaluator ModuleEvaluator) (*ModuleInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := readModuleFile(filename)
	if err != nil {
		return nil, err
	}
	sourceOverrides := sourceOverridesForRole(inactiveSourceOverrides, bazelVersion)
	info, err := parseModuleFileContent(filename, data, ignoreDev, requireModule, sourceOverrides)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if !shouldEvaluate(evaluator, err) {
		return info, err
	}
	root, err := os.OpenRoot(filepath.Dir(filename))
	if err != nil {
		return nil, fmt.Errorf("open module directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	reader := &evaluationIncludeReader{fsys: root.FS(), ctx: ctx}
	return evaluateModule(ctx, filename, data, "", requireModule, ignoreDev, sourceOverrides, bazelVersion, evaluator, reader.read)
}

type evaluationIncludeReader struct {
	fsys  fs.FS
	ctx   context.Context
	files int
	bytes int64
}

func (r *evaluationIncludeReader) read(label string) (filename string, content []byte, err error) {
	if ctxErr := r.ctx.Err(); ctxErr != nil {
		return "", nil, ctxErr
	}
	path, err := ast.IncludePath(label)
	if err != nil {
		return "", nil, &ast.IncludeError{Kind: ast.ErrInvalidIncludeLabel, Label: label, Err: err}
	}
	if r.files >= ast.DefaultIncludeMaxFiles {
		return "", nil, &ast.IncludeError{Kind: ast.ErrIncludeLimit, Label: label, Detail: "included file count exceeded"}
	}
	limit := min(int64(ast.DefaultIncludeFileBytes), int64(ast.DefaultIncludeTotalBytes)-r.bytes)
	data, err := readBoundedModuleFile(r.fsys, path, limit)
	if err != nil {
		return "", nil, err
	}
	r.files++
	r.bytes += int64(len(data))
	return path, data, nil
}

type evaluatorOutput struct {
	ctx                 context.Context
	file                *build.File
	origins             map[build.Expr]string
	dependencies, nodep []*SourcePosition
	bytes               int
	rootFilename        string
	err                 error
}

func (o *evaluatorOutput) emit(filename string, line, column int, directive string) error {
	if o.err != nil {
		return o.err
	}
	if err := o.ctx.Err(); err != nil {
		o.err = err
		return err
	}
	o.err = o.appendDirective(filename, line, column, directive)
	return o.err
}

func (o *evaluatorOutput) appendDirective(filename string, line, column int, directive string) error {
	if filename == "" || line < 1 || column < 1 {
		return fmt.Errorf("evaluator emitted an invalid source position")
	}
	if len(directive) > maxStaticModuleBytes-o.bytes || len(o.file.Stmt) >= ast.DefaultIncludeStatements {
		return fmt.Errorf("evaluator output exceeds module limits")
	}
	o.bytes += len(directive)
	parsed, err := parseStaticSyntax(filename, []byte(directive))
	if err != nil {
		return err
	}
	if len(parsed.Stmt) != 1 {
		return fmt.Errorf("evaluator must emit exactly one literal directive per call")
	}
	call, ok := parsed.Stmt[0].(*build.CallExpr)
	if !ok {
		return fmt.Errorf("evaluator emitted a non-call statement")
	}
	switch buildutil.FuncName(call) {
	case directiveModule:
		if filename != o.rootFilename {
			return fmt.Errorf("evaluator emitted module() from an included file")
		}
		if err := validateModuleCallKeywords(call); err != nil {
			return err
		}
	case directiveBazelDep:
		position := &SourcePosition{File: filename, Line: line, Column: column}
		if buildutil.IsNone(call, attributeRepoName) {
			o.nodep = append(o.nodep, position)
		} else {
			o.dependencies = append(o.dependencies, position)
		}
	case directiveSingleVersion, directiveMultipleVersion, directiveLocalPath, directiveGit, directiveArchive:
	default:
		return fmt.Errorf("evaluator emitted unsupported directive %q", buildutil.FuncName(call))
	}
	o.file.Stmt = append(o.file.Stmt, call)
	o.origins[call] = filename
	return nil
}

func evaluateModule(ctx context.Context, filename string, data []byte, registryVersion string, requireModule, ignoreDev bool, sourceOverrides sourceOverridePolicy, bazelVersion string, evaluator ModuleEvaluator, readInclude func(string) (string, []byte, error)) (*ModuleInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	output := evaluatorOutput{
		ctx:          ctx,
		file:         &build.File{Path: filename, Type: build.TypeModule},
		origins:      make(map[build.Expr]string),
		rootFilename: filename,
	}
	if err := evaluator(ctx, filename, bytes.Clone(data), bazelVersion, registryVersion != "", ignoreDev, readInclude, output.emit); err != nil {
		return nil, fmt.Errorf("evaluate %s: %w", filename, err)
	}
	if output.err != nil {
		return nil, fmt.Errorf("evaluate %s: %w", filename, output.err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := extractModuleInfo(output.file, registryVersion, requireModule, sourceOverrides, output.origins)
	if err != nil {
		return nil, fmt.Errorf("validate evaluator output: %w", err)
	}
	if len(info.Dependencies) != len(output.dependencies) || len(info.NodepDependencies) != len(output.nodep) {
		return nil, fmt.Errorf("evaluator output dependency positions do not match parsed declarations")
	}
	info.Evaluated = true
	for i := range info.Dependencies {
		info.Dependencies[i].Computed = true
		info.Dependencies[i].Position = output.dependencies[i]
	}
	for i := range info.NodepDependencies {
		info.NodepDependencies[i].Computed = true
		info.NodepDependencies[i].Position = output.nodep[i]
	}
	return info, nil
}

// readBoundedModuleFile applies the same regular-file and byte checks to
// static and evaluated includes and local registry module contents.
func readBoundedModuleFile(fsys fs.FS, path string, limit int64) ([]byte, error) {
	stat, err := fs.Stat(fsys, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &ast.IncludeError{Kind: ast.ErrIncludeNotFound, Err: err}
	}
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, &ast.IncludeError{Kind: ast.ErrIncludeUnreadable, Detail: "not a regular file"}
	}
	f, err := fsys.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, &ast.IncludeError{Kind: ast.ErrIncludeLimit, Detail: "file or total byte limit exceeded"}
	}
	return data, nil
}

// Registry configuration is set before any lookup and stays immutable
// throughout discovery. External caches contain raw bytes, not parsed output.
type registryEvaluation struct {
	evaluator    ModuleEvaluator
	bazelVersion string
	rootName     string
	rootVersion  string
	includeDev   bool
}

func configureRegistryEvaluator(reg Registry, cfg registryEvaluation) {
	switch r := reg.(type) {
	case *registryClient:
		r.evaluation = cfg
	case *localRegistry:
		r.evaluation = cfg
	case *registryChain:
		for _, client := range r.clients {
			configureRegistryEvaluator(client, cfg)
		}
	}
}

func registryEvaluationFor(opts ResolutionOptions) registryEvaluation {
	return registryEvaluation{evaluator: opts.ModuleEvaluator, bazelVersion: opts.BazelVersion, includeDev: opts.IncludeDevDeps}
}

func (cfg registryEvaluation) parse(ctx context.Context, name, version string, data []byte) (*ModuleInfo, error) {
	registryRoot := name == cfg.rootName && version == cfg.rootVersion
	ignoreDev := !registryRoot || !cfg.includeDev
	info, err := parseEvaluatedContent(ctx, "MODULE.bazel", data, version, true, ignoreDev, registryRoot, cfg.bazelVersion, cfg.evaluator)
	if err != nil {
		return nil, err
	}
	if info.Name != name {
		return nil, fmt.Errorf("module name %q does not match requested module %q", info.Name, name)
	}
	return info, nil
}
