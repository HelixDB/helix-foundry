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
// Invariants, under mu: bytes is the sum of every ready file's size, of
// every stale file's still pinned, and of what each download in flight has
// written; a file with pins is never removed; a name maps to at most one
// file, and a file that left the map (a failed download, Forget) is never
// put back; held counts, by name, the stale files calls still pin.
type cacheDir struct {
	path  string
	mu    sync.Mutex
	files map[string]*cacheFile
	held  map[string]int
	bytes int64
}

// cacheFile is a file of a cache directory: being downloaded until fetched
// is closed, then ready with its size unless failed. A stale one was
// forgotten while calls pinned it: out of the map, it stays on disk for
// them until the last lets go.
type cacheFile struct {
	name string
	size int64
	// pins counts the calls whose context still lives that use the file.
	pins int
	// used is when a call last took or let go of it, for eviction, the
	// least recently used first.
	used    time.Time
	fetched chan struct{}
	failed  bool
	stale   bool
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
	d := &cacheDir{path: path, files: map[string]*cacheFile{}, held: map[string]int{}}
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
		d.files[e.Name()] = &cacheFile{name: e.Name(), size: info.Size(), used: info.ModTime(), fetched: fetched}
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
		// A forgotten copy's holders still read the path: the last of them
		// to let go removes it (release).
		if d.held[oldest] > 0 {
			continue
		}
		if err := os.Remove(filepath.Join(d.path, oldest)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.From(ctx).Warn("evict ontology agent cache file failed", "file", oldest, "err", err)
		}
	}
}

// cacheLease is one call's pins, let go of together once, after which
// (closed) it pins nothing more: a pin taken after the release would never
// be let go of.
type cacheLease struct {
	dir    *cacheDir
	files  map[*cacheFile]bool
	closed bool
}

// pin takes name's file for the lease, adding it, to be downloaded by the
// caller, when there is none (fetch). It takes nothing once the lease is
// released (ok false). The caller holds the directory's mu.
func (l *cacheLease) pin(name string, now time.Time) (f *cacheFile, fetch, ok bool) {
	if l.closed {
		return nil, false, false
	}
	f = l.dir.files[name]
	if f == nil {
		f, fetch = &cacheFile{name: name, fetched: make(chan struct{})}, true
		l.dir.files[name] = f
	}
	if !l.files[f] {
		l.files[f] = true
		f.pins++
	}
	f.used = now
	return f, fetch, true
}

