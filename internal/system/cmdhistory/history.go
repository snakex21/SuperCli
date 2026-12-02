package cmdhistory

import (
	"context"
	"sort"
	"sync"
	"time"
)

// Status values of a recorded call. Only StatusOK and StatusFailed are
// complete runs: a timed-out, cancelled or killed run says nothing about how
// long the command needs, so the statistics leave it out.
const (
	StatusOK       = "ok"       // finished, exit 0 / no error
	StatusFailed   = "failed"   // finished with a nonzero exit or a tool error
	StatusTimeout  = "timeout"  // stopped by a time limit
	StatusCanceled = "canceled" // the caller stopped it
	StatusKilled   = "killed"   // stopped by the model, the user or the safety ceiling
)

// Record is one finished tool call.
type Record struct {
	SessionID string
	WorkerID  string
	Tool      string
	Kind      string // the loop's tool kind (command, mutation, discovery, ...)
	Pattern   string // normalized command (CommandPattern); "" for non-commands
	Started   time.Time
	Ended     time.Time
	Status    string
	ExitCode  *int
	// MaxQuiet is the longest stretch without output (commands only; 0 when
	// not measured). It lets the hang check learn how silent a command is
	// normally (a linker phase, a test suite's setup).
	MaxQuiet   time.Duration
	Background bool // the call continued in the background
}

// Duration is the call's wall-clock time.
func (r Record) Duration() time.Duration { return r.Ended.Sub(r.Started) }

// Sample is one complete past run of a pattern.
type Sample struct {
	Duration time.Duration
	MaxQuiet time.Duration // 0 = not measured
}

// Store persists records (sessions.db, table tool_call_timings).
type Store interface {
	InsertToolTimings(ctx context.Context, records []Record) error
	// ToolTimingSamples returns up to limit most recent complete runs.
	ToolTimingSamples(ctx context.Context, tool, pattern string, limit int) ([]Sample, error)
}

// Stats summarizes the recent complete runs of one pattern.
type Stats struct {
	Count  int
	Median time.Duration
	P90    time.Duration
	// QuietCount runs measured their longest silence; QuietP90 is its p90.
	QuietCount int
	QuietP90   time.Duration
}

// sampleWindow: the newest runs only, so a project that got faster (or a
// machine that got slower) is reflected within a day of work.
const sampleWindow = 50

// statsTTL: stats change only when a run of the same pattern ends; a short
// cache keeps a watchdog tick from querying SQLite.
const statsTTL = time.Minute

type cachedStats struct {
	stats Stats
	ok    bool
	at    time.Time
}

var (
	mu      sync.Mutex
	store   Store
	queue   chan Record
	flushed chan chan struct{}
	cache   = map[string]cachedStats{}
	now     = time.Now
)

// Attach makes store the destination of records and the source of stats.
// Attaching again replaces the store (a second engine reopening the same
// database). A nil store detaches.
func Attach(s Store) {
	mu.Lock()
	defer mu.Unlock()
	store = s
	cache = map[string]cachedStats{}
	if s != nil && queue == nil {
		queue = make(chan Record, 1024)
		flushed = make(chan chan struct{})
		go writer(queue, flushed)
	}
}

// Add queues a record for writing. It never blocks the tool call: a full
// queue (a stuck disk) drops the record.
func Add(r Record) {
	mu.Lock()
	q, s := queue, store
	if s != nil && r.Pattern != "" {
		delete(cache, r.Tool+"\x00"+r.Pattern)
	}
	mu.Unlock()
	if q == nil || s == nil || r.Tool == "" {
		return
	}
	select {
	case q <- r:
	default:
	}
}

// Flush waits until queued records are written (tests, shutdown).
func Flush() {
	mu.Lock()
	f := flushed
	mu.Unlock()
	if f == nil {
		return
	}
	done := make(chan struct{})
	select {
	case f <- done:
		<-done
	case <-time.After(5 * time.Second):
	}
}

func writer(q chan Record, flush chan chan struct{}) {
	batch := make([]Record, 0, 64)
	write := func() {
		if len(batch) == 0 {
			return
		}
		mu.Lock()
		s := store
		mu.Unlock()
		if s != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.InsertToolTimings(ctx, batch)
			cancel()
		}
		batch = batch[:0]
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case r := <-q:
			batch = append(batch, r)
			if len(batch) >= 64 {
				write()
			}
		case <-tick.C:
			write()
		case done := <-flush:
			for drained := false; !drained; {
				select {
				case r := <-q:
					batch = append(batch, r)
				default:
					drained = true
				}
			}
			write()
			close(done)
		}
	}
}

// Lookup returns the stats of a pattern's recent complete runs; ok is false
// when there is no store or no run.
func Lookup(tool, pattern string) (Stats, bool) {
	if pattern == "" {
		return Stats{}, false
	}
	key := tool + "\x00" + pattern
	mu.Lock()
	s := store
	if c, hit := cache[key]; hit && now().Sub(c.at) < statsTTL {
		mu.Unlock()
		return c.stats, c.ok
	}
	mu.Unlock()
	if s == nil {
		return Stats{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	samples, err := s.ToolTimingSamples(ctx, tool, pattern, sampleWindow)
	cancel()
	if err != nil {
		return Stats{}, false
	}
	stats := Summarize(samples)
	ok := stats.Count > 0
	mu.Lock()
	cache[key] = cachedStats{stats: stats, ok: ok, at: now()}
	mu.Unlock()
	return stats, ok
}

// Summarize computes the median and p90 of samples.
func Summarize(samples []Sample) Stats {
	var d, q []time.Duration
	for _, s := range samples {
		d = append(d, s.Duration)
		if s.MaxQuiet > 0 {
			q = append(q, s.MaxQuiet)
		}
	}
	st := Stats{Count: len(d), QuietCount: len(q)}
	st.Median = Quantile(d, 0.5)
	st.P90 = Quantile(d, 0.9)
	st.QuietP90 = Quantile(q, 0.9)
	return st
}

// Quantile is the nearest-rank quantile (0 for no values).
func Quantile(values []time.Duration, p float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	v := append([]time.Duration(nil), values...)
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	rank := int(p*float64(len(v))+0.999999) - 1
	if rank < 0 {
		rank = 0
	}
	if rank >= len(v) {
		rank = len(v) - 1
	}
	return v[rank]
}
