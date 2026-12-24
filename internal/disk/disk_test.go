//go:build unix

package disk

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func tree(t *testing.T, files ...string) (*Disk, string) {
	t.Helper()
	root := t.TempDir()
	for _, name := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(path, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := New(root)
	d.Limit, d.Retries = 2*time.Second, []time.Duration{time.Millisecond}
	return d, root
}

func walked(t *testing.T, d *Disk, path string) (files, broken []string, err error) {
	t.Helper()
	err = d.Walk(t.Context(), path, func(name string) bool { return name == "skipped" }, func(l Listing) error {
		if l.Err != nil {
			broken = append(broken, l.Path)
		}
		for _, f := range l.Files {
			files = append(files, l.Path+"/"+f.Name)
		}
		return nil
	})
	slices.Sort(files)
	return files, broken, err
}

func TestWalkFindsRegularFilesOnly(t *testing.T) {
	d, root := tree(t, "movies/a/1.mkv", "movies/a/2.mkv", "movies/b/3.mkv", "movies/skipped/4.mkv", "movies/.hidden/5.mkv", "movies/empty/", "private/6.mkv")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "7.mkv"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"movies/out": outside, "movies/file.mkv": filepath.Join(outside, "7.mkv"), "movies/inside": "../private"} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(root, "movies/pipe.mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, broken, err := walked(t, d, "movies")
	if err != nil || len(broken) > 0 || !slices.Equal(files, []string{"movies/a/1.mkv", "movies/a/2.mkv", "movies/b/3.mkv"}) {
		t.Fatalf("%v, %v, %v", files, broken, err)
	}
	for path, want := range map[string]error{"movies/out": ErrLink, "movies/inside": ErrLink, "movies/missing": ErrMissing, "../x": ErrPath, ".": ErrPath, "/etc": ErrPath, "movies/../private": ErrPath,
		"movies/a/1.mkv": ErrMissing, "": ErrPath, "movies/": ErrPath} {
		if err := d.Check(t.Context(), path); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", path, err, want)
		}
	}
	for path, want := range map[string]error{"movies/file.mkv": ErrLink, "movies/out/7.mkv": ErrLink, "movies/pipe.mkv": ErrMissing, "movies/a": ErrMissing, "movies/a/9.mkv": ErrMissing} {
		if f, _, err := d.Open(t.Context(), path); !errors.Is(err, want) {
			t.Errorf("open %q: %v, %v, want %v", path, f, err, want)
		}
	}
	f, info, err := d.Open(t.Context(), "movies/a/1.mkv")
	if err != nil || info.Size() != int64(len("movies/a/1.mkv")) {
		t.Fatalf("%v, %v", info, err)
	}
	if _, err := f.WriteString("x"); err == nil {
		t.Error("the file is open for writing")
	}
	Close(f)
	names, more, err := d.Folders(t.Context(), "movies", 2)
	if err != nil || !more || !slices.Equal(names, []string{"a", "b"}) {
		t.Errorf("%v, %v, %v", names, more, err)
	}
}

func TestMissingRootIsNoMissingFolder(t *testing.T) {
	d := New(filepath.Join(t.TempDir(), "data"))
	d.Retries = nil
	if err := d.Mounted(t.Context()); !errors.Is(err, ErrRoot) {
		t.Errorf("%v", err)
	}
	if err := d.Check(t.Context(), "movies"); !errors.Is(err, ErrRoot) {
		t.Errorf("%v", err)
	}
}

