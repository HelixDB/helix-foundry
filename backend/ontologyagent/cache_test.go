package ontologyagent

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// cacheRows is every test table's rows: 150 bytes once unpacked.
var cacheRows = strings.Repeat("{\"id\":\"cus_1\"}\n", 10)

// gatedSnapshots is the data bucket, whose opens wait for open (when set)
// and fail while fail is above 0, counting each and the most at once.
type gatedSnapshots struct {
	objects map[string][]byte
	open    chan struct{}
	fail    atomic.Int32
	opens   atomic.Int32
	now     atomic.Int32
	most    atomic.Int32
}

func (b *gatedSnapshots) Put(context.Context, string, io.ReadSeeker) error {
	return errors.New("read only")
}

func (b *gatedSnapshots) Delete(context.Context, string) error { return nil }

func (b *gatedSnapshots) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	b.opens.Add(1)
	at := b.now.Add(1)
	defer b.now.Add(-1)
	for most := b.most.Load(); at > most && !b.most.CompareAndSwap(most, at); most = b.most.Load() {
	}
	if b.open != nil {
		select {
		case <-b.open:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if b.fail.Add(-1) >= 0 {
		return nil, errors.New("the bucket is down")
	}
	data, ok := b.objects[key]
	if !ok {
		return nil, fmt.Errorf("%s: %w", key, snapshot.ErrMissing)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// newCacheFixture is a cache over n tables of conn-1, t0 to t<n-1>, each 150
// bytes unpacked, whose clock moves a second each reading.
func newCacheFixture(t *testing.T, n int, maxBytes int64) (*SnapshotCache, *gatedSnapshots, []model.OntologyGenerationTable) {
	t.Helper()
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(cacheRows))
	_ = w.Close()
	store := &memStore{workspace: &workspace{ID: "ws-1"}}
	snapshots := &gatedSnapshots{objects: map[string][]byte{}}
	var tables []model.OntologyGenerationTable
	for i := range n {
		name, key := fmt.Sprintf("t%d", i), fmt.Sprintf("key-%d.jsonl.gz", i)
		store.tables = append(store.tables, &model.ConnectorTable{ConnectorID: "conn-1", TableName: name, S3Key: key})
		snapshots.objects[key] = gz.Bytes()
		tables = append(tables, model.OntologyGenerationTable{ConnectorID: "conn-1", Table: name})
	}
	var clock atomic.Int64
	return &SnapshotCache{DB: store, Snapshots: snapshots, WorkDir: t.TempDir(), Dir: GraphCache, MaxBytes: maxBytes,
		Now: func() time.Time { return testNow.Add(time.Duration(clock.Add(1)) * time.Second) }}, snapshots, tables
}

// cached is the cache files on disk.
func cached(t *testing.T, c *SnapshotCache) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(c.WorkDir, c.Dir))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range entries {
		out[e.Name()] = true
	}
	return out
}

// unpinned waits for every pin of c's directory to be let go of: a call's
// context ending lets go of its pins on a goroutine of its own.
func unpinned(t *testing.T, c *SnapshotCache) {
	t.Helper()
	cacheDirs.Lock()
	d := cacheDirs.dirs[filepath.Join(c.WorkDir, c.Dir)]
	cacheDirs.Unlock()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		d.mu.Lock()
		pins := 0
		for _, f := range d.files {
			pins += f.pins
		}
		d.mu.Unlock()
		if pins == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d pins left", pins)
		}
	}
}

// use runs Sources on its own context, returned to end the call's pins.
func use(t *testing.T, c *SnapshotCache, tables []model.OntologyGenerationTable) ([]Source, context.CancelFunc) {
	t.Helper()
	ctx, end := context.WithCancel(context.Background())
	sources, err := c.Sources(ctx, "ws-1", tables, nil)
	if err != nil {
		end()
		t.Fatal(err)
	}
	return sources, end
}

