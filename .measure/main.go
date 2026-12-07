// Temporary CI measuring tool. Never merged.
package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

func cpu() (float64, float64) {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &u)
	return float64(u.Utime.Nano()) / 1e9, float64(u.Stime.Nano()) / 1e9
}

// batch runs n jobs on p workers and reports wall time and child CPU time.
func batch(label string, n, p int, job func(i int)) {
	u0, s0 := cpu()
	start := time.Now()
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < p; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				job(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
	wall := time.Since(start).Seconds()
	u1, s1 := cpu()
	fmt.Printf("RESULT | %-40s | n=%-5d p=%-3d | wall %7.2fs | %8.2f ms/op | %7.0f ops/s | child user %6.2fs sys %6.2fs\n",
		label, n, p, wall, wall*1000/float64(n), float64(n)/wall, u1-u0, s1-s0)
}

func must(dir string, name string, args ...string) string {
	c := exec.Command(name, args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		fmt.Printf("ERROR %s %v: %v\n%s\n", name, args, err, out)
		os.Exit(1)
	}
	return strings.TrimSpace(string(out))
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	mode := "all"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	n := runtime.NumCPU()
	root, err := os.MkdirTemp("", "measure")
	check(err)
	defer os.RemoveAll(root)
	git, err := exec.LookPath("git")
	check(err)
	fmt.Println("NumCPU", n, "git", git, "tmp", root)
	levels := []int{1, n, 4 * n}

	if mode == "all" {
		block := make([]byte, 1<<20)
		hash := func(int) {
			for k := 0; k < 100; k++ {
				sha256.Sum256(block)
			}
		}
		batch("cpu: sha256 100MiB", 8, 1, hash)
		batch("cpu: sha256 100MiB", 8*n, n, hash)
	}

	repo := filepath.Join(root, "repo")
	check(os.MkdirAll(repo, 0o755))
	must(repo, "git", "init", "-q")
	must(repo, "git", "config", "user.name", "m")
	must(repo, "git", "config", "user.email", "m@example.com")
	must(repo, "git", "commit", "-q", "--allow-empty", "-m", "x")
	tree := must(repo, "git", "rev-parse", "HEAD^{tree}")
	head := must(repo, "git", "rev-parse", "HEAD")

	for _, p := range levels {
		batch("spawn: /usr/bin/true", 2000, p, func(int) { must(repo, "/usr/bin/true") })
		batch("git: --version", 1000, p, func(int) { must(repo, git, "--version") })
		if runtime.GOOS == "darwin" && git != "/usr/bin/git" {
			batch("git: --version via /usr/bin/git", 500, p, func(int) { must(repo, "/usr/bin/git", "--version") })
		}
		batch("git: rev-parse HEAD", 1000, p, func(int) { must(repo, git, "rev-parse", "HEAD") })
		batch("git: commit-tree (writes object)", 500, p, func(i int) {
			must(repo, git, "commit-tree", tree, "-p", head, "-m", fmt.Sprint(p, "-", i, time.Now().UnixNano()))
		})
		batch("git: update-ref (writes ref)", 500, p, func(i int) {
			must(repo, git, "update-ref", fmt.Sprintf("refs/m/%d/%d", p, i), head)
		})
		batch("git: init", 100, p, func(i int) { must(root, git, "init", "-q", filepath.Join(root, fmt.Sprintf("i%d-%d", p, i))) })
	}

	if mode == "gitonly" {
		return
	}

	for _, p := range []int{1, n} {
		dir := filepath.Join(root, fmt.Sprintf("files%d", p))
		check(os.MkdirAll(dir, 0o755))
		body := []byte(strings.Repeat("x", 1024))
		batch("fs: create+write 1KiB file", 4000, p, func(i int) { check(os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), body, 0o644)) })
		batch("fs: remove file", 4000, p, func(i int) { check(os.Remove(filepath.Join(dir, fmt.Sprint(i)))) })
		batch("fs: Go File.Sync (F_FULLFSYNC on mac)", 100, p, func(i int) {
			f, err := os.Create(filepath.Join(dir, fmt.Sprint("s", i)))
			check(err)
			_, err = f.Write(body)
			check(err)
			check(f.Sync())
			check(f.Close())
		})
	}

	// New shell scripts: what a test's fake git or a freshly installed hook costs.
	for _, p := range []int{1, n} {
		const k = 100
		paths := make([]string, k)
		for i := range paths {
			paths[i] = filepath.Join(root, fmt.Sprintf("s%d-%d.sh", p, i))
			check(os.WriteFile(paths[i], []byte(fmt.Sprintf("#!/bin/sh\n# %d %d %d\nexit 0\n", p, i, time.Now().UnixNano())), 0o755))
		}
		batch("script: first run of new script", k, p, func(i int) { must(root, paths[i]) })
		batch("script: second run", k, p, func(i int) { must(root, paths[i]) })
	}

	// New binaries: each has distinct content, as a freshly linked one does.
	src := filepath.Join(root, "bin")
	check(os.MkdirAll(src, 0o755))
	check(os.WriteFile(filepath.Join(src, "main.go"), []byte("package main\nimport \"fmt\"\nvar v string\nfunc main(){fmt.Println(v)}\n"), 0o644))
	check(os.WriteFile(filepath.Join(src, "go.mod"), []byte("module m\ngo 1.26\n"), 0o644))
	for _, p := range []int{1, n} {
		const k = 30
		paths := make([]string, k)
		copies := make([]string, k)
		for i := range paths {
			paths[i] = filepath.Join(root, fmt.Sprintf("b%d-%d", p, i))
			must(src, "go", "build", "-ldflags", fmt.Sprintf("-X main.v=%d-%d-%d", p, i, time.Now().UnixNano()), "-o", paths[i], ".")
		}
		batch("binary: first run of new binary", k, p, func(i int) { must(root, paths[i]) })
		batch("binary: second run", k, p, func(i int) { must(root, paths[i]) })
		for i := range copies {
			copies[i] = paths[i] + "-copy"
			data, err := os.ReadFile(paths[i])
			check(err)
			check(os.WriteFile(copies[i], data, 0o755))
		}
		batch("binary: first run of a copy (same hash)", k, p, func(i int) { must(root, copies[i]) })
	}
}
