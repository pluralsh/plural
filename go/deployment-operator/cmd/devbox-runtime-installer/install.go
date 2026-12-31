package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/runtimemanifest"
)

const (
	// readyMarker holds the install ID of the runtime the devbox container may exec.
	readyMarker = "ready"
	// componentsDir holds the installed components, shared by the installs that use them.
	componentsDir = "components"
	tmpSuffix     = ".tmp"

	dirPerm  os.FileMode = 0o755
	execPerm os.FileMode = 0o755
	filePerm os.FileMode = 0o644
)

// result describes what install did, for the log line.
type result struct {
	// Action is "installed" or "kept".
	Action string
	// ID is the install ID (runtimemanifest.InstallID) the marker names.
	ID  string
	Dir string
	// Components are the installed components; Copied the ones this run copied.
	Components []string
	Copied     []string
	// Missing are the requested agents the runtime doesn't carry.
	Missing []string
	Bytes   int64
	Removed []string
}

// install installs the components the agents (and the browser) need from the payload in src into
// <dst>/components, makes <dst>/<install dir> hold their manifest and commands, and makes <dst>/ready name the
// install ID (the digest, the agent selection and the shell):
//
//	<dst>/ready                         the install ID the devbox container may exec
//	<dst>/components/<name>-<hash>/     a component, named after its content
//	<dst>/<install dir>/manifest.json   the installed components and agents (runtimemanifest.Installed)
//	<dst>/<install dir>/bin/            their commands: devbox-daemon, claude, codex-acp, ...
//
// Components are named after their content, so a runtime update copies only the components that changed. An
// installed runtime is immutable: what already matches is left alone, because the devbox container starts first
// and may already be running it under a marker that is still valid. Anything else is replaced, and the marker is
// withdrawn first so the devbox container can't exec a runtime that is missing or half written. Components and
// installs the ID doesn't use are pruned afterwards.
//
// The daemon is compared by content. The agent components (up to a gigabyte) are compared by their files' sizes
// and modes, since hashing them on every start would delay it by seconds; the home is the sandbox user's, who
// can change them in place anyway.
//
// The home is the sandbox user's too, and they can swap any directory in it for a link while this runs, as root.
// Every change in the home therefore goes through an os.Root opened on dst's parent, which never resolves a path
// outside it; links planted before the run are replaced rather than followed.
func install(src, dst, digest string, agents []string, browser bool, shell string) (result, error) {
	if digest == "" || strings.ContainsAny(digest, "/\\ \t\n+") || strings.HasPrefix(digest, ".") {
		return result{}, fmt.Errorf("invalid runtime digest %q", digest)
	}
	// It is a launcher's #! line, as spec.runtime.shell's pattern allows.
	if !path.IsAbs(shell) || strings.ContainsFunc(shell, unicode.IsSpace) {
		return result{}, fmt.Errorf("invalid shell %q", shell)
	}
	id := runtimemanifest.InstallID(digest, agents, browser, shell)
	name := runtimemanifest.InstallDirName(id)
	res := result{Action: "kept", ID: id, Dir: filepath.Join(dst, name)}

	m, err := runtimemanifest.Load(filepath.Join(src, runtimemanifest.FileName))
	if err != nil {
		return res, fmt.Errorf("reading the runtime manifest: %w", err)
	}
	res.Components, res.Missing = m.Select(agents, browser)

	if err := os.MkdirAll(filepath.Dir(dst), dirPerm); err != nil {
		return res, err
	}
	home, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return res, fmt.Errorf("opening the home: %w", err)
	}
	defer home.Close()
	base := filepath.Base(dst)
	in := &installer{home: home, src: src, m: m, marker: filepath.Join(base, readyMarker)}
	compRoot := filepath.Join(base, componentsDir)
	for _, dir := range []string{base, compRoot} {
		if err := ensureDir(home, dir); err != nil {
			return res, err
		}
	}

	dirs := map[string]string{}
	for _, c := range res.Components {
		dirs[c] = runtimemanifest.DirName(c, m.Components[c])
	}
	if res.Copied, res.Bytes, err = in.installComponents(compRoot, res.Components, dirs); err != nil {
		return res, err
	}
	changed, err := in.publishRuntime(filepath.Join(base, name), runtimeFiles(m, res.Components, dirs, shell))
	if err != nil {
		return res, err
	}
	if len(res.Copied) > 0 || changed {
		res.Action = "installed"
	}

	res.Removed = prune(home, base, name, readyMarker, componentsDir)
	for _, r := range prune(home, compRoot, slices.Collect(maps.Values(dirs))...) {
		res.Removed = append(res.Removed, filepath.Join(componentsDir, r))
	}
	return res, in.publishMarker(id)
}

