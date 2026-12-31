// Command verify-gosim builds Gosim test binaries with the pinned translator
// and serves them to Tear through the Go host protocol.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/version"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sim "github.com/nhlmg93/verify/hosts/go/gosim"
)

const (
	gosimModule  = "github.com/chucklehead-dev/gosim"
	gosimVersion = sim.Version
	gosimCommand = gosimModule + "/cmd/gosim@" + gosimVersion
)

type commandFunc func(dir string, stdout, stderr io.Writer, args ...string) error

func execGo(env []string) commandFunc {
	return func(dir string, stdout, stderr io.Writer, args ...string) error {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if len(env) > 0 {
			cmd.Env = overrideEnv(os.Environ(), env...)
		}
		return cmd.Run()
	}
}

func overrideEnv(base []string, overrides ...string) []string {
	keys := make(map[string]bool, len(overrides))
	for _, entry := range overrides {
		key, _, _ := strings.Cut(entry, "=")
		keys[key] = true
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if !keys[key] {
			out = append(out, entry)
		}
	}
	return append(out, overrides...)
}

// Resolve and build the package in the same module Gosim will translate,
// even if the caller has an unrelated go.work higher in the directory tree.
var goCommand = execGo([]string{"GOWORK=off"})
var goModEditCommand = execGo([]string{"GOTOOLCHAIN=local", "GOWORK=off"})

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "verify-gosim:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		usage(stderr)
		return errors.New("missing command")
	}
	switch args[0] {
	case "help", "-h", "--help":
		usage(stdout)
		return nil
	case "build":
		return runBuild(args[1:], stdout, stderr)
	case "serve":
		return runServe(args[1:], stdout, stderr)
	case "list":
		return runList(args[1:], stdout, stderr)
	default:
		usage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `verify-gosim builds Gosim tests for Tear.

Usage:
  verify-gosim build -o <file> [<one local Go package, default .>]
  verify-gosim serve -bin <path> [-timeout <duration>]
  verify-gosim list -bin <path> [-timeout <duration>]

The caller must be a separate Go module requiring
github.com/chucklehead-dev/gosim `+gosimVersion+` with a Go directive in
the 1.27 family from 1.27.3 onward, without replacing Gosim. build runs the
pinned translator and never edits the caller's module files.

-timeout applies to test discovery and to every test run; 0 uses Gosim's
default of 8 seconds. Each simulation runs in a fresh process. A run may
contain at most 4096 scheduled choices and 65536 total scheduled options.

Examples:
  verify-gosim build -o ./app.test .
  verify-gosim list -bin ./app.test
  verify-gosim serve -bin ./app.test -timeout 30s
  tear test --host 'verify-gosim serve -bin ./app.test' --test TestRace --schedule random --runs 100
`)
}

func runBuild(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("build", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(stderr) }
	output := flags.String("o", "", "output test binary")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *output == "" {
		return errors.New("build: -o <file> is required")
	}
	rest := flags.Args()
	if len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		return fmt.Errorf("build: package %q must not start with '-'", rest[0])
	}
	if len(rest) > 1 {
		return fmt.Errorf("build: expected one local package, got %d", len(rest))
	}
	pkg := "."
	if len(rest) == 1 {
		if rest[0] == "" {
			return errors.New("build: package must not be empty")
		}
		pkg = rest[0]
	}
	return build(*output, pkg, stdout, stderr)
}

