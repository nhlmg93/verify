package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func chdir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func validGoMod(modPath string) string {
	return fmt.Sprintf("module %s\n\ngo 1.27.3\n\nrequire %s %s\n", modPath, gosimModule, gosimVersion)
}

func validModule(t *testing.T, modPath string) (string, string) {
	t.Helper()
	root := t.TempDir()
	goModPath := filepath.Join(root, "go.mod")
	writeFile(t, goModPath, validGoMod(modPath), 0o644)
	writeFile(t, filepath.Join(root, "main.go"), "package app\n", 0o644)
	return root, goModPath
}

type fakeGo struct {
	calls [][]string
	dirs  []string
}

func equalArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (f *fakeGo) saw(args ...string) bool {
	for _, call := range f.calls {
		if equalArgs(call, args) {
			return true
		}
	}
	return false
}

func installFakeGo(t *testing.T, handler func(dir string, args []string, stdout, stderr io.Writer) error) *fakeGo {
	t.Helper()
	fake := &fakeGo{}
	old := goCommand
	goCommand = func(dir string, stdout, stderr io.Writer, args ...string) error {
		fake.calls = append(fake.calls, append([]string(nil), args...))
		fake.dirs = append(fake.dirs, dir)
		return handler(dir, args, stdout, stderr)
	}
	t.Cleanup(func() { goCommand = old })
	return fake
}

func writeSelectedGosim(w io.Writer) error {
	return json.NewEncoder(w).Encode(map[string]any{
		"Path":    gosimModule,
		"Version": gosimVersion,
	})
}

func writeLocalPackage(w io.Writer, pkgDir, importPath, modPath, modRoot, goModPath string, files []string) error {
	return json.NewEncoder(w).Encode(map[string]any{
		"Dir":        pkgDir,
		"ImportPath": importPath,
		"Name":       "main",
		"Module": map[string]any{
			"Path":  modPath,
			"Dir":   modRoot,
			"GoMod": goModPath,
			"Main":  true,
		},
		"GoFiles": files,
	})
}

func TestTranslatedTestName(t *testing.T) {
	cases := map[string]string{
		"github.com/nhlmg93/verify/examples/go-gosim": "translated-github.com-nhlmg93-verify-examples-go-gosim.test",
		"example.com/app":                   "translated-example.com-app.test",
		"example.com/m/internal/vendor/pkg": "translated-example.com-m-internal_-vendor_-pkg.test",
	}
	for pkg, want := range cases {
		if got := translatedTestName(pkg); got != want {
			t.Errorf("translatedTestName(%q) = %q, want %q", pkg, got, want)
		}
	}
}