// release lets go of the lease's files, removing each stale one no call
// pins any more (unless a fresh copy took its name: a download that then
// fails removes it, fetch), then evicts down to budget.
func (l *cacheLease) release(ctx context.Context, now time.Time, budget int64) {
	d := l.dir
	d.mu.Lock()
	defer d.mu.Unlock()
	l.closed = true
	for f := range l.files {
		f.pins--
		f.used = now
		if !f.stale || f.pins > 0 {
			continue
		}
		d.bytes -= f.size
		if d.held[f.name]--; d.held[f.name] == 0 {
			delete(d.held, f.name)
		}
		if d.files[f.name] == nil && d.held[f.name] == 0 {
			if err := os.Remove(filepath.Join(d.path, f.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.From(ctx).Warn("remove forgotten ontology agent cache file failed", "file", f.name, "err", err)
			}
		}
	}
	clear(l.files)
	d.evict(ctx, budget)
}

// use makes each of files (cache file name to the key of the object it
// copies) a local file in dir, pinned until ctx ends: while it lives no
// other call's eviction removes them, so ctx must be the attempt's that
// hands them to the agent, and must end with it. Files already here count
// first, so a download cannot take their room; missing ones are downloaded
// and decompressed fetchesInFlight at a time, and one another call is
// downloading is waited for. The call's files hold at most MaxBytes, past
// which it fails for good; the directory keeps files no call pins, least
// recently used evicted first, within KeepBytes in all. A pinned snapshot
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
	release := sync.OnceFunc(func() { lease.release(context.WithoutCancel(ctx), c.Now(), c.KeepBytes) })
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
	tooBig := &ontologygen.Failure{Permanent: true,
		Message: fmt.Sprintf("the tables chosen hold more than %s once unpacked; choose fewer tables", connector.FormatBytes(c.MaxBytes))}
	var waits []pending
	d.mu.Lock()
	// The checks come before any pin: a name pinned to be downloaded must be
	// downloaded (or fail), or every call waiting on it would wait for good.
	ready := int64(0)
	for name := range files {
		if f := d.files[name]; f != nil && f.ready() {
			ready += f.size
		}
	}
	switch {
	case lease.closed || ctx.Err() != nil:
		d.mu.Unlock()
		return retry(context.Cause(ctx))
	case ready > c.MaxBytes:
		d.mu.Unlock()
		return tooBig
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, fetch, _ := lease.pin(name, c.Now()) // open: checked above, under the same lock
		if f.ready() {
			used.Add(f.size)
			continue
		}
		waits = append(waits, pending{name, f, fetch})
	}
	d.mu.Unlock()
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(fetchesInFlight)
	for _, w := range waits {
		g.Go(func() error {
			f, fetch := w.file, w.fetch
			for {
				if fetch {
					err := c.fetch(gctx, d, w.name, files[w.name], f, &used)
					if errors.Is(err, snapshot.ErrMissing) {
						return &MissingSnapshotError{Key: files[w.name], Err: err}
					}
					if err != nil {
						return &unreadError{key: files[w.name], err: err}
					}
					return nil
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
				// The call downloading it failed and dropped it: take the name
				// again, unless this call's context ended and let go of its pins.
				d.mu.Lock()
				var open bool
				f, fetch, open = lease.pin(w.name, c.Now())
				d.mu.Unlock()
				if !open {
					return context.Cause(ctx)
				}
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
// files no call pins down to KeepBytes as they come; it ends ready, or
// failed and out of the directory, its bytes given back.
func (c *SnapshotCache) fetch(ctx context.Context, d *cacheDir, name, key string, f *cacheFile, used *atomic.Int64) error {
	var written int64
	count := func(n int64) error {
		d.mu.Lock()
		written += n
		d.bytes += n
		d.evict(ctx, c.KeepBytes)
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
		// A stale file whose last pin went while this download held its
		// name is still at its path, counted nowhere: no call holds it now.
		if d.files[name] == nil && d.held[name] == 0 {
			if err := os.Remove(filepath.Join(d.path, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.From(ctx).Warn("remove forgotten ontology agent cache file failed", "file", name, "err", err)
			}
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

// MissingSnapshotError is a snapshot the bucket no longer holds: Key is its
// object's, and Pinned names the table a pin of it read (Connector,
// ConnectorName, Table), so a caller can say which data is gone. It wraps
// snapshot.ErrMissing.
type MissingSnapshotError struct {
	Key                               string
	ConnectorID, ConnectorName, Table string
	Err                               error
}

func (e *MissingSnapshotError) Error() string {
	if e.Table != "" {
		return fmt.Sprintf("the snapshot of %s is gone: %v", TableDisplayName(e.ConnectorName, e.Table), e.Err)
	}
	return fmt.Sprintf("the snapshot %s is gone: %v", e.Key, e.Err)
}

func (e *MissingSnapshotError) Unwrap() error { return e.Err }

// unreadError is a download that failed, keeping the object's key so Pinned
// can name its table.
type unreadError struct {
	key string
	err error
}

func (e *unreadError) Error() string { return e.err.Error() }

func (e *unreadError) Unwrap() error { return e.err }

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

// Forget drops the file of the table the agent named (source, a source's
// ID) and could not read, so the next call downloads it afresh. A call
// that holds it reads on, whether it opened it yet or not: it stays on
// disk, counted, until no call pins it, and a fresh copy only ever
// replaces it whole (cache renames it into place), so a slot's failure
// never fails another slot that shares the file. One a call is downloading
// afresh stays. A document set's files are the attempt's own, staged
// afresh each time.
func (c *SnapshotCache) Forget(sources []Source, source string) {
	i := slices.IndexFunc(sources, func(s Source) bool { return s.ID == source && s.Kind == SourceTable })
	if i < 0 {
		return
	}
	cacheDirs.Lock()
	d := cacheDirs.dirs[filepath.Join(c.WorkDir, c.Dir)]
	cacheDirs.Unlock()
	if d == nil {
		return // this process never cached it: nothing to forget
	}
	name := filepath.Base(sources[i].Path)
	d.mu.Lock()
	defer d.mu.Unlock()
	f := d.files[name]
	if f == nil || !f.ready() {
		return
	}
	delete(d.files, name)
	if f.pins > 0 {
		f.stale = true
		d.held[name]++
		return
	}
	d.bytes -= f.size
	// An earlier forgotten copy's holders still read the path: the last of
	// them to let go removes it (release).
	if d.held[name] > 0 {
		return
	}
	_ = os.Remove(filepath.Join(d.path, name)) // best-effort: a process starting counts what is left
}
