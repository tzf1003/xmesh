package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// repositoryRoot returns the module root. Tests in this package run with the
// package directory (cmd/xmesh) as the working directory.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal("module root not found:", err)
	}
	return root
}

// sourceFiles lists every Go source file below root, skipping VCS metadata.
func sourceFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// Both clients and the hosted server share a single Go module.
// conformance: CON-ARCH-02
func Test_CONARCH02_ClientAndServer(t *testing.T) {
	root := repositoryRoot(t)

	var modules []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if !d.IsDir() && d.Name() == "go.mod" {
			rel, _ := filepath.Rel(root, path)
			modules = append(modules, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(modules) != 1 || modules[0] != "go.mod" {
		t.Fatalf("the repository must contain exactly the root go.mod, found %v", modules)
	}

	mainDirs := map[string]bool{}
	cgo := []string{}
	fset := token.NewFileSet()
	for _, path := range sourceFiles(t, root) {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(path, err)
		}
		rel, _ := filepath.Rel(root, path)
		if file.Name.Name == "main" {
			mainDirs[filepath.ToSlash(filepath.Dir(rel))] = true
		}
		for _, spec := range file.Imports {
			if imported, _ := strconv.Unquote(spec.Path.Value); imported == "C" {
				cgo = append(cgo, filepath.ToSlash(rel))
			}
		}
	}
	dirs := []string{}
	for dir := range mainDirs {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	if len(dirs) != 3 || dirs[0] != "cmd/xmesh" || dirs[1] != "cmd/xmesh-saas" || dirs[2] != "cmd/xmesh-server" {
		t.Fatalf("expected both clients and server package main directories, found %v", dirs)
	}
	entries, err := os.ReadDir(filepath.Join(root, "cmd"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || entries[0].Name() != "xmesh" || entries[1].Name() != "xmesh-saas" || entries[2].Name() != "xmesh-server" {
		names := []string{}
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("cmd/ must contain both clients and the hosted server, found %v", names)
	}
	if len(cgo) != 0 {
		t.Fatalf("non-test sources must not import \"C\" (cgo breaks single-source cross-compilation): %v", cgo)
	}
}

// Verify the full dependency graph, including transitive platform imports.
// conformance: CON-ARCH-02
func Test_CONARCH02_HostedServerDependencies(t *testing.T) {
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "list", "-deps", "./cmd/xmesh-server")
	cmd.Dir = repositoryRoot(t)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("list server dependencies: %v\n%s", err, output)
	}
	for dep := range strings.FieldsSeq(string(output)) {
		name, local := strings.CutPrefix(dep, "github.com/tzf1003/xmesh/internal/")
		if !local {
			continue
		}
		root, _, _ := strings.Cut(name, "/")
		switch root {
		case "app", "exec", "winbox", "winjob", "pty", "computer", "sandbox", "role", "fs", "backend", "desktopbroker", "delegate":
			t.Errorf("hosted build imports a client execution package: %s", dep)
		}
	}
}

// The release workflow builds the same package for six targets with cgo
// disabled. The build is slow, so it runs only when XMESH_TEST_CROSSBUILD=1.
// conformance: CON-ARCH-02
func Test_CONARCH02_CrossCompile(t *testing.T) {
	if os.Getenv("XMESH_TEST_CROSSBUILD") != "1" {
		t.Skip("set XMESH_TEST_CROSSBUILD=1 to cross-compile ./cmd/xmesh for the six release targets")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		goTool = filepath.Join(runtime.GOROOT(), "bin", "go")
		if _, err = os.Stat(goTool); err != nil {
			t.Fatal("go tool not found")
		}
	}
	root := repositoryRoot(t)
	targets := []struct{ goos, goarch string }{
		{"linux", "amd64"}, {"linux", "arm64"},
		{"darwin", "amd64"}, {"darwin", "arm64"},
		{"windows", "amd64"}, {"windows", "arm64"},
	}
	for _, target := range targets {
		t.Run(target.goos+"_"+target.goarch, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "xmesh")
			if target.goos == "windows" {
				out += ".exe"
			}
			cmd := exec.Command(goTool, "build", "-trimpath", "-o", out, "./cmd/xmesh")
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "GOOS="+target.goos, "GOARCH="+target.goarch, "CGO_ENABLED=0")
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("go build for %s/%s failed: %v\n%s", target.goos, target.goarch, err, output)
			}
			saas := exec.Command(goTool, "build", "-trimpath", "-o", out+"-saas", "./cmd/xmesh-saas")
			saas.Dir, saas.Env = root, cmd.Env
			if output, err := saas.CombinedOutput(); err != nil {
				t.Fatalf("build SaaS Agent for %s/%s: %v\n%s", target.goos, target.goarch, err, output)
			}
			if target.goos == "linux" {
				server := exec.Command(goTool, "build", "-trimpath", "-o", out+"-server", "./cmd/xmesh-server")
				server.Dir, server.Env = root, cmd.Env
				if output, err := server.CombinedOutput(); err != nil {
					t.Fatalf("build server for %s: %v\n%s", target.goarch, err, output)
				}
			}
			if _, err := os.Stat(out); err != nil {
				t.Fatal("binary not produced:", err)
			}
		})
	}
}

// conformance: CON-ARCH-02
func Test_CONARCH02_SaaSAgentDependencies(t *testing.T) {
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "list", "-deps", "./cmd/xmesh-saas")
	cmd.Dir = repositoryRoot(t)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("list SaaS dependencies: %v\n%s", err, output)
	}
	agent := false
	for dep := range strings.FieldsSeq(string(output)) {
		name, ok := strings.CutPrefix(dep, "github.com/tzf1003/xmesh/internal/")
		if !ok {
			continue
		}
		switch name {
		case "role/agent":
			agent = true
		case "app", "mesh", "mdns", "connectivity", "role/gateway", "role/ingress", "hosted", "hostaccount", "hostbilling", "hostportal":
			t.Errorf("SaaS client must only run the Agent role, found %s", name)
		}
	}
	if !agent {
		t.Error("missing device Agent")
	}
}