func TestSnapshotCacheSharing(t *testing.T) {
	// Files no attempt uses stay for the next one, within the budget, the
	// least recently used going first: a worker serving several ontologies
	// no longer downloads each one's tables again every job.
	t.Run("keeps files for later attempts and evicts the least recently used", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 3, 300)
		first, end := use(t, c, tables[:1])
		end()
		_, end = use(t, c, tables[1:2])
		end()
		unpinned(t, c)
		_, end = use(t, c, tables[:1])
		end()
		unpinned(t, c)
		if opens := b.opens.Load(); opens != 2 {
			t.Fatalf("opened %d snapshots; the kept one is read from disk", opens)
		}
		_, end = use(t, c, tables[2:])
		end()
		unpinned(t, c)
		files := cached(t, c)
		if len(files) != 2 || !files[filepath.Base(first[0].Path)] {
			t.Fatalf("cache holds %v; t1, used longest ago, goes", files)
		}
	})

	// An attempt's files stay while it lives, whatever others need: the
	// directory goes over its budget, and comes back once they end.
	t.Run("never evicts a file a live attempt uses", func(t *testing.T) {
		c, _, tables := newCacheFixture(t, 3, 300)
		held, endHeld := use(t, c, tables[:2])
		other, endOther := use(t, c, tables[2:])
		for _, s := range append(held, other...) {
			if _, err := os.Stat(filepath.Join(c.WorkDir, s.Path)); err != nil {
				t.Fatalf("%s: %v", s.Path, err)
			}
		}
		endHeld()
		waitPins(t, c, 1) // other still pins t2
		files := cached(t, c)
		if len(files) != 2 || !files[filepath.Base(other[0].Path)] {
			t.Fatalf("cache holds %v; the live attempt's file must stay", files)
		}
		endOther()
	})

	// Two attempts that need one table download it once.
	t.Run("downloads a file two attempts need once", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 1, 300)
		b.open = make(chan struct{})
		ctx, end := context.WithCancel(context.Background())
		defer end()
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := c.Sources(ctx, "ws-1", tables, nil)
				errs <- err
			}()
		}
		waitPins(t, c, 2)
		close(b.open)
		for range 2 {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		if opens := b.opens.Load(); opens != 1 {
			t.Fatalf("opened %d snapshots", opens)
		}
	})

	// A download that fails leaves nothing, and an attempt that waited for it
	// downloads the file itself.
	t.Run("an attempt waiting on a failed download downloads it itself", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 1, 300)
		b.open = make(chan struct{})
		b.fail.Store(1)
		ctx, end := context.WithCancel(context.Background())
		defer end()
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := c.Sources(ctx, "ws-1", tables, nil)
				errs <- err
			}()
		}
		waitPins(t, c, 2)
		close(b.open)
		failed := 0
		for range 2 {
			if err := <-errs; err != nil {
				if f := asFailure(t, err); f.Permanent {
					t.Fatalf("failure %+v", f)
				}
				failed++
			}
		}
		if failed != 1 || b.opens.Load() != 2 || len(cached(t, c)) != 1 {
			t.Fatalf("%d failed, %d opens, cache %v", failed, b.opens.Load(), cached(t, c))
		}
	})

	t.Run("downloads missing files four at a time", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 10, 1500)
		b.open = make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := c.Sources(context.Background(), "ws-1", tables, nil)
			done <- err
		}()
		for deadline := time.Now().Add(5 * time.Second); b.now.Load() < fetchesInFlight; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d downloads at once", b.now.Load())
			}
		}
		close(b.open)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if most := b.most.Load(); most != fetchesInFlight {
			t.Fatalf("at most %d downloads at once", most)
		}
		if len(cached(t, c)) != 10 {
			t.Fatalf("cache %v", cached(t, c))
		}
	})

	// A process starting finds what one before it cached, and removes a
	// download it was killed in.
	t.Run("a new process keeps the files and removes a killed download", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 2, 300)
		dir := filepath.Join(c.WorkDir, c.Dir)
		sources, end := use(t, c, tables[:1])
		end()
		unpinned(t, c)
		if err := os.WriteFile(filepath.Join(dir, "partial.jsonl.123.tmp"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "stray"), 0o755); err != nil {
			t.Fatal(err)
		}
		cacheDirs.Lock()
		delete(cacheDirs.dirs, dir) // as a new process would see it
		cacheDirs.Unlock()
		_, end = use(t, c, tables)
		end()
		if files := cached(t, c); len(files) != 2 || !files[filepath.Base(sources[0].Path)] || b.opens.Load() != 2 {
			t.Fatalf("cache %v, %d opens", files, b.opens.Load())
		}
	})

	t.Run("forgets a file to download it afresh", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 1, 300)
		sources, end := use(t, c, tables)
		c.Forget(sources)
		end()
		if len(cached(t, c)) != 0 {
			t.Fatalf("cache %v", cached(t, c))
		}
		_, end = use(t, c, tables)
		end()
		if b.opens.Load() != 2 || len(cached(t, c)) != 1 {
			t.Fatalf("%d opens, cache %v", b.opens.Load(), cached(t, c))
		}
	})

	t.Run("a pinned snapshot that is gone fails for good", func(t *testing.T) {
		c, _, tables := newCacheFixture(t, 1, 300)
		_, _, err := c.Pinned(context.Background(), "ws-1", tables, nil,
			[]model.FoundryLoadSource{{ConnectorID: "conn-1", Table: "t0", S3Key: "swept.jsonl.gz"}}, nil)
		if f := asFailure(t, err); !f.Permanent || !strings.Contains(f.Message, "synced again and are gone") {
			t.Fatalf("failure %+v", f)
		}
	})

	// Attempts at once, each holding its files while it runs, under a budget
	// a third of what they need together: none ever finds one of its files
	// gone, and every pin is let go of in the end. Run with -race.
	t.Run("attempts at once never lose a file they hold", func(t *testing.T) {
		c, _, tables := newCacheFixture(t, 8, 450)
		var wg sync.WaitGroup
		failures := make(chan error, 64)
		for range 16 {
			wg.Go(func() {
				for range 8 {
					pick := rand.Perm(len(tables))[:1+rand.IntN(3)]
					var chosen []model.OntologyGenerationTable
					for _, i := range pick {
						chosen = append(chosen, tables[i])
					}
					ctx, end := context.WithCancel(context.Background())
					sources, err := c.Sources(ctx, "ws-1", chosen, nil)
					if err != nil {
						end()
						failures <- err
						return
					}
					time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond)
					for _, s := range sources {
						if body, err := os.ReadFile(filepath.Join(c.WorkDir, s.Path)); err != nil || string(body) != cacheRows {
							failures <- fmt.Errorf("%s: %q, %v", s.Path, body, err)
						}
					}
					end()
				}
			})
		}
		wg.Wait()
		close(failures)
		for err := range failures {
			t.Error(err)
		}
		unpinned(t, c)
		cacheDirs.Lock()
		d := cacheDirs.dirs[filepath.Join(c.WorkDir, c.Dir)]
		cacheDirs.Unlock()
		d.mu.Lock()
		defer d.mu.Unlock()
		var sum int64
		for _, f := range d.files {
			sum += f.size
		}
		if files := cached(t, c); d.bytes != sum || d.bytes > c.MaxBytes || len(files) != len(d.files) {
			t.Fatalf("directory counts %d bytes, its files %d, budget %d; %d files on disk, %d known", d.bytes, sum, c.MaxBytes, len(files), len(d.files))
		}
	})
}

// waitPins waits for c's directory to hold n pins.
func waitPins(t *testing.T, c *SnapshotCache, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		cacheDirs.Lock()
		d := cacheDirs.dirs[filepath.Join(c.WorkDir, c.Dir)]
		cacheDirs.Unlock()
		pins := 0
		if d != nil {
			d.mu.Lock()
			for _, f := range d.files {
				pins += f.pins
			}
			d.mu.Unlock()
		}
		if pins == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d pins, want %d", pins, n)
		}
	}
}
