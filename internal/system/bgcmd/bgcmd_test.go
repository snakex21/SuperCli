package bgcmd

import (
	"context"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"supercli/internal/system/childproc"
	"supercli/internal/system/cmdhistory"
	"supercli/internal/system/sysload"
)

// fakeProcs is a process tree whose CPU time the test advances.
type fakeProcs struct {
	mu  sync.Mutex
	cpu time.Duration
}

func (f *fakeProcs) add(d time.Duration) { f.mu.Lock(); f.cpu += d; f.mu.Unlock() }

// clock is a manual clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type recorder struct {
	mu     sync.Mutex
	events []Event
	kills  int
}

func (r *recorder) notify(ev Event) { r.mu.Lock(); r.events = append(r.events, ev); r.mu.Unlock() }
func (r *recorder) kill()           { r.mu.Lock(); r.kills++; r.mu.Unlock() }
func (r *recorder) kinds() []EventKind {
	r.mu.Lock()
	defer r.mu.Unlock()
	var k []EventKind
	for _, e := range r.events {
		k = append(k, e.Kind)
	}
	return k
}
func (r *recorder) find(kind EventKind) *Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.events {
		if r.events[i].Kind == kind {
			return &r.events[i]
		}
	}
	return nil
}

// fakeHistory is a cmdhistory store with fixed samples per pattern.
type fakeHistory map[string][]cmdhistory.Sample

func (fakeHistory) InsertToolTimings(context.Context, []cmdhistory.Record) error { return nil }
func (h fakeHistory) ToolTimingSamples(_ context.Context, _, pattern string, _ int) ([]cmdhistory.Sample, error) {
	return h[pattern], nil
}

// setup installs a manual clock, a fake process tree, a fixed machine load
// and a very long watch period (the test drives Tick itself).
func setup(t *testing.T, cfg Config) (*clock, *fakeProcs) {
	t.Helper()
	clk := &clock{t: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
	procs := &fakeProcs{}
	savedNow, savedSampler := now, Sampler
	now = clk.now
	Sampler = func(*childproc.Tracker) (childproc.DescendantActivity, bool) {
		procs.mu.Lock()
		defer procs.mu.Unlock()
		return childproc.DescendantActivity{CPU: procs.cpu, Count: 3, Memory: 512 << 20}, true
	}
	cfg.WatchEvery = time.Hour
	SetConfig(cfg)
	SetOutputDir(t.TempDir())
	sysload.SetProvider(sysload.Fixed{Cores: 16, CPUPercent: 100, SaturatedCores: 16, MemUsed: 40 << 30, MemTotal: 64 << 30, DiskBusy: -1})
	cmdhistory.Attach(nil)
	t.Cleanup(func() {
		now, Sampler = savedNow, savedSampler
		SetConfig(Config{})
		sysload.SetProvider(nil)
		cmdhistory.Attach(nil)
		for _, c := range Running() {
			c.Finish("test end")
		}
	})
	return clk, procs
}

// step advances the clock by d in watch-sized ticks, letting the process
// tree use cpuShare percent of one core.
func step(c *Command, clk *clock, procs *fakeProcs, d time.Duration, cpuShare float64) {
	const tick = 15 * time.Second
	for spent := time.Duration(0); spent < d; spent += tick {
		clk.advance(tick)
		procs.add(time.Duration(cpuShare / 100 * float64(tick)))
		c.Tick()
	}
}

// A hung process (no output, no CPU) produces one factual alert with the
// last output lines, and nothing kills it.
func TestHungCommandAlertsAndIsNotKilled(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "server.py", Display: "python server.py"})
	c.Observer().Output([]byte("listening on :8080\nwaiting for lock...\n"))
	rec := &recorder{}
	c.Promote(rec.notify, rec.kill)
	step(c, clk, procs, 9*time.Minute, 0)
	if len(rec.kinds()) != 0 {
		t.Fatalf("alert before the threshold: %v", rec.kinds())
	}
	step(c, clk, procs, 2*time.Minute, 0)
	ev := rec.find(EventHung)
	if ev == nil {
		t.Fatalf("no hang alert: %v", rec.kinds())
	}
	for _, want := range []string{"looks_hung", "no output for", "0.0% of one core", "waiting for lock", "has not stopped it", "command_monitor"} {
		if !strings.Contains(ev.Text, want) {
			t.Fatalf("alert lacks %q:\n%s", want, ev.Text)
		}
	}
	step(c, clk, procs, 30*time.Minute, 0)
	if n := len(rec.kinds()); n != 1 || rec.kills != 0 {
		t.Fatalf("events %v kills %d: one alert per silence, never a kill", rec.kinds(), rec.kills)
	}
	// Output resumes, then stops again: the alert re-arms.
	c.Observer().Output([]byte("got lock\n"))
	step(c, clk, procs, 11*time.Minute, 0)
	if n := len(rec.kinds()); n != 2 {
		t.Fatalf("events %v", rec.kinds())
	}
}

