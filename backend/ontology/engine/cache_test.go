package engine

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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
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
// bytes unpacked, keeping maxBytes of unused files too, whose clock moves a
// second each reading.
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
		KeepBytes: maxBytes, Now: func() time.Time { return testNow.Add(time.Duration(clock.Add(1)) * time.Second) }}, snapshots, tables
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

	t.Run("forgets the file of the source named to download it afresh", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 2, 300)
		sources, end := use(t, c, tables)
		c.Forget(sources, sources[1].ID)
		end()
		unpinned(t, c)
		if files := cached(t, c); len(files) != 1 || !files[filepath.Base(sources[0].Path)] {
			t.Fatalf("cache %v; only the named source's file goes", files)
		}
		_, end = use(t, c, tables)
		end()
		if b.opens.Load() != 3 || len(cached(t, c)) != 2 {
			t.Fatalf("%d opens, cache %v", b.opens.Load(), cached(t, c))
		}
		c.Forget(sources, "src_unknown") // a source the call didn't send: nothing to forget
		if len(cached(t, c)) != 2 {
			t.Fatalf("cache %v", cached(t, c))
		}
	})

	// One slot's agent failing on a file never fails another slot that
	// shares it: the other reads on, opened or not, and the next attempt
	// downloads a fresh copy, which replaces it whole.
	t.Run("a forgotten file stays for the attempts that hold it", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 1, 300)
		held, endHeld := use(t, c, tables)
		failed, endFailed := use(t, c, tables)
		c.Forget(failed, failed[0].ID)
		endFailed()
		if body, err := os.ReadFile(filepath.Join(c.WorkDir, held[0].Path)); err != nil || string(body) != cacheRows {
			t.Fatalf("the holder's file: %q, %v", body, err)
		}
		_, endNext := use(t, c, tables)
		if b.opens.Load() != 2 {
			t.Fatalf("%d opens; the next attempt downloads afresh", b.opens.Load())
		}
		endHeld()
		endNext()
		d := cacheDir0(c)
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			d.mu.Lock()
			known, bytes := len(d.files), d.bytes
			d.mu.Unlock()
			files := cached(t, c)
			if len(files) == 1 && known == 1 && bytes == int64(len(cacheRows)) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("cache %v, %d known, %d bytes; the fresh copy stays, counted once", files, known, bytes)
			}
		}
	})

	// Evicting the fresh copy that replaced a forgotten file leaves the path
	// to the forgotten file's holders, and the last of them removes it.
	t.Run("evicting a fresh copy keeps a forgotten file for its holders", func(t *testing.T) {
		c, _, tables := newCacheFixture(t, 1, int64(len(cacheRows)))
		held, endHeld := use(t, c, tables)
		failed, endFailed := use(t, c, tables)
		c.Forget(failed, failed[0].ID)
		endFailed()
		_, endNext := use(t, c, tables)
		endNext()
		d := cacheDir0(c)
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			d.mu.Lock()
			known := len(d.files)
			d.mu.Unlock()
			if known == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the fresh copy, over the budget and pinned by none, was never evicted")
			}
		}
		if body, err := os.ReadFile(filepath.Join(c.WorkDir, held[0].Path)); err != nil || string(body) != cacheRows {
			t.Fatalf("the holder's file after the eviction: %q, %v", body, err)
		}
		endHeld()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			d.mu.Lock()
			held, bytes := len(d.held), d.bytes
			d.mu.Unlock()
			if len(cached(t, c)) == 0 && held == 0 && bytes == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("cache %v, %d held, %d bytes; the last holder removes the file", cached(t, c), held, bytes)
			}
		}
	})

	// Forgetting a fresh copy no call pins leaves the path to an earlier
	// forgotten copy's holders, as eviction does.
	t.Run("forgetting a fresh copy keeps a forgotten file for its holders", func(t *testing.T) {
		c, _, tables := newCacheFixture(t, 1, 1<<20)
		held, endHeld := use(t, c, tables)
		failed, endFailed := use(t, c, tables)
		c.Forget(failed, failed[0].ID)
		endFailed()
		fresh, endFresh := use(t, c, tables)
		endFresh()
		d := cacheDir0(c)
		name := filepath.Base(fresh[0].Path)
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			d.mu.Lock()
			f := d.files[name]
			unpinned := f != nil && f.pins == 0
			d.mu.Unlock()
			if unpinned {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the fresh copy is still pinned")
			}
		}
		c.Forget(fresh, fresh[0].ID)
		if body, err := os.ReadFile(filepath.Join(c.WorkDir, held[0].Path)); err != nil || string(body) != cacheRows {
			t.Fatalf("the holder's file after forgetting the fresh copy: %q, %v", body, err)
		}
		endHeld()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			d.mu.Lock()
			held, bytes := len(d.held), d.bytes
			d.mu.Unlock()
			if len(cached(t, c)) == 0 && held == 0 && bytes == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("cache %v, %d held, %d bytes; the last holder removes the file", cached(t, c), held, bytes)
			}
		}
	})

	// A forgotten file let go of while a fresh copy downloads is removed
	// when that download fails: nothing counts it, so nothing else would.
	t.Run("a forgotten file goes when its fresh download fails", func(t *testing.T) {
		c, b, tables := newCacheFixture(t, 1, 300)
		held, endHeld := use(t, c, tables)
		c.Forget(held, held[0].ID)
		b.open = make(chan struct{})
		b.fail.Store(1)
		failed := make(chan error, 1)
		go func() {
			_, err := c.Sources(context.Background(), "ws-1", tables, nil)
			failed <- err
		}()
		d := cacheDir0(c)
		for deadline := time.Now().Add(5 * time.Second); b.now.Load() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the fresh download never started")
			}
		}
		endHeld()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			d.mu.Lock()
			held := len(d.held)
			d.mu.Unlock()
			if held == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the forgotten file is still held")
			}
		}
		if files := cached(t, c); len(files) != 1 {
			t.Fatalf("cache %v; the forgotten file stays while its fresh copy downloads", files)
		}
		close(b.open)
		if err := <-failed; err == nil {
			t.Fatal("the download passed")
		}
		d.mu.Lock()
		known, bytes := len(d.files), d.bytes
		d.mu.Unlock()
		if files := cached(t, c); len(files) != 0 || known != 0 || bytes != 0 {
			t.Fatalf("cache %v, %d known, %d bytes; nothing is left uncounted", files, known, bytes)
		}
	})

	// Every sync writes its tables' snapshots under new keys: the ones they
	// replace go once the unused files pass KeepBytes, however much more one
	// attempt may use.
	t.Run("keeps only KeepBytes of files no attempt uses", func(t *testing.T) {
		c, _, tables := newCacheFixture(t, 8, 1500)
		c.KeepBytes = 300
		for i := range tables {
			_, end := use(t, c, tables[i:i+1])
			end()
			unpinned(t, c)
			if files := cached(t, c); len(files) > 2 {
				t.Fatalf("after t%d the cache holds %v; 300 bytes keep two", i, files)
			}
		}
		_, end := use(t, c, tables[:4]) // 600 bytes: within MaxBytes, past KeepBytes while held
		if files := cached(t, c); len(files) != 4 {
			t.Fatalf("cache %v; a live attempt's files stay whatever KeepBytes", files)
		}
		end()
		unpinned(t, c)
		if files := cached(t, c); len(files) != 2 {
			t.Fatalf("cache %v once let go of", files)
		}
		c.KeepBytes = 0
		_, end = use(t, c, tables[:1])
		end()
		unpinned(t, c)
		if files := cached(t, c); len(files) != 0 {
			t.Fatalf("cache %v; 0 keeps nothing unused", files)
		}
	})

	// A call whose context ends while it pins (the worker stopping, a lost
	// lease) leaves no pin behind, nor a name it took to download: either
	// would keep a file, or a wait, for good.
	t.Run("a call whose context ends leaves no pin or download behind", func(t *testing.T) {
		c, _, tables := newCacheFixture(t, 2, 300)
		_, end := use(t, c, tables[:1])
		end()
		unpinned(t, c)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.Sources(ctx, "ws-1", tables, nil); err == nil {
			t.Fatal("a call on an ended context succeeded")
		}
		unpinned(t, c)
		// Waiting on a download that fails as the waiter's context ends: it
		// may find either first, and must take no pin after its release.
		for range 50 {
			c, b, tables := newCacheFixture(t, 1, 300)
			b.open = make(chan struct{})
			b.fail.Store(1)
			fetchCtx, endFetch := context.WithCancel(context.Background())
			fetching := make(chan error, 1)
			go func() {
				_, err := c.Sources(fetchCtx, "ws-1", tables, nil)
				fetching <- err
			}()
			ctx, cancel := context.WithCancel(context.Background())
			waiting := make(chan error, 1)
			go func() {
				_, err := c.Sources(ctx, "ws-1", tables, nil)
				waiting <- err
			}()
			waitPins(t, c, 2)
			cancel()
			close(b.open)
			<-fetching
			<-waiting
			endFetch()
			unpinned(t, c)
			d := cacheDir0(c)
			d.mu.Lock()
			for name, f := range d.files {
				if !f.ready() {
					t.Errorf("%s is left downloading", name)
				}
			}
			d.mu.Unlock()
		}
	})

	t.Run("a pinned snapshot that is gone fails for good", func(t *testing.T) {
		c, _, tables := newCacheFixture(t, 1, 300)
		_, _, err := c.Pinned(context.Background(), "ws-1", tables, nil,
			nil, []model.FoundryLoadSource{{ConnectorID: "conn-1", Table: "t0", S3Key: "swept.jsonl.gz"}}, nil)
		if f := asFailure(t, err); !f.Permanent || !strings.Contains(f.Message, "synced again and are gone") {
			t.Fatalf("failure %+v", f)
		}
		// It names the table the pin held, for a caller to say which data is gone.
		var missing *MissingSnapshotError
		if !errors.As(err, &missing) || missing.Key != "swept.jsonl.gz" || missing.ConnectorID != "conn-1" || missing.ConnectorName != "Stripe" ||
			missing.Table != "t0" || !errors.Is(err, snapshot.ErrMissing) {
			t.Fatalf("missing = %+v, err %v", missing, err)
		}
		if got := missing.Error(); !strings.Contains(got, "Stripe / t0") {
			t.Fatalf("error = %q", got)
		}
	})
	// A snapshot no pin names (the newest, swept under a fresh read) says its key.
	t.Run("a missing snapshot no pin names says its key", func(t *testing.T) {
		e := &MissingSnapshotError{Key: "k.jsonl.gz", Err: snapshot.ErrMissing}
		if got := e.Error(); !strings.Contains(got, "k.jsonl.gz") || !errors.Is(e, snapshot.ErrMissing) {
			t.Fatalf("error = %q", got)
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

// cacheDir0 is c's directory's state.
func cacheDir0(c *SnapshotCache) *cacheDir {
	cacheDirs.Lock()
	defer cacheDirs.Unlock()
	return cacheDirs.dirs[filepath.Join(c.WorkDir, c.Dir)]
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

// A retry that cannot read one of its pinned tables says which.
func TestPinnedReadFailureNamesTable(t *testing.T) {
	cache, snapshots, tables := newCacheFixture(t, 2, 1<<20)
	ctx := context.Background()
	_, pins, err := cache.Pinned(ctx, "ws-1", tables, nil, nil, nil, func([]model.FoundryLoadSource) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	cache.WorkDir = t.TempDir() // the retry's worker holds no copy
	if _, _, err = cache.Pinned(ctx, "ws-1", tables[:1], nil, nil, pins[:1], nil); err != nil {
		t.Fatal(err)
	}
	snapshots.fail.Store(1) // only the second table's download is left
	_, _, err = cache.Pinned(ctx, "ws-1", tables, nil, nil, pins, nil)
	var failure *drafting.Failure
	if !errors.As(err, &failure) || failure.Permanent {
		t.Fatalf("err = %v, want a retryable failure", err)
	}
	want := "could not read the synced data of " + strconv.Quote(TableDisplayName("Stripe", "t1")) + "; Helix will retry"
	if failure.Message != want {
		t.Fatalf("message = %q, want %q", failure.Message, want)
	}
}