func build(output, pkgArg string, stdout, stderr io.Writer) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("build: %w", err)
	}
	modRoot, goModPath, mod, err := findModule(cwd)
	if err != nil {
		return fmt.Errorf("build: %w", err)
	}
	if mod.path == gosimModule {
		return fmt.Errorf("build: caller module must be separate from %s", gosimModule)
	}
	if err := checkGoVersion(mod.goVersion); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	if !mod.requiresGosim {
		return fmt.Errorf("build: go.mod does not require %s %s", gosimModule, gosimVersion)
	}
	if mod.gosimRequire != gosimVersion {
		return fmt.Errorf("build: go.mod requires %s %s, want %s", gosimModule, mod.gosimRequire, gosimVersion)
	}
	if mod.replacesGosim {
		return fmt.Errorf("build: go.mod replaces %s; remove the replace directive", gosimModule)
	}
	// Never roll back unrelated edits a user makes during a long translation.
	original, err := os.ReadFile(goModPath)
	if err != nil {
		return err
	}
	if err := checkSelectedGosim(modRoot); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	pkg, err := listLocalPackage(cwd, modRoot, goModPath, mod.path, pkgArg)
	if err != nil {
		return fmt.Errorf("build: %w", err)
	}
	metaPath := filepath.Join(modRoot, ".gosim", "metatest", "linux_"+runtime.GOARCH, translatedTestName(pkg.ImportPath))
	infoPath := strings.TrimSuffix(metaPath, ".test") + ".info"
	if err := checkOutputPath(output, modRoot, goModPath, pkg); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	if err := goCommand(modRoot, stdout, stderr, "run", gosimCommand, "build-tests", pkg.ImportPath); err != nil {
		return fmt.Errorf("build: translator failed: %w", err)
	}
	if current, err := os.ReadFile(goModPath); err != nil || !bytes.Equal(original, current) {
		return errors.New("build: go.mod changed during translation; rerun the build")
	}
	if err := checkBuiltBinary(metaPath, infoPath, pkg, goModPath); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	if err := atomicCopy(metaPath, output); err != nil {
		return fmt.Errorf("build: %w", err)
	}
	return nil
}

type moduleFile struct {
	path          string
	goVersion     string
	requiresGosim bool
	gosimRequire  string
	replacesGosim bool
}

func findModule(start string) (string, string, moduleFile, error) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", "", moduleFile{}, err
	}
	for {
		goModPath := filepath.Join(dir, "go.mod")
		if _, err := os.Stat(goModPath); err == nil {
			mod, err := readModuleFile(dir)
			if err != nil {
				return "", "", moduleFile{}, fmt.Errorf("%s: %w", goModPath, err)
			}
			return dir, goModPath, mod, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", "", moduleFile{}, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", moduleFile{}, errors.New("no go.mod found in current directory or its parents")
		}
		dir = parent
	}
}

func readModuleFile(modRoot string) (moduleFile, error) {
	out, errOut, err := runGoCaptureWith(goModEditCommand, modRoot, "mod", "edit", "-json")
	if err != nil {
		return moduleFile{}, fmt.Errorf("go mod edit -json: %w%s", err, stderrDetail(errOut))
	}
	mod, err := parseModuleFile(out)
	if err != nil {
		return moduleFile{}, err
	}
	return mod, nil
}

func parseModuleFile(data []byte) (moduleFile, error) {
	var raw struct {
		Module struct {
			Path string
		}
		Go      string
		Require []struct {
			Path    string
			Version string
		}
		Replace []struct {
			Old struct {
				Path    string
				Version string
			}
			New struct {
				Path    string
				Version string
			}
		}
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return moduleFile{}, fmt.Errorf("parse go mod edit -json: %w", err)
	}
	var mod moduleFile
	mod.path = raw.Module.Path
	mod.goVersion = raw.Go
	if mod.path == "" {
		return mod, errors.New("go.mod has no module directive")
	}
	for _, req := range raw.Require {
		if req.Path == gosimModule {
			mod.requiresGosim = true
			mod.gosimRequire = req.Version
		}
	}
	for _, rep := range raw.Replace {
		if rep.Old.Path == gosimModule {
			mod.replacesGosim = true
		}
	}
	return mod, nil
}

func checkGoVersion(v string) error {
	if v == "" {
		return errors.New("go.mod has no go directive; Gosim requires Go 1.27.3 or newer in the 1.27 family")
	}
	normalized := v
	if !strings.HasPrefix(normalized, "go") {
		normalized = "go" + normalized
	}
	if !version.IsValid(normalized) {
		return fmt.Errorf("go.mod has invalid go version %q", v)
	}
	if version.Lang(normalized) != "go1.27" {
		return fmt.Errorf("go.mod requires Go %s; Gosim supports Go 1.27.x from 1.27.3 onward", v)
	}
	if version.Compare(normalized, "go1.27.3") < 0 {
		return fmt.Errorf("go.mod requires Go %s; Gosim requires Go 1.27.3 or newer", v)
	}
	return nil
}