// A long but healthy command (quiet output, steady CPU, within its history)
// produces no alert and no model call at all.
func TestQuietBusyCommandWithinHistoryStaysSilent(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	cmdhistory.Attach(fakeHistory{"zig build": samples(10, 20*time.Minute, 5*time.Minute)})
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "zig build", Display: "zig build"})
	rec := &recorder{}
	c.Promote(rec.notify, rec.kill)
	for i := 0; i < 18; i++ { // 18 minutes, a line every minute, 4 cores busy
		step(c, clk, procs, time.Minute, 400)
		c.Observer().Output([]byte("[42/90] compiling\n"))
	}
	if k := rec.kinds(); len(k) != 0 {
		t.Fatalf("a healthy build woke its owner: %v", k)
	}
}

func samples(n int, d, quiet time.Duration) []cmdhistory.Sample {
	var s []cmdhistory.Sample
	for i := 0; i < n; i++ {
		s = append(s, cmdhistory.Sample{Duration: d, MaxQuiet: quiet})
	}
	return s
}

// The anomaly alert fires from history (k x median), carries runtime vs the
// usual time and the machine's contention, and fires once.
func TestAnomalyAlertFromHistoryWithContention(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	cmdhistory.Attach(fakeHistory{"check.py gui-build": samples(8, 10*time.Minute, time.Minute)})
	other := Begin(Spec{Owner: "worker-7", Tool: "ctx_execute", Pattern: "zig build bench", Display: "zig build bench"})
	defer other.Finish("")
	c := Begin(Spec{Owner: "worker-565", Tool: "ctx_execute", Pattern: "check.py gui-build", Display: "python check.py gui-build"})
	rec := &recorder{}
	c.Promote(rec.notify, rec.kill)
	for i := 0; i < 19; i++ {
		step(c, clk, procs, time.Minute, 100)
		c.Observer().Output([]byte("step\n"))
	}
	if rec.find(EventSlow) != nil {
		t.Fatal("anomaly before 2x the median")
	}
	step(c, clk, procs, 2*time.Minute, 100)
	ev := rec.find(EventSlow)
	if ev == nil {
		t.Fatalf("no anomaly alert: %v", rec.kinds())
	}
	for _, want := range []string{"usual ~10m00s", "8 runs", "x its usual time", "CPU 100% (16 threads, 16 saturated)", "1 other command(s)", "worker-7 zig build bench"} {
		if !strings.Contains(ev.Text, want) {
			t.Fatalf("anomaly alert lacks %q:\n%s", want, ev.Text)
		}
	}
	step(c, clk, procs, 30*time.Minute, 100)
	n := 0
	for _, k := range rec.kinds() {
		if k == EventSlow {
			n++
		}
	}
	if n != 1 || rec.kills != 0 {
		t.Fatalf("anomaly alerts %d kills %d", n, rec.kills)
	}
}

// Without enough history there is no anomaly alert at all.
func TestNoAnomalyWithoutEnoughHistory(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	cmdhistory.Attach(fakeHistory{"x": samples(2, time.Minute, time.Second)})
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "x", Display: "x"})
	rec := &recorder{}
	c.Promote(rec.notify, rec.kill)
	for i := 0; i < 30; i++ {
		step(c, clk, procs, time.Minute, 100)
		c.Observer().Output([]byte("."))
	}
	if rec.find(EventSlow) != nil {
		t.Fatal("anomaly from 2 runs")
	}
}

// CPU-bound with no output for long: "busy without output", not "hung".
func TestBusyWithoutOutputAlert(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "spin", Display: "spin"})
	rec := &recorder{}
	c.Promote(rec.notify, rec.kill)
	step(c, clk, procs, 31*time.Minute, 100)
	if rec.find(EventHung) != nil {
		t.Fatal("a busy process reported as hung")
	}
	ev := rec.find(EventBusy)
	if ev == nil || !strings.Contains(ev.Text, "100.0% of one core") {
		t.Fatalf("busy alert: %v", rec.kinds())
	}
}