// installer changes one install root in the home. The ready marker is withdrawn before anything the devbox
// container may be running is replaced, and published again last.
type installer struct {
	home      *os.Root
	src       string
	m         *runtimemanifest.Manifest
	marker    string
	withdrawn bool
}

func (in *installer) withdraw() error {
	if in.withdrawn {
		return nil
	}
	in.withdrawn = true
	if err := in.home.Remove(in.marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("withdrawing the ready marker: %w", err)
	}
	return nil
}

// installComponents copies each component that doesn't match its directory under root (dirs) from the payload.
func (in *installer) installComponents(root string, components []string, dirs map[string]string) (copied []string, size int64, err error) {
	for _, c := range components {
		from, to := filepath.Join(in.src, componentsDir, c), filepath.Join(root, dirs[c])
		same, err := treesMatch(in.home, from, to, c == runtimemanifest.Daemon)
		if err != nil {
			return copied, size, fmt.Errorf("reading the %s component: %w", c, err)
		}
		if same {
			continue
		}
		if err := in.withdraw(); err != nil {
			return copied, size, err
		}
		n, err := replaceDir(in.home, to, func(tmp string) (int64, error) { return copyTree(in.home, from, tmp) })
		size += n
		if err != nil {
			return copied, size, fmt.Errorf("installing the %s component: %w", c, err)
		}
		copied = append(copied, c)
	}
	return copied, size, nil
}

// publishRuntime makes dir hold exactly files, and reports whether it had to change it.
func (in *installer) publishRuntime(dir string, files map[string]runtimeFile) (bool, error) {
	if runtimeMatches(in.home, dir, files) {
		return false, nil
	}
	if err := in.withdraw(); err != nil {
		return false, err
	}
	if _, err := replaceDir(in.home, dir, func(tmp string) (int64, error) { return 0, writeRuntime(in.home, tmp, files) }); err != nil {
		return false, fmt.Errorf("publishing the runtime: %w", err)
	}
	return true, nil
}

// publishMarker makes the ready marker name id, renamed into place so the devbox container never reads a partial
// marker.
func (in *installer) publishMarker(id string) error {
	content := []byte(id + "\n")
	if cur, _ := in.home.ReadFile(in.marker); bytes.Equal(cur, content) {
		return nil
	}
	tmp := in.marker + tmpSuffix
	if err := in.home.RemoveAll(tmp); err != nil {
		return fmt.Errorf("clearing %s: %w", tmp, err)
	}
	if err := writeFile(in.home, tmp, content, filePerm); err != nil {
		return fmt.Errorf("writing the ready marker: %w", err)
	}
	if err := in.home.Rename(tmp, in.marker); err != nil {
		return fmt.Errorf("publishing the ready marker: %w", err)
	}
	return nil
}

// ensureDir makes name a directory, replacing anything else there (a file or a link).
func ensureDir(home *os.Root, name string) error {
	if info, err := home.Lstat(name); err == nil && !info.IsDir() {
		if err := home.Remove(name); err != nil {
			return fmt.Errorf("removing %s, which is not a directory: %w", name, err)
		}
	}
	if err := home.Mkdir(name, dirPerm); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("creating %s: %w", name, err)
	}
	return nil
}