func checkSelectedGosim(modRoot string) error {
	out, errOut, err := runGoCapture(modRoot, "list", "-m", "-json", gosimModule)
	if err != nil {
		return fmt.Errorf("go list -m %s: %w%s", gosimModule, err, stderrDetail(errOut))
	}
	var selected struct {
		Path    string
		Version string
		Replace *struct {
			Path    string
			Version string
		}
		Error *struct{ Err string }
	}
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&selected); err != nil {
		return fmt.Errorf("parse go list -m: %w", err)
	}
	if selected.Error != nil {
		return fmt.Errorf("go list -m %s: %s", gosimModule, selected.Error.Err)
	}
	if selected.Path != gosimModule {
		return fmt.Errorf("go list -m returned module %q, want %s", selected.Path, gosimModule)
	}
	if selected.Replace != nil {
		return fmt.Errorf("%s is replaced by %s %s; remove the replace directive", gosimModule, selected.Replace.Path, selected.Replace.Version)
	}
	if selected.Version != gosimVersion {
		return fmt.Errorf("installed %s is %s, want %s", gosimModule, selected.Version, gosimVersion)
	}
	return nil
}

type goPackage struct {
	Dir        string
	ImportPath string
	Name       string
	Error      *struct{ Err string }
	Module     *struct {
		Path, Dir, GoMod string
		Main             bool
	}
	GoFiles        []string
	CgoFiles       []string
	TestGoFiles    []string
	XTestGoFiles   []string
	EmbedFiles     []string
	IgnoredGoFiles []string
}

func listLocalPackage(cwd, modRoot, goModPath, modPath, pkgArg string) (goPackage, error) {
	out, errOut, err := runGoCapture(cwd, "list", "-tags=sim", "-json", pkgArg)
	if err != nil {
		return goPackage{}, fmt.Errorf("go list -tags=sim %s: %w%s", pkgArg, err, stderrDetail(errOut))
	}
	decoder := json.NewDecoder(bytes.NewReader(out))
	var packages []goPackage
	for {
		var pkg goPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return goPackage{}, fmt.Errorf("parse go list -tags=sim: %w", err)
		}
		packages = append(packages, pkg)
	}
	if len(packages) == 0 {
		return goPackage{}, fmt.Errorf("go list -tags=sim %s matched no packages", pkgArg)
	}
	if len(packages) != 1 {
		return goPackage{}, fmt.Errorf("go list -tags=sim %s matched %d packages; pass one local Go package", pkgArg, len(packages))
	}
	pkg := packages[0]
	if pkg.Error != nil {
		return goPackage{}, fmt.Errorf("go list -tags=sim %s: %s", pkgArg, pkg.Error.Err)
	}
	if pkg.ImportPath == "" {
		return goPackage{}, fmt.Errorf("go list -tags=sim %s returned an incomplete package", pkgArg)
	}
	if pkg.Module == nil || !pkg.Module.Main {
		return goPackage{}, fmt.Errorf("package %s is not local to the caller module", pkg.ImportPath)
	}
	if pkg.Module.Path != modPath || (pkg.Module.GoMod != "" && !samePath(pkg.Module.GoMod, goModPath)) {
		return goPackage{}, fmt.Errorf("package %s belongs to module %s, not caller module %s", pkg.ImportPath, pkg.Module.Path, modPath)
	}
	if pkg.Dir == "" {
		pkg.Dir = modRoot
	}
	if !withinDir(modRoot, pkg.Dir) {
		return goPackage{}, fmt.Errorf("package %s directory %s is outside caller module %s", pkg.ImportPath, pkg.Dir, modRoot)
	}
	return pkg, nil
}

func runGoCapture(dir string, args ...string) ([]byte, []byte, error) {
	return runGoCaptureWith(goCommand, dir, args...)
}

func runGoCaptureWith(command commandFunc, dir string, args ...string) ([]byte, []byte, error) {
	var stdout, stderr bytes.Buffer
	err := command(dir, &stdout, &stderr, args...)
	return stdout.Bytes(), stderr.Bytes(), err
}

func stderrDetail(b []byte) string {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	return ": " + s
}

func translatedTestName(pkg string) string {
	parts := strings.Split(pkg, "/")
	for i, part := range parts {
		if part == "internal" || part == "vendor" {
			parts[i] = part + "_"
		}
	}
	name := "translated/" + strings.Join(parts, "/")
	return strings.ReplaceAll(name, "/", "-") + ".test"
}