// History shortens the silence threshold: a command that is normally never
// silent for more than 30 s is reported after max(3 x 30 s, 2 min).
func TestSilenceThresholdDerivedFromHistory(t *testing.T) {
	cfg := DefaultConfig()
	th := cfg.Derive(cmdhistory.Summarize(samples(6, 5*time.Minute, 30*time.Second)), true)
	if !th.FromHistory || th.HangQuiet != 2*time.Minute {
		t.Fatalf("thresholds %+v", th)
	}
	th = cfg.Derive(cmdhistory.Summarize(samples(6, 5*time.Minute, 4*time.Minute)), true)
	if th.HangQuiet != 12*time.Minute || th.Anomaly != 10*time.Minute {
		t.Fatalf("thresholds %+v", th)
	}
	if th := cfg.Derive(cmdhistory.Stats{}, false); th.FromHistory || th.HangQuiet != cfg.HangQuiet || th.Anomaly != 0 {
		t.Fatalf("defaults %+v", th)
	}
}

// Model-chosen check-ins: one by time, one by output pattern; each fires once.
func TestCheckinByTimeAndByPattern(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "go test", Display: "go test ./..."})
	rec := &recorder{}
	if _, err := c.AddCheckin(time.Minute, nil, 5); err == nil {
		t.Fatal("check-in on a foreground command")
	}
	c.Promote(rec.notify, rec.kill)
	if _, err := c.AddCheckin(5*time.Minute, nil, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddCheckin(0, regexp.MustCompile(`^--- FAIL`), 10); err != nil {
		t.Fatal(err)
	}
	c.Observer().Output([]byte("=== RUN TestA\nok a\n"))
	step(c, clk, procs, 4*time.Minute, 100)
	if len(rec.kinds()) != 0 {
		t.Fatalf("early check-in: %v", rec.kinds())
	}
	step(c, clk, procs, time.Minute, 100)
	if ev := rec.find(EventCheckinTime); ev == nil || !strings.Contains(ev.Text, "ok a") {
		t.Fatalf("timer check-in: %v", rec.kinds())
	}
	c.Observer().Output([]byte("=== RUN TestB\n--- FAIL: TestB (0.01s)\n"))
	deadline := time.Now().Add(2 * time.Second)
	for rec.find(EventCheckinMatch) == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	ev := rec.find(EventCheckinMatch)
	if ev == nil || !strings.Contains(ev.Text, "--- FAIL: TestB") {
		t.Fatalf("pattern check-in: %v", rec.kinds())
	}
	c.Observer().Output([]byte("--- FAIL: TestC\n"))
	step(c, clk, procs, 10*time.Minute, 100)
	time.Sleep(20 * time.Millisecond)
	if n := len(rec.kinds()); n != 2 {
		t.Fatalf("check-ins fire once each: %v", rec.kinds())
	}
}

// The safety ceiling warns before it stops the command, then stops it once.
func TestCeilingWarnsBeforeKilling(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Ceiling = time.Hour
	clk, procs := setup(t, cfg)
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "endless", Display: "endless"})
	rec := &recorder{}
	c.Promote(rec.notify, rec.kill)
	for i := 0; i < 53; i++ {
		step(c, clk, procs, time.Minute, 100)
		c.Observer().Output([]byte("tick\n"))
	}
	if rec.find(EventCeilingWarning) != nil || rec.kills != 0 {
		t.Fatal("warned too early")
	}
	for i := 0; i < 3; i++ {
		step(c, clk, procs, time.Minute, 100)
		c.Observer().Output([]byte("tick\n"))
	}
	ev := rec.find(EventCeilingWarning)
	if ev == nil || rec.kills != 0 || !strings.Contains(ev.Text, "bg_command_max_hours") {
		t.Fatalf("no warning before the stop: %v kills=%d", rec.kinds(), rec.kills)
	}
	for i := 0; i < 6; i++ {
		step(c, clk, procs, time.Minute, 100)
		c.Observer().Output([]byte("tick\n"))
	}
	if rec.kills != 1 || c.KillReason() != EventCeilingStop {
		t.Fatalf("kills=%d reason=%q", rec.kills, c.KillReason())
	}
}

// Output before and after the promotion lands in the output file.
func TestOutputFileHoldsTheWholeOutput(t *testing.T) {
	setup(t, DefaultConfig())
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "x", Display: "x"})
	c.Observer().Output([]byte("before\n"))
	c.Promote(func(Event) {}, func() {})
	c.Observer().Output([]byte("after\n"))
	path := c.OutputPath()
	c.Finish("exit 0")
	data, err := readFile(path)
	if err != nil || data != "before\nafter\n" {
		t.Fatalf("output file %q: %q %v", path, data, err)
	}
	if Get(c.ID) == nil {
		t.Fatal("a finished background command must stay queryable")
	}
}

