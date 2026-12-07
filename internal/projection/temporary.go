package projection

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A rebuild fills a temporary database beside the cache and renames it into
// place. A rebuild that is killed (SIGKILL, a power cut) runs none of its own
// cleanup, and the half-built database stays in the directory. Nothing used to
// remove it: 150 `workbook rebuild` runs killed with -9 left 51 of them.
//
// Each temporary database therefore has a lock file beside it, held for as
// long as the rebuild that owns it is running, and every open of the cache
// removes the temporary files whose lock nobody holds. The operating system
// drops the lock when its holder dies, however it dies, so a running rebuild
// in another process -- the sync watcher, `workbook serve`, another command --
// is never mistaken for an abandoned one.
//
// The files of one rebuild share a stem, ".cache.sqlite-<random>":
//
//	<stem>.lock         the lock, created and locked first, removed last
//	<stem>.tmp          the database being built
//	<stem>.tmp-journal  SQLite's rollback journal for it (also -wal, -shm)
//
// A temporary database with no lock beside it was written by a release before
// this one. It is removed only once none of its files has changed for
// unlockedTemporaryAge, because an older binary still running after an
// upgrade, such as a sync watcher, may be filling it.

const (
	temporaryLockSuffix     = ".lock"
	temporaryDatabaseSuffix = ".tmp"
	unlockedTemporaryAge    = time.Hour
)

// temporarySiblingSuffixes are the files SQLite may create next to a database.
var temporarySiblingSuffixes = []string{"-journal", "-wal", "-shm"}

// temporaryCache is a temporary database a rebuild owns, with the lock that
// says so.
type temporaryCache struct {
	path     string
	lockPath string
	lock     *os.File
}

// createTemporaryCache creates an empty temporary database beside cachePath,
// locked as in use by this process until release or discard. Where the file
// system cannot lock files at all, the database is created without a lock, as
// releases before this one did, and is then removed only once stale.
func createTemporaryCache(cachePath string) (*temporaryCache, error) {
	dir := filepath.Dir(cachePath)
	var lastErr error
	for range 16 {
		suffix := make([]byte, 8)
		if _, err := rand.Read(suffix); err != nil {
			return nil, err
		}
		stem := filepath.Join(dir, "."+filepath.Base(cachePath)+"-"+hex.EncodeToString(suffix))
		lockPath := stem + temporaryLockSuffix
		lock, err := temporaryLockCreator(lockPath)
		switch {
		case err == nil:
			heldTemporaryLocks.add(lockPath)
		case errors.Is(err, errTemporaryLockUnsupported):
			lock, lockPath = nil, ""
		case errors.Is(err, errTemporaryLockLost) || errors.Is(err, fs.ErrExist):
			lastErr = err
			continue
		default:
			return nil, err
		}
		path := stem + temporaryDatabaseSuffix
		file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			releaseHeldTemporaryLock(lock, lockPath)
			if errors.Is(err, fs.ErrExist) {
				lastErr = err
				continue
			}
			return nil, err
		}
		if err := file.Close(); err != nil {
			_ = os.Remove(path)
			releaseHeldTemporaryLock(lock, lockPath)
			return nil, err
		}
		return &temporaryCache{path: path, lockPath: lockPath, lock: lock}, nil
	}
	return nil, lastErr
}

// temporaryLockCreator is createTemporaryLock, replaceable by tests.
var temporaryLockCreator = createTemporaryLock

// heldTemporaryLocks names the locks this process holds. A cleanup in this
// process never takes one of them, whatever the operating system says: where
// locks belong to a process rather than to an open file, as flock(2) does on
// Linux NFS, a second open in the same process would otherwise be granted the
// lock and remove a rebuild this process is still running.
var heldTemporaryLocks = &lockRegistry{held: make(map[string]struct{})}

type lockRegistry struct {
	mu   sync.Mutex
	held map[string]struct{}
}

func (r *lockRegistry) add(path string) {
	r.mu.Lock()
	r.held[path] = struct{}{}
	r.mu.Unlock()
}

func (r *lockRegistry) remove(path string) {
	r.mu.Lock()
	delete(r.held, path)
	r.mu.Unlock()
}

func (r *lockRegistry) contains(path string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.held[path]
	return ok
}

// releaseHeldTemporaryLock releases a lock this process created, if any.
func releaseHeldTemporaryLock(lock *os.File, lockPath string) {
	if lock == nil {
		return
	}
	releaseTemporaryLock(lock, lockPath)
	heldTemporaryLocks.remove(lockPath)
}

// release gives up the lock once the database has been renamed into place.
func (c *temporaryCache) release() {
	if c == nil || c.lock == nil {
		return
	}
	releaseHeldTemporaryLock(c.lock, c.lockPath)
	c.lock = nil
}

// discard removes the temporary database and its journals, then the lock.
func (c *temporaryCache) discard() {
	if c == nil {
		return
	}
	removeTemporaryDatabase(c.path)
	c.release()
}

func removeTemporaryDatabase(path string) {
	_ = os.Remove(path)
	for _, suffix := range temporarySiblingSuffixes {
		_ = os.Remove(path + suffix)
	}
}

// removeAbandonedTemporaryCaches removes the temporary databases beside
// cachePath that no running rebuild owns. It is best effort: a file it cannot
// inspect or remove is left for a later open.
func removeAbandonedTemporaryCaches(cachePath string) {
	dir := filepath.Dir(cachePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := "." + filepath.Base(cachePath) + "-"
	type group struct {
		names  []string
		locked bool
	}
	groups := make(map[string]*group)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || entry.IsDir() {
			continue
		}
		stem, isLock, ok := temporaryStem(name)
		if !ok {
			continue
		}
		g := groups[stem]
		if g == nil {
			g = &group{}
			groups[stem] = g
		}
		g.names = append(g.names, name)
		if isLock {
			g.locked = true
		}
	}
	now := time.Now()
	for stem, g := range groups {
		database := filepath.Join(dir, stem+temporaryDatabaseSuffix)
		if !g.locked {
			if unlockedTemporaryRecent(dir, g.names, now) {
				continue
			}
			removeTemporaryDatabase(database)
			continue
		}
		lockPath := filepath.Join(dir, stem+temporaryLockSuffix)
		if heldTemporaryLocks.contains(lockPath) {
			continue
		}
		lock, ok := lockAbandonedTemporary(lockPath)
		if !ok {
			continue
		}
		removeTemporaryDatabase(database)
		releaseTemporaryLock(lock, lockPath)
	}
}

// temporaryStem splits a temporary file's name into the stem its rebuild's
// files share, and whether it is the lock.
func temporaryStem(name string) (string, bool, bool) {
	if stem, found := strings.CutSuffix(name, temporaryLockSuffix); found {
		return stem, true, true
	}
	if stem, found := strings.CutSuffix(name, temporaryDatabaseSuffix); found {
		return stem, false, true
	}
	for _, suffix := range temporarySiblingSuffixes {
		if stem, found := strings.CutSuffix(name, temporaryDatabaseSuffix+suffix); found {
			return stem, false, true
		}
	}
	return "", false, false
}

func unlockedTemporaryRecent(dir string, names []string, now time.Time) bool {
	for _, name := range names {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) < unlockedTemporaryAge {
			return true
		}
	}
	return false
}