// replaceDir fills <name>.tmp with fill and renames it over name.
func replaceDir(home *os.Root, name string, fill func(tmp string) (int64, error)) (int64, error) {
	tmp := name + tmpSuffix
	if err := home.RemoveAll(tmp); err != nil {
		return 0, fmt.Errorf("clearing %s: %w", tmp, err)
	}
	if err := home.Mkdir(tmp, dirPerm); err != nil {
		return 0, err
	}
	n, err := fill(tmp)
	if err != nil {
		return n, err
	}
	if err := home.RemoveAll(name); err != nil {
		return n, fmt.Errorf("removing the mismatching %s: %w", name, err)
	}
	return n, home.Rename(tmp, name)
}

// prune removes everything in dir but keep, and returns what it removed.
func prune(home *os.Root, dir string, keep ...string) []string {
	entries, err := fs.ReadDir(home.FS(), filepath.ToSlash(dir))
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		if slices.Contains(keep, e.Name()) {
			continue
		}
		if err := home.RemoveAll(filepath.Join(dir, e.Name())); err == nil {
			removed = append(removed, e.Name())
		}
	}
	return removed
}

// runtimeFile is one file of an installed runtime's directory: a regular file (manifest.json, a script launcher)
// or, with Link set, a symlink to a component's executable.
type runtimeFile struct {
	Data []byte
	Link string
}

// runtimeFiles is what an installed runtime's directory holds, keyed by path relative to it.
func runtimeFiles(m *runtimemanifest.Manifest, components []string, dirs map[string]string, shell string) map[string]runtimeFile {
	fromRuntime := func(c string) string { return path.Join("..", componentsDir, dirs[c]) }
	// A Manifest always marshals.
	data, _ := json.MarshalIndent(m.Installed(components, fromRuntime), "", "  ")
	files := map[string]runtimeFile{runtimemanifest.FileName: {Data: append(data, '\n')}}
	for _, c := range components {
		comp := m.Components[c]
		if comp.Private {
			continue
		}
		for bin, b := range comp.Bin {
			// From the bin directory, one level further down than the runtime's.
			target := path.Join("..", fromRuntime(c), b.Path)
			name := path.Join(runtimemanifest.BinDir, bin)
			if b.Interpreter == "" {
				files[name] = runtimeFile{Link: target}
				continue
			}
			ic, ib, _ := m.Interpreter(comp, b)
			files[name] = runtimeFile{Data: launcher(shell, path.Join("..", fromRuntime(ic), ib.Path), target)}
		}
	}
	return files
}

// launcher is a script command for the environment image's POSIX shell that runs the script with the runtime's
// interpreter by paths relative to its own, so it works wherever the home is mounted (but not through a link to
// it elsewhere). Manifest validation keeps the paths free of characters sh would interpret.
func launcher(shell, interpreter, script string) []byte {
	return fmt.Appendf(nil, `#!%s
case $0 in */*) d=${0%%/*} ;; *) d=. ;; esac
exec "$d/%s" "$d/%s" "$@"
`, shell, interpreter, script)
}

// runtimeMatches reports whether dir holds exactly the files want describes.
func runtimeMatches(home *os.Root, dir string, want map[string]runtimeFile) bool {
	// Only the last element of a path is not followed: dir itself must not be a link (to elsewhere in the home).
	if info, err := home.Lstat(dir); err != nil || !info.IsDir() {
		return false
	}
	found := 0
	err := fs.WalkDir(home.FS(), filepath.ToSlash(dir), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found++
		}
		return err
	})
	if err != nil || found != len(want) {
		return false
	}
	if info, err := home.Lstat(filepath.Join(dir, runtimemanifest.BinDir)); err == nil && !info.IsDir() {
		return false
	}
	for rel, f := range want {
		if !f.matches(home, filepath.Join(dir, rel), runtimeFileMode(rel)) {
			return false
		}
	}
	return true
}

// matches reports whether name is this file: the same link, or a regular file with mode and the same content.
func (f runtimeFile) matches(home *os.Root, name string, mode os.FileMode) bool {
	if f.Link != "" {
		target, err := home.Readlink(name)
		return err == nil && target == f.Link
	}
	info, err := home.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != mode {
		return false
	}
	data, err := home.ReadFile(name)
	return err == nil && bytes.Equal(data, f.Data)
}