func checkOutputPath(output, modRoot, goModPath string, pkg goPackage) error {
	if output == "" {
		return errors.New("output path is empty")
	}
	if strings.HasSuffix(output, "/") || strings.HasSuffix(output, string(filepath.Separator)) {
		return fmt.Errorf("output %s is a directory path", output)
	}
	abs, err := filepath.Abs(output)
	if err != nil {
		return err
	}
	var lstatInfo fs.FileInfo
	if info, err := os.Lstat(abs); err == nil {
		lstatInfo = info
		if info.IsDir() {
			return fmt.Errorf("output %s is a directory", output)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var destInfo fs.FileInfo
	if info, err := os.Stat(abs); err == nil {
		if info.IsDir() {
			return fmt.Errorf("output %s is a directory", output)
		}
		destInfo = info
	}
	if withinDir(filepath.Join(modRoot, ".gosim"), abs) {
		return fmt.Errorf("refusing to write output inside .gosim: %s", output)
	}
	base := filepath.Base(abs)
	if filepath.Ext(base) == ".go" || base == "go.mod" || base == "go.sum" || base == "go.work" || base == "go.work.sum" {
		return fmt.Errorf("refusing to overwrite source file %s", output)
	}
	protected := []string{goModPath, filepath.Join(modRoot, "go.sum")}
	for _, names := range [][]string{pkg.GoFiles, pkg.CgoFiles, pkg.TestGoFiles, pkg.XTestGoFiles, pkg.EmbedFiles, pkg.IgnoredGoFiles} {
		for _, name := range names {
			protected = append(protected, filepath.Join(pkg.Dir, name))
		}
	}
	for _, source := range protected {
		if samePath(abs, source) {
			return fmt.Errorf("refusing to overwrite source file %s", output)
		}
		if destInfo != nil {
			if info, err := os.Stat(source); err == nil && os.SameFile(destInfo, info) {
				return fmt.Errorf("refusing to overwrite source file %s", output)
			}
		}
	}
	if lstatInfo != nil {
		if lstatInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlink %s", output)
		}
		if !lstatInfo.Mode().IsRegular() {
			return fmt.Errorf("output %s is not a regular file", output)
		}
	}
	return nil
}

func samePath(a, b string) bool {
	return canonicalPath(a) == canonicalPath(b)
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

func withinDir(root, p string) bool {
	rel, err := filepath.Rel(canonicalPath(root), canonicalPath(p))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func checkBuiltBinary(metaPath, infoPath string, pkg goPackage, goModPath string) error {
	metaInfo, err := os.Stat(metaPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("translator did not produce %s", metaPath)
		}
		return err
	}
	if !metaInfo.Mode().IsRegular() {
		return fmt.Errorf("translator output %s is not a regular file", metaPath)
	}
	if _, err := os.Stat(infoPath); err == nil {
		return checkInfo(infoPath)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Without the upstream .info file, at least reject a binary older than its inputs.
	sources := []string{goModPath}
	for _, names := range [][]string{pkg.GoFiles, pkg.CgoFiles, pkg.TestGoFiles, pkg.XTestGoFiles, pkg.EmbedFiles} {
		for _, name := range names {
			sources = append(sources, filepath.Join(pkg.Dir, name))
		}
	}
	for _, source := range sources {
		info, err := os.Stat(source)
		if err == nil && metaInfo.ModTime().Before(info.ModTime()) {
			return fmt.Errorf("translator output %s is stale; older than %s", metaPath, source)
		}
	}
	return nil
}

func checkInfo(infoPath string) error {
	body, err := os.ReadFile(infoPath)
	if err != nil {
		return err
	}
	var deps map[string]time.Time
	if err := json.Unmarshal(body, &deps); err != nil {
		return fmt.Errorf("parse %s: %w", infoPath, err)
	}
	for dep, recorded := range deps {
		info, err := os.Stat(dep)
		if err != nil {
			return fmt.Errorf("stale translator output: dependency %s: %w", dep, err)
		}
		if !recorded.Equal(info.ModTime()) {
			return fmt.Errorf("stale translator output: %s changed since %s", dep, recorded)
		}
	}
	return nil
}

func atomicCopy(source, destination string) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", source)
	}
	dir := filepath.Dir(destination)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(destination)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, destination)
}