func TestABadConnectionIsReportedAndNotMistakenForAnEmptyFolder(t *testing.T) {
	d, _ := tree(t, "movies/a/1.mkv", "movies/b/2.mkv", "movies/c/3.mkv")
	broken := func(op, path string) error {
		if op == "list" && path == "movies/b" {
			return syscall.EIO
		}
		return nil
	}
	d.Fault = broken
	files, failed, err := walked(t, d, "movies")
	if err != nil || !slices.Equal(files, []string{"movies/a/1.mkv", "movies/c/3.mkv"}) || !slices.Equal(failed, []string{"movies/b"}) {
		t.Fatalf("%v, %v, %v", files, failed, err)
	}
	// A failure that passes is tried again.
	tried := map[string]bool{}
	d.Fault = func(op, path string) error {
		if op != "open" && !tried[op+path] {
			tried[op+path] = true
			return syscall.EHOSTDOWN
		}
		return nil
	}
	if files, failed, err := walked(t, d, "movies"); err != nil || len(files) != 3 || len(failed) != 0 {
		t.Fatalf("%v, %v, %v", files, failed, err)
	}
	// Permission does not appear by asking again.
	tries := 0
	d.Fault = func(op, _ string) error {
		if op == "enter" {
			tries++
			return fs.ErrPermission
		}
		return nil
	}
	if err := d.Check(t.Context(), "movies"); !errors.Is(err, ErrDenied) || tries != 1 {
		t.Fatalf("%v after %d tries", err, tries)
	}
}

func TestADeadDriveBlocksNobody(t *testing.T) {
	d, _ := tree(t, "movies/a/1.mkv")
	release := make(chan struct{})
	defer close(release)
	d.Limit, d.Retries = 50*time.Millisecond, nil
	d.Fault = func(string, string) error { <-release; return nil }
	started := time.Now()
	for range slots + 4 { // more than there are slots
		if err := d.Mounted(t.Context()); !errors.Is(err, ErrTimeout) {
			t.Fatalf("%v", err)
		}
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("%v", took)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := d.Mounted(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

// Whoever stops waiting closes the directory while it is still being read.
func TestStoppingInTheMiddleOfADirectory(t *testing.T) {
	root := t.TempDir()
	for i := range 400 {
		if err := os.WriteFile(filepath.Join(root, strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := New(root)
	d.Retries = nil
	for i := range 3000 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Duration(i%40)*10*time.Microsecond)
		_, _ = d.List(ctx, ".")
		cancel()
	}
}

func TestErrorsNameNoFiles(t *testing.T) {
	d, root := tree(t, "movies/Secret title/1.mkv")
	if os.Geteuid() == 0 {
		t.Skip("root may read everything")
	}
	if err := os.Chmod(filepath.Join(root, "movies/Secret title"), 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(filepath.Join(root, "movies/Secret title"), 0o755) }()
	_, _, err := d.Open(t.Context(), "movies/Secret title/1.mkv")
	if !errors.Is(err, ErrDenied) || strings.Contains(err.Error(), "Secret") {
		t.Fatalf("%v", err)
	}
	if _, broken, err := walked(t, d, "movies"); err != nil || len(broken) != 1 {
		t.Fatalf("%v, %v", broken, err)
	}
}

// Media files must never change. This package is the only one that knows where
// they are, and none that works with them may even mention a function that writes.
func TestNothingThatHandlesMediaCanWrite(t *testing.T) {
	writing := []string{"Create", "CreateTemp", "Mkdir", "MkdirAll", "MkdirTemp", "Remove", "RemoveAll", "Rename", "WriteFile", "OpenFile", "OpenInRoot", "Chmod", "Chown", "Lchown", "Chtimes", "Symlink", "Link", "Truncate",
		"CopyFS", "O_WRONLY", "O_RDWR", "O_CREATE", "O_APPEND", "O_TRUNC", "Unlink", "Rmdir", "WriteString", "WriteAt"}
	media := []string{"disk", "inventory", "naming", "probe", "quality", "sorting"}
	checked := 0
	err := filepath.WalkDir("..", func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		owner := strings.Split(filepath.ToSlash(path), "/")[1]
		if slices.Contains(media, owner) {
			checked++
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if slices.Contains(media, owner) && slices.Contains(writing, call.Sel.Name) {
				t.Errorf("%s mentions %s", path, call.Sel.Name)
			}
			if x, ok := call.X.(*ast.Ident); ok && x.Name == "os" && owner != "disk" && (call.Sel.Name == "OpenRoot" || call.Sel.Name == "DirFS") {
				t.Errorf("%s opens directories without this package", path)
			}
			return true
		})
		return nil
	})
	if err != nil || checked < len(media)-1 {
		t.Fatalf("%d files checked, %v", checked, err)
	}
}