func TestUsageIncludesHostExample(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run([]string{"help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	text := stdout.String()
	for _, want := range []string{
		"verify-gosim build -o <file>",
		"verify-gosim serve -bin <path>",
		"verify-gosim list -bin <path>",
		"tear test --host 'verify-gosim serve -bin ./app.test' --test TestRace --schedule random --runs 100",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("usage missing %q:\n%s", want, text)
		}
	}
}

func TestBuildFlagValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing output", []string{"build"}, "-o"},
		{"too many packages", []string{"build", "-o", "out.test", ".", "./other"}, "one local package"},
		{"serve missing bin", []string{"serve"}, "-bin"},
		{"list missing bin", []string{"list"}, "-bin"},
		{"serve negative timeout", []string{"serve", "-bin", "x", "-timeout", "-1s"}, "negative"},
		{"leading dash package", []string{"build", "-o", "out.test", "--", "-race"}, "must not start"},
		{"serve unexpected argument", []string{"serve", "-bin", "x", "extra"}, "unexpected arguments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := run(tc.args, &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run(%q) error = %v, want containing %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestBuildRejectsModuleMismatch(t *testing.T) {
	cases := []struct {
		name  string
		mod   string
		want  string
		setup bool
	}{
		{
			name:  "no go.mod",
			want:  "no go.mod",
			setup: false,
		},
		{
			name:  "go too old",
			mod:   fmt.Sprintf("module example.com/app\n\ngo 1.27.2\n\nrequire %s %s\n", gosimModule, gosimVersion),
			want:  "1.27.3",
			setup: true,
		},
		{
			name:  "go directive without patch",
			mod:   fmt.Sprintf("module example.com/app\n\ngo 1.27\n\nrequire %s %s\n", gosimModule, gosimVersion),
			want:  "1.27.3",
			setup: true,
		},
		{
			name:  "go from older family",
			mod:   fmt.Sprintf("module example.com/app\n\ngo 1.26.9\n\nrequire %s %s\n", gosimModule, gosimVersion),
			want:  "1.27",
			setup: true,
		},
		{
			name:  "go from newer family",
			mod:   fmt.Sprintf("module example.com/app\n\ngo 1.28\n\nrequire %s %s\n", gosimModule, gosimVersion),
			want:  "1.27",
			setup: true,
		},
		{
			name:  "missing gosim",
			mod:   "module example.com/app\n\ngo 1.27.3\n",
			want:  "does not require",
			setup: true,
		},
		{
			name:  "wrong version",
			mod:   fmt.Sprintf("module example.com/app\n\ngo 1.27.3\n\nrequire %s v0.0.0-20260101000000-000000000000\n", gosimModule),
			want:  "want " + gosimVersion,
			setup: true,
		},
		{
			name:  "replace gosim",
			mod:   fmt.Sprintf("module example.com/app\n\ngo 1.27.3\n\nrequire %s %s\n\nreplace %s => ../gosim\n", gosimModule, gosimVersion, gosimModule),
			want:  "replace",
			setup: true,
		},
		{
			name:  "gosim module itself",
			mod:   fmt.Sprintf("module %s\n\ngo 1.27.3\n\nrequire %s %s\n", gosimModule, gosimModule, gosimVersion),
			want:  "separate",
			setup: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.setup {
				writeFile(t, filepath.Join(dir, "go.mod"), tc.mod, 0o644)
				writeFile(t, filepath.Join(dir, "main.go"), "package app\n", 0o644)
			}
			chdir(t, dir)
			var stdout, stderr bytes.Buffer
			err := build(filepath.Join(t.TempDir(), "app.test"), ".", &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("build error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestBuildRejectsSelectedGosimProblems(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
		want    string
	}{
		{
			name:    "selected wrong version",
			payload: map[string]any{"Path": gosimModule, "Version": "v9.9.9"},
			want:    "want " + gosimVersion,
		},
		{
			name: "selected replace",
			payload: map[string]any{
				"Path": gosimModule, "Version": gosimVersion,
				"Replace": map[string]any{"Path": "../gosim"},
			},
			want: "replace",
		},
		{
			name:    "wrong module path",
			payload: map[string]any{"Path": "example.com/not-gosim", "Version": gosimVersion},
			want:    "returned module",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := validModule(t, "example.com/m")
			installFakeGo(t, func(dir string, args []string, stdout, stderr io.Writer) error {
				if equalArgs(args, []string{"list", "-m", "-json", gosimModule}) {
					return json.NewEncoder(stdout).Encode(tc.payload)
				}
				return fmt.Errorf("unexpected go %v", args)
			})
			chdir(t, root)
			var stdout, stderr bytes.Buffer
			err := build(filepath.Join(t.TempDir(), "app.test"), ".", &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("build error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestBuildRejectsListProblems(t *testing.T) {
	cases := []struct {
		name    string
		handler func(io.Writer) error
		want    string
	}{
		{
			name: "non-local package",
			handler: func(w io.Writer) error {
				return json.NewEncoder(w).Encode(map[string]any{
					"Dir":        "/other",
					"ImportPath": "example.com/other/pkg",
					"Module":     map[string]any{"Path": "example.com/other", "Main": false},
				})
			},
			want: "not local",
		},
		{
			name: "multiple packages",
			handler: func(w io.Writer) error {
				for _, name := range []string{"a", "b"} {
					if err := json.NewEncoder(w).Encode(map[string]any{
						"Dir":        "/tmp/" + name,
						"ImportPath": "example.com/m/" + name,
						"Module":     map[string]any{"Path": "example.com/m", "Main": true},
					}); err != nil {
						return err
					}
				}
				return nil
			},
			want: "matched 2",
		},
		{
			name: "go list failure",
			handler: func(w io.Writer) error {
				return fmt.Errorf("broken package")
			},
			want: "broken package",
		},
		{
			name: "package error",
			handler: func(w io.Writer) error {
				return json.NewEncoder(w).Encode(map[string]any{
					"Error": map[string]any{"Err": "no Go files"},
				})
			},
			want: "no Go files",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, goModPath := validModule(t, "example.com/m")
			installFakeGo(t, func(dir string, args []string, stdout, stderr io.Writer) error {
				if equalArgs(args, []string{"list", "-m", "-json", gosimModule}) {
					return writeSelectedGosim(stdout)
				}
				if len(args) == 4 && args[0] == "list" && args[1] == "-tags=sim" && args[2] == "-json" {
					return tc.handler(stdout)
				}
				return fmt.Errorf("unexpected go %v", args)
			})
			chdir(t, root)
			var stdout, stderr bytes.Buffer
			err := build(filepath.Join(t.TempDir(), "app.test"), ".", &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("build error = %v, want containing %q (go.mod %s)", err, tc.want, goModPath)
			}
		})
	}
}

func TestBuildRejectsSourceOutput(t *testing.T) {
	root, goModPath := validModule(t, "example.com/m")
	asset := filepath.Join(root, "asset.txt")
	writeFile(t, asset, "keep", 0o644)
	installFakeGo(t, func(dir string, args []string, stdout, stderr io.Writer) error {
		if equalArgs(args, []string{"list", "-m", "-json", gosimModule}) {
			return writeSelectedGosim(stdout)
		}
		if len(args) == 4 && args[0] == "list" && args[1] == "-tags=sim" && args[2] == "-json" {
			return json.NewEncoder(stdout).Encode(map[string]any{
				"Dir":        root,
				"ImportPath": "example.com/m",
				"Module": map[string]any{
					"Path": "example.com/m", "Dir": root, "GoMod": goModPath, "Main": true,
				},
				"GoFiles":    []string{"main.go"},
				"EmbedFiles": []string{"asset.txt"},
			})
		}
		return fmt.Errorf("unexpected go %v", args)
	})
	chdir(t, root)
	for _, output := range []string{"main.go", "asset.txt"} {
		var stdout, stderr bytes.Buffer
		err := build(output, ".", &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), "source") {
			t.Fatalf("build -o %s error = %v, want source refusal", output, err)
		}
	}
	body, err := os.ReadFile(asset)
	if err != nil || string(body) != "keep" {
		t.Fatalf("asset changed: %q, %v", body, err)
	}
}

func TestBuildSuccessAndPathInference(t *testing.T) {
	root, goModPath := validModule(t, "example.com/m")
	origGoMod, err := os.ReadFile(goModPath)
	if err != nil {
		t.Fatal(err)
	}
	pkgDir := filepath.Join(root, "pkg", "sub")
	writeFile(t, filepath.Join(pkgDir, "sub.go"), "package sub\n", 0o644)
	importPath := "example.com/m/pkg/sub"
	metaPath := filepath.Join(root, ".gosim", "metatest", "linux_"+runtime.GOARCH, "translated-example.com-m-pkg-sub.test")
	output := filepath.Join(t.TempDir(), "nested", "app.test")
	writeFile(t, output, "old", 0o644)

	var translatorDir string
	fake := installFakeGo(t, func(dir string, args []string, stdout, stderr io.Writer) error {
		switch {
		case equalArgs(args, []string{"list", "-m", "-json", gosimModule}):
			return writeSelectedGosim(stdout)
		case len(args) == 4 && equalArgs(args[:3], []string{"list", "-tags=sim", "-json"}) && args[3] == "./pkg/sub":
			return writeLocalPackage(stdout, pkgDir, importPath, "example.com/m", root, goModPath, []string{"sub.go"})
		case equalArgs(args, []string{"run", gosimCommand, "build-tests", importPath}):
			translatorDir = dir
			writeFile(t, metaPath, "fresh-binary", 0o755)
			return nil
		default:
			return fmt.Errorf("unexpected go %v", args)
		}
	})
	chdir(t, root)
	var stdout, stderr bytes.Buffer
	if err := build(output, "./pkg/sub", &stdout, &stderr); err != nil {
		t.Fatalf("build failed: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	if translatorDir != root {
		t.Fatalf("translator dir = %q, want %q", translatorDir, root)
	}
	if fake.saw("run", gosimCommand, "build-tests", importPath) != true {
		t.Fatalf("translator invocation missing: %v", fake.calls)
	}
	got, err := os.ReadFile(output)
	if err != nil || string(got) != "fresh-binary" {
		t.Fatalf("output = %q, %v", got, err)
	}
	info, err := os.Stat(output)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("output mode %v is not executable", info.Mode().Perm())
	}
	afterGoMod, err := os.ReadFile(goModPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(origGoMod, afterGoMod) {
		t.Fatal("build modified go.mod")
	}
	entries, err := os.ReadDir(filepath.Dir(output))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "app.test" {
		t.Fatalf("output directory has leftover files: %v", entries)
	}
}

func TestBuildRejectsStaleOrMissingBinary(t *testing.T) {
	setup := func(t *testing.T, translator func(metaPath, infoPath string) error) (string, string, string, string) {
		t.Helper()
		root, goModPath := validModule(t, "example.com/m")
		metaPath := filepath.Join(root, ".gosim", "metatest", "linux_"+runtime.GOARCH, "translated-example.com-m.test")
		infoPath := strings.TrimSuffix(metaPath, ".test") + ".info"
		output := filepath.Join(t.TempDir(), "app.test")
		writeFile(t, output, "old", 0o644)
		installFakeGo(t, func(dir string, args []string, stdout, stderr io.Writer) error {
			switch {
			case equalArgs(args, []string{"list", "-m", "-json", gosimModule}):
				return writeSelectedGosim(stdout)
			case len(args) == 4 && args[0] == "list" && args[1] == "-tags=sim" && args[2] == "-json":
				return writeLocalPackage(stdout, root, "example.com/m", "example.com/m", root, goModPath, []string{"main.go"})
			case equalArgs(args, []string{"run", gosimCommand, "build-tests", "example.com/m"}):
				return translator(metaPath, infoPath)
			default:
				return fmt.Errorf("unexpected go %v", args)
			}
		})
		chdir(t, root)
		return root, metaPath, infoPath, output
	}
	cases := []struct {
		name       string
		translator func(metaPath, infoPath string) error
		prepare    func(t *testing.T, root, metaPath, infoPath string)
		want       string
	}{
		{
			name:       "translator fails",
			translator: func(string, string) error { return fmt.Errorf("translate boom") },
			want:       "translate boom",
		},
		{
			name:       "missing output",
			translator: func(string, string) error { return nil },
			want:       "did not produce",
		},
		{
			name:       "stale info",
			translator: func(string, string) error { return nil },
			prepare: func(t *testing.T, root, metaPath, infoPath string) {
				source := filepath.Join(root, "main.go")
				writeFile(t, metaPath, "stale", 0o755)
				body, _ := json.Marshal(map[string]time.Time{source: time.Unix(1, 0).UTC()})
				writeFile(t, infoPath, string(body), 0o644)
			},
			want: "stale",
		},
		{
			name:       "stale binary without info",
			translator: func(string, string) error { return nil },
			prepare: func(t *testing.T, root, metaPath, infoPath string) {
				writeFile(t, metaPath, "stale", 0o755)
				old := time.Unix(1, 0)
				if err := os.Chtimes(metaPath, old, old); err != nil {
					t.Fatal(err)
				}
			},
			want: "stale",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, metaPath, infoPath, output := setup(t, tc.translator)
			if tc.prepare != nil {
				tc.prepare(t, root, metaPath, infoPath)
			}
			var stdout, stderr bytes.Buffer
			err := build(output, ".", &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("build error = %v, want containing %q", err, tc.want)
			}
			body, readErr := os.ReadFile(output)
			if readErr != nil || string(body) != "old" {
				t.Fatalf("destination changed after failed build: %q, %v", body, readErr)
			}
		})
	}
}

func TestCheckGoVersionFamily(t *testing.T) {
	accept := []string{"1.27.3", "1.27.4", "1.27.5", "1.27.10"}
	for _, v := range accept {
		if err := checkGoVersion(v); err != nil {
			t.Errorf("checkGoVersion(%q) = %v, want nil", v, err)
		}
	}
	reject := []string{"", "1.26.9", "1.27", "1.27.2", "1.28", "1.28.0", "2.0", "banana", "1.27.3.4"}
	for _, v := range reject {
		if err := checkGoVersion(v); err == nil {
			t.Errorf("checkGoVersion(%q) = nil, want error", v)
		}
	}
}

func TestParseModuleFile(t *testing.T) {
	body := []byte(`{
		"Module": {"Path": "example.com/app"},
		"Go": "1.27.5",
		"Require": [
			{"Path": "example.com/other", "Version": "v1.0.0"},
			{"Path": "` + gosimModule + `", "Version": "` + gosimVersion + `"}
		],
		"Replace": [
			{"Old": {"Path": "` + gosimModule + `", "Version": "` + gosimVersion + `"}, "New": {"Path": "../gosim"}}
		]
	}`)
	mod, err := parseModuleFile(body)
	if err != nil {
		t.Fatal(err)
	}
	if mod.path != "example.com/app" || mod.goVersion != "1.27.5" {
		t.Fatalf("unexpected module fields: %+v", mod)
	}
	if !mod.requiresGosim || mod.gosimRequire != gosimVersion || !mod.replacesGosim {
		t.Fatalf("unexpected requirement/replace flags: %+v", mod)
	}
	if _, err := parseModuleFile([]byte(`{"Go":"1.27.3"}`)); err == nil {
		t.Fatal("missing module directive was accepted")
	}
}

func TestModuleInspectionUsesLocalToolchain(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), validGoMod("example.com/m"), 0o644)
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "go.log")
	script := `#!/bin/sh
printf '%s %s\n' "$GOTOOLCHAIN" "$*" > "$VERIFY_GOSIM_LOG"
printf '{"Module":{"Path":"example.com/m"},"Go":"1.27.5","Require":[{"Path":"` + gosimModule + `","Version":"` + gosimVersion + `"}]}\n'
`
	writeFile(t, filepath.Join(binDir, "go"), script, 0o755)
	t.Setenv("VERIFY_GOSIM_LOG", logPath)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mod, err := readModuleFile(root)
	if err != nil {
		t.Fatal(err)
	}
	if mod.path != "example.com/m" || mod.goVersion != "1.27.5" || !mod.requiresGosim {
		t.Fatalf("unexpected module: %+v", mod)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(logged)); got != "local mod edit -json" {
		t.Fatalf("go invocation = %q, want local mod edit -json", got)
	}
}

func TestTimeoutDefaultsToZero(t *testing.T) {
	for _, name := range []string{"serve", "list"} {
		bin, timeout, err := parseBinTimeout(name, []string{"-bin", "x"}, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		if bin != "x" || timeout != 0 {
			t.Fatalf("%s defaults = (%q, %v), want (x, 0)", name, bin, timeout)
		}
	}
	_, timeout, err := parseBinTimeout("serve", []string{"-bin", "x", "-timeout", "5s"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if timeout != 5*time.Second {
		t.Fatalf("timeout = %v, want 5s", timeout)
	}
}

func TestListTimeoutAppliesToDiscovery(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "slow.test")
	writeFile(t, bin, "#!/bin/sh\nexec sleep 5\n", 0o755)
	var stdout, stderr bytes.Buffer
	start := time.Now()
	err := runList([]string{"-bin", bin, "-timeout", "100ms"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("runList error = %v, want timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("discovery timeout took %v", elapsed)
	}
}

func TestBuildRejectsBadOutputs(t *testing.T) {
	root, goModPath := validModule(t, "example.com/m")
	writeFile(t, filepath.Join(root, "asset.txt"), "keep", 0o644)
	if err := os.Mkdir(filepath.Join(root, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "other.txt"), "other", 0o644)
	link := filepath.Join(root, "link.test")
	if err := os.Symlink(filepath.Join(root, "other.txt"), link); err != nil {
		t.Fatal(err)
	}
	installFakeGo(t, func(dir string, args []string, stdout, stderr io.Writer) error {
		if equalArgs(args, []string{"list", "-m", "-json", gosimModule}) {
			return writeSelectedGosim(stdout)
		}
		if len(args) == 4 && args[0] == "list" && args[1] == "-tags=sim" && args[2] == "-json" {
			return json.NewEncoder(stdout).Encode(map[string]any{
				"Dir":        root,
				"ImportPath": "example.com/m",
				"Module": map[string]any{
					"Path": "example.com/m", "Dir": root, "GoMod": goModPath, "Main": true,
				},
				"GoFiles":    []string{"main.go"},
				"EmbedFiles": []string{"asset.txt"},
			})
		}
		return fmt.Errorf("unexpected go %v", args)
	})
	chdir(t, root)
	cases := []struct {
		output string
		want   string
	}{
		{filepath.Join(root, "adir"), "directory"},
		{filepath.Join(root, "newdir") + string(filepath.Separator), "directory path"},
		{filepath.Join(root, ".gosim", "x.test"), ".gosim"},
		{filepath.Join(root, "main.go"), "source"},
		{filepath.Join(root, "go.mod"), "source"},
		{filepath.Join(root, "go.sum"), "source"},
		{filepath.Join(root, "go.work"), "source"},
		{link, "symlink"},
	}
	for _, tc := range cases {
		var stdout, stderr bytes.Buffer
		err := build(tc.output, ".", &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("build -o %s error = %v, want containing %q", tc.output, err, tc.want)
		}
	}
}

func TestBuildPreservesConcurrentModuleEdits(t *testing.T) {
	root, goModPath := validModule(t, "example.com/m")
	goSumPath := filepath.Join(root, "go.sum")
	writeFile(t, goSumPath, "sum-before\n", 0o644)
	metaPath := filepath.Join(root, ".gosim", "metatest", "linux_"+runtime.GOARCH, "translated-example.com-m.test")
	output := filepath.Join(t.TempDir(), "app.test")
	installFakeGo(t, func(dir string, args []string, stdout, stderr io.Writer) error {
		switch {
		case equalArgs(args, []string{"list", "-m", "-json", gosimModule}):
			return writeSelectedGosim(stdout)
		case len(args) == 4 && args[0] == "list" && args[1] == "-tags=sim" && args[2] == "-json":
			return writeLocalPackage(stdout, root, "example.com/m", "example.com/m", root, goModPath, []string{"main.go"})
		case equalArgs(args, []string{"run", gosimCommand, "build-tests", "example.com/m"}):
			writeFile(t, goModPath, "module mutated\n", 0o644)
			writeFile(t, goSumPath, "mutated\n", 0o644)
			writeFile(t, metaPath, "binary", 0o755)
			return nil
		default:
			return fmt.Errorf("unexpected go %v", args)
		}
	})
	chdir(t, root)
	var stdout, stderr bytes.Buffer
	err := build(output, ".", &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "go.mod changed") {
		t.Fatalf("build failed to detect module change: %v", err)
	}
	for path, want := range map[string]string{goModPath: "module mutated\n", goSumPath: "mutated\n"} {
		if got, e := os.ReadFile(path); e != nil || string(got) != want {
			t.Fatalf("lost concurrent edit: %s: %q, %v", path, got, e)
		}
	}
}
