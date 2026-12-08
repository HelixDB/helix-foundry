package ontologyagent

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/helixdb/helix-foundry/backend/connector"
	"github.com/helixdb/helix-foundry/backend/ontologygen"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/snapshot"
)

// fetchesInFlight is how many missing files one call downloads and
// decompresses at once.
const fetchesInFlight = 4

// copyBuffer is a download's write size: each write takes the directory's
// lock to count its bytes, so it is large enough to make that rare.
const copyBuffer = 1 << 20

// cacheDirs is the state of every cache directory this process uses, by
// its path. A directory is shared by every attempt of the worker that names
// it (the graph worker's slots, the generation worker's attempts), and its
// files are the agent's while a call reads them, so its pins live beside the
// files, not in one SnapshotCache value: two values naming one directory pin
// and evict as one.
var cacheDirs = struct {
	sync.Mutex
	dirs map[string]*cacheDir
}{dirs: map[string]*cacheDir{}}

// cacheDir is one cache directory: its files by name (a hash of the key of
// the immutable object each copies, so a name never goes stale), and the
// bytes they and the downloads in flight hold.
//
// Invariants, under mu: bytes is the sum of every ready file's size and of
// what each download in flight has written; a file with pins is never
// removed by eviction; a name maps to at most one file, and a file that left
// the map (a failed download, Forget) is never put back.
type cacheDir struct {
	path  string
	mu    sync.Mutex
	files map[string]*cacheFile
	bytes int64
}

// cacheFile is a file of a cache directory: being downloaded until fetched
// is closed, then ready with its size unless failed.
type cacheFile struct {
	size int64
	// pins counts the calls whose context still lives that use the file.
	pins int
	// used is when a call last took or let go of it, for eviction, the
	// least recently used first.
	used    time.Time
	fetched chan struct{}
	failed  bool
}

func (f *cacheFile) ready() bool {
	select {
	case <-f.fetched:
		return !f.failed
	default:
		return false
	}
}

// openCacheDir returns path's state, reading the directory the first time:
// the files a process before this one left count at their size, least
// recently used by their modification time, and what a download it was
// killed in left (a temporary file) and anything else that isn't a file are
// removed.
func openCacheDir(ctx context.Context, path string) (*cacheDir, error) {
	cacheDirs.Lock()
	defer cacheDirs.Unlock()
	if d := cacheDirs.dirs[path]; d != nil {
		return d, nil
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	d := &cacheDir{path: path, files: map[string]*cacheFile{}}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || strings.HasSuffix(e.Name(), ".tmp") {
			if err := os.RemoveAll(filepath.Join(path, e.Name())); err != nil {
				log.From(ctx).Warn("remove ontology agent cache leftover failed", "file", e.Name(), "err", err)
			}
			continue
		}
		fetched := make(chan struct{})
		close(fetched)
		d.files[e.Name()] = &cacheFile{size: info.Size(), used: info.ModTime(), fetched: fetched}
		d.bytes += info.Size()
	}
	cacheDirs.dirs[path] = d
	return d, nil
}

// evict removes ready files no call pins, the least recently used first,
// until the directory holds at most budget bytes or none is left to remove.
// The caller holds mu.
func (d *cacheDir) evict(ctx context.Context, budget int64) {
	for d.bytes > budget {
		var oldest string
		for name, f := range d.files {
			if f.pins == 0 && f.ready() && (oldest == "" || f.used.Before(d.files[oldest].used)) {
				oldest = name
			}
		}
		if oldest == "" {
			return
		}
		d.bytes -= d.files[oldest].size
		delete(d.files, oldest)
		if err := os.Remove(filepath.Join(d.path, oldest)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.From(ctx).Warn("evict ontology agent cache file failed", "file", oldest, "err", err)
		}
	}
}

// cacheLease is one call's pins, let go of together.
type cacheLease struct {
	dir   *cacheDir
	files map[*cacheFile]bool
}