// Load report: machine facts plus every command with owner and usual time.
func TestLoadReportListsCommandsPerWorker(t *testing.T) {
	setup(t, DefaultConfig())
	cmdhistory.Attach(fakeHistory{"zig build": samples(5, 14*time.Minute, time.Minute)})
	a := Begin(Spec{Owner: "worker-565", Tool: "ctx_execute", Pattern: "zig build", Display: "zig build"})
	b := Begin(Spec{Owner: "", Tool: "ctx_execute", Pattern: "go test", Display: "go test"})
	defer a.Finish("")
	defer b.Finish("")
	short := LoadReport(true)
	for _, want := range []string{"CPU 100% (16 threads, 16 saturated)", "RAM 40.0/64.0 GB", "2 command(s) running", "worker-565 zig build", "(usual ~14m00s)", "coordinator go test"} {
		if !strings.Contains(short, want) {
			t.Fatalf("load line lacks %q: %s", want, short)
		}
	}
}

func readFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	return string(data), err
}

// A command that was silent in the foreground for a long time is not judged
// on its first seconds of CPU samples after moving to the background.
func TestNoHangVerdictOnSecondsOfSamples(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "x", Display: "x"})
	clk.advance(30 * time.Minute) // silent foreground wait
	rec := &recorder{}
	c.Promote(rec.notify, rec.kill)
	step(c, clk, procs, time.Minute, 0)
	if len(rec.kinds()) != 0 {
		t.Fatalf("verdict on a minute of samples: %v", rec.kinds())
	}
	step(c, clk, procs, 5*time.Minute, 0)
	if rec.find(EventHung) == nil {
		t.Fatalf("no hang alert once five minutes were sampled: %v", rec.kinds())
	}
}

// The watchdog covers a command from its start, not only after the
// foreground wait (30 min by default): with the same thresholds, the first
// alert of a foreground run arrives on WatchForeground's channel (the caller
// moves it to the background then), nothing goes to an owner, and the same
// alert is not sent again after the promotion.
func TestForegroundWatchReportsAnUnusualRunAtOnce(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "server.py", Display: "python server.py"})
	c.Observer().Output([]byte("waiting for lock...\n"))
	unusual := c.WatchForeground()
	step(c, clk, procs, 9*time.Minute, 0)
	select {
	case ev := <-unusual:
		t.Fatalf("alert before the threshold: %s", ev.Kind)
	default:
	}
	step(c, clk, procs, 2*time.Minute, 0)
	var ev Event
	select {
	case ev = <-unusual:
	default:
		t.Fatal("no alert for a hung foreground command")
	}
	if ev.Kind != EventHung || !strings.Contains(ev.Text, "waiting for lock") || strings.Contains(ev.Text, machinePlaceholder) {
		t.Fatalf("alert = %s:\n%s", ev.Kind, ev.Text)
	}
	rec := &recorder{}
	c.Promote(rec.notify, rec.kill)
	step(c, clk, procs, 5*time.Minute, 0)
	if len(rec.kinds()) != 0 || rec.kills != 0 {
		t.Fatalf("after the promotion: events %v kills %d", rec.kinds(), rec.kills)
	}
	// Output resumes, then stops again: the owner hears the next silence.
	c.Observer().Output([]byte("got lock\n"))
	step(c, clk, procs, 11*time.Minute, 0)
	if k := rec.kinds(); len(k) != 1 || k[0] != EventHung {
		t.Fatalf("events %v", k)
	}
}

// A foreground run far beyond its own history (busy, printing) is reported
// as unusual long before the foreground wait ends.
func TestForegroundWatchReportsARunBeyondItsHistory(t *testing.T) {
	clk, procs := setup(t, DefaultConfig())
	cmdhistory.Attach(fakeHistory{"check.py gui-build": samples(8, 10*time.Minute, time.Minute)})
	c := Begin(Spec{Tool: "ctx_execute", Pattern: "check.py gui-build", Display: "python check.py gui-build"})
	unusual := c.WatchForeground()
	for i := 0; i < 19; i++ {
		step(c, clk, procs, time.Minute, 100)
		c.Observer().Output([]byte("step\n"))
	}
	select {
	case ev := <-unusual:
		t.Fatalf("alert within 2x the median: %s", ev.Kind)
	default:
	}
	step(c, clk, procs, 2*time.Minute, 100)
	select {
	case ev := <-unusual:
		if ev.Kind != EventSlow || !strings.Contains(ev.Text, "x its usual time") {
			t.Fatalf("alert = %s:\n%s", ev.Kind, ev.Text)
		}
	default:
		t.Fatal("no alert for a run beyond its history")
	}
	// A command that ends in the foreground stops its watch.
	c.Finish("exit 0")
	c.Tick()
}