func writeRuntime(home *os.Root, dir string, files map[string]runtimeFile) error {
	if err := home.Mkdir(filepath.Join(dir, runtimemanifest.BinDir), dirPerm); err != nil {
		return err
	}
	for rel, f := range files {
		name := filepath.Join(dir, rel)
		if f.Link != "" {
			if err := home.Symlink(f.Link, name); err != nil {
				return err
			}
			continue
		}
		if err := writeFile(home, name, f.Data, runtimeFileMode(rel)); err != nil {
			return err
		}
	}
	return nil
}

func runtimeFileMode(rel string) os.FileMode {
	if path.Dir(rel) == runtimemanifest.BinDir {
		return execPerm
	}
	return filePerm
}

// writeFile creates name, which must not exist.
func writeFile(home *os.Root, name string, data []byte, mode os.FileMode) error {
	_, err := create(home, name, mode, bytes.NewReader(data))
	return err
}

// create creates name, which must not exist, with r's content and mode. The mode is set through the open file
// (the umask may have narrowed it, and the dev user must be able to read and run the runtime), never by path.
func create(home *os.Root, name string, mode os.FileMode, r io.Reader) (int64, error) {
	f, err := home.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, r)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// copyWorkers is how many files copyTree creates at once. Creating a file under gVisor costs far more than writing
// it, so trees of many small files (pi's node_modules) copy several times faster in parallel.
const copyWorkers = 16

// copyTree copies the regular files and directories under src into dst, which exists and is empty, keeping
// only the executable bit. Directories are created first, in walk order, then the files in parallel.
func copyTree(home *os.Root, src, dst string) (int64, error) {
	type file struct {
		from, to string
		mode     os.FileMode
	}
	var files []file
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return home.Mkdir(target, dirPerm)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, file{from: p, to: target, mode: fileMode(info)})
		return nil
	})
	if err != nil {
		return 0, err
	}

	var (
		total   atomic.Int64
		next    atomic.Int64
		errOnce sync.Once
		first   error
		wg      sync.WaitGroup
	)
	for range min(copyWorkers, len(files)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(files) {
					return
				}
				f := files[i]
				n, err := copyFile(home, f.from, f.to, f.mode)
				total.Add(n)
				if err != nil {
					errOnce.Do(func() { first = err })
					next.Store(int64(len(files)))
					return
				}
			}
		}()
	}
	wg.Wait()
	return total.Load(), first
}

func copyFile(home *os.Root, from, to string, mode os.FileMode) (int64, error) {
	in, err := os.Open(from)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	return create(home, to, mode, in)
}

func fileMode(info fs.FileInfo) os.FileMode {
	if info.Mode()&0o111 != 0 {
		return execPerm
	}
	return filePerm
}

// treesMatch reports whether every directory and file under src (in this image) is under dst (in the home): as
// a directory, not a link, so later paths can't resolve elsewhere, or as a regular file with the same size and
// mode and, with content, the same content. A missing or unreadable dst entry is a mismatch, not an error.
func treesMatch(home *os.Root, src, dst string, content bool) (bool, error) {
	equal := true
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !equal {
			return filepath.SkipAll
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		tinfo, terr := home.Lstat(target)
		if d.IsDir() {
			equal = terr == nil && tinfo.IsDir()
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if terr != nil || !tinfo.Mode().IsRegular() || tinfo.Mode().Perm() != fileMode(info) || tinfo.Size() != info.Size() {
			equal = false
			return nil
		}
		if content {
			want, err := fileSum(os.Open(p))
			if err != nil {
				return err
			}
			got, err := fileSum(home.Open(target))
			equal = err == nil && want == got
		}
		return nil
	})
	return equal, err
}

func fileSum(f *os.File, err error) (string, error) {
	if err != nil {
		return "", err
	}
	defer f.Close()
	return runtimemanifest.FileSum(f)
}