// pin takes name's file for the lease, adding it, to be downloaded by the
// caller, when there is none (fetch). The caller holds the directory's mu.
func (l *cacheLease) pin(name string, now time.Time) (f *cacheFile, fetch bool) {
	f = l.dir.files[name]
	if f == nil {
		f, fetch = &cacheFile{fetched: make(chan struct{})}, true
		l.dir.files[name] = f
	}
	if !l.files[f] {
		l.files[f] = true
		f.pins++
	}
	f.used = now
	return f, fetch
}

// release lets go of the lease's files, then evicts down to budget.
func (l *cacheLease) release(ctx context.Context, now time.Time, budget int64) {
	l.dir.mu.Lock()
	defer l.dir.mu.Unlock()
	for f := range l.files {
		f.pins--
		f.used = now
	}
	clear(l.files)
	l.dir.evict(ctx, budget)
}

// use makes each of files (cache file name to the key of the object it
// copies) a local file in dir, pinned until ctx ends: while it lives no
// other call's eviction removes them, so ctx must be the attempt's that
// hands them to the agent, and must end with it. Files already here count
// first, so a download cannot take their room; missing ones are downloaded
// and decompressed fetchesInFlight at a time, and one another call is
// downloading is waited for. The call's files hold at most MaxBytes, past
// which it fails for good; the directory keeps files no call pins, least
// recently used evicted first, within MaxBytes in all. A pinned snapshot
// that is gone fails for good: the tables changed and were swept. Every
// failure is an ontologygen.Failure.
func (c *SnapshotCache) use(ctx context.Context, dir string, files map[string]string, pinned bool) (err error) {
	retry := func(err error) error {
		return &ontologygen.Failure{Message: "could not read the synced data; Helix will retry", Err: err}
	}
	d, err := openCacheDir(ctx, dir)
	if err != nil {
		return retry(err)
	}
	lease := &cacheLease{dir: d, files: map[*cacheFile]bool{}}
	release := sync.OnceFunc(func() { lease.release(context.WithoutCancel(ctx), c.Now(), c.MaxBytes) })
	context.AfterFunc(ctx, release)
	defer func() {
		if err != nil {
			release()
		}
	}()
	var used atomic.Int64 // the bytes of this call's files
	type pending struct {
		name  string
		file  *cacheFile
		fetch bool
	}
	var waits []pending
	d.mu.Lock()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, fetch := lease.pin(name, c.Now())
		if f.ready() {
			used.Add(f.size)
			continue
		}
		waits = append(waits, pending{name, f, fetch})
	}
	d.mu.Unlock()
	tooBig := &ontologygen.Failure{Permanent: true,
		Message: fmt.Sprintf("the tables chosen hold more than %s once unpacked; choose fewer tables", connector.FormatBytes(c.MaxBytes))}
	if used.Load() > c.MaxBytes {
		return tooBig
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fetchesInFlight)
	for _, w := range waits {
		g.Go(func() error {
			f, fetch := w.file, w.fetch
			for {
				if fetch {
					return c.fetch(gctx, d, w.name, files[w.name], f, &used)
				}
				select {
				case <-f.fetched:
				case <-gctx.Done():
					return gctx.Err()
				}
				if !f.failed {
					if used.Add(f.size) > c.MaxBytes {
						return errOverBudget
					}
					return nil
				}
				// The call downloading it failed and dropped it: take the name again.
				d.mu.Lock()
				f, fetch = lease.pin(w.name, c.Now())
				d.mu.Unlock()
			}
		})
	}
	switch err := g.Wait(); {
	case err == nil:
		return nil
	case errors.Is(err, errOverBudget):
		return tooBig
	case errors.Is(err, snapshot.ErrMissing) && pinned:
		return &ontologygen.Failure{Permanent: true, Err: err,
			Message: "the tables this load started from were synced again and are gone; start a new load"}
	default:
		return retry(err)
	}
}

// fetch downloads f, name in d, the copy of key. Its bytes count toward the
// call's used, which may hold MaxBytes, and the directory's, which evicts
// files no call pins as they come; it ends ready, or failed and out of the
// directory, its bytes given back.
func (c *SnapshotCache) fetch(ctx context.Context, d *cacheDir, name, key string, f *cacheFile, used *atomic.Int64) error {
	var written int64
	count := func(n int64) error {
		d.mu.Lock()
		written += n
		d.bytes += n
		d.evict(ctx, c.MaxBytes)
		d.mu.Unlock()
		if used.Add(n) > c.MaxBytes {
			return errOverBudget
		}
		return nil
	}
	n, err := c.cache(ctx, key, filepath.Join(d.path, name), count)
	d.mu.Lock()
	defer d.mu.Unlock()
	defer close(f.fetched)
	if err != nil {
		f.failed = true
		d.bytes -= written
		if d.files[name] == f {
			delete(d.files, name)
		}
		return err
	}
	f.size = n
	return nil
}

// countingWriter hands count the size of each write before making it.
type countingWriter struct {
	w     io.Writer
	count func(int64) error
}

func (w countingWriter) Write(p []byte) (int, error) {
	if err := w.count(int64(len(p))); err != nil {
		return 0, err
	}
	return w.w.Write(p)
}

// errOverBudget is a call's snapshots larger, decompressed, than MaxBytes.
var errOverBudget = errors.New("ontologyagent: snapshot over the work budget")

// cache makes path a copy of the object at key, decompressed when its key
// ends .gz (a snapshot, a table file's converted rows) and as it is
// otherwise (a JSON or JSON Lines original), handing count each write's
// size first (its error stops the copy), and returns its size. A rename puts
// each copy in place whole, and every object cached is immutable, so a file
// named for its key never goes stale.
func (c *SnapshotCache) cache(ctx context.Context, key, path string, count func(int64) error) (_ int64, err error) {
	body, err := c.Snapshots.Open(ctx, key)
	if err != nil {
		return 0, err
	}
	defer func() { _ = body.Close() }() // best-effort: only read
	var data io.Reader = body
	if strings.HasSuffix(key, ".gz") {
		gz, err := gzip.NewReader(body)
		if err != nil {
			return 0, fmt.Errorf("read snapshot %s: %w", key, err)
		}
		data = gz
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name()) // best-effort: a process starting removes leftovers
		}
	}()
	n, err := io.CopyBuffer(countingWriter{tmp, count}, data, make([]byte, copyBuffer))
	if err != nil {
		_ = tmp.Close()
		if errors.Is(err, errOverBudget) {
			return 0, err
		}
		return 0, fmt.Errorf("decompress snapshot %s: %w", key, err)
	}
	if err = tmp.Close(); err != nil {
		return 0, err
	}
	return n, os.Rename(tmp.Name(), path)
}

// Forget removes the tables' files, so the next call downloads them again.
// A call that holds one open reads on; one that has yet to open it finds it
// gone and fails as this one did. One a call is downloading afresh stays. A
// document set's files are the attempt's own, staged afresh each time.
func (c *SnapshotCache) Forget(sources []Source) {
	cacheDirs.Lock()
	d := cacheDirs.dirs[filepath.Join(c.WorkDir, c.Dir)]
	cacheDirs.Unlock()
	for _, s := range sources {
		if s.Kind != SourceTable {
			continue
		}
		path := filepath.Join(c.WorkDir, s.Path)
		if d == nil {
			_ = os.Remove(path) // best-effort: a missing file is downloaded anyway
			continue
		}
		d.mu.Lock()
		name := filepath.Base(s.Path)
		if f := d.files[name]; f == nil || f.ready() {
			if f != nil {
				d.bytes -= f.size
				delete(d.files, name)
			}
			_ = os.Remove(path) // best-effort: a missing file is downloaded anyway
		}
		d.mu.Unlock()
	}
}
