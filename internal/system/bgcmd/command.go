package bgcmd

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"supercli/internal/system/childproc"
	"supercli/internal/system/cmdhistory"
)

// Spec describes a command at its start.
type Spec struct {
	Owner        string // worker id; "" = the coordinator
	Conversation string // session id of the conversation, when known
	Tool         string // ctx_execute
	Pattern      string // cmdhistory pattern (grouping key)
	Display      string // command text for people and models
}

// EventKind names a notification of a background command.
type EventKind string

const (
	EventHung           EventKind = "looks_hung"          // no output, ~0 CPU
	EventBusy           EventKind = "busy_no_output"      // high CPU, no output
	EventSlow           EventKind = "unusually_long"      // beyond its history
	EventCheckinTime    EventKind = "checkin"             // model-requested timer
	EventCheckinMatch   EventKind = "output_matched"      // model-requested pattern
	EventCeilingWarning EventKind = "ceiling_warning"     // safety ceiling ahead
	EventCeilingStop    EventKind = "ceiling_stopped"     // stopped at the ceiling
	EventOwnerEnded     EventKind = "owner_ended_stopped" // the worker run ended
	EventStopRequested  EventKind = "stopped_on_request"  // the model or the user
)

// Event is one notification for the command's owner. Text is complete,
// self-contained and meant for the model.
type Event struct {
	Kind EventKind
	Cmd  *Command
	Text string
}

// Sampler reads the CPU and memory of a process tree (tests replace it).
var Sampler = func(t *childproc.Tracker) (childproc.DescendantActivity, bool) { return t.Activity() }

// now is the clock (tests replace it).
var now = time.Now

// Command is one running ctx_execute command.
type Command struct {
	ID      string
	Spec    Spec
	Started time.Time

	tracker *childproc.Tracker

	mu         sync.Mutex
	background bool
	promotedAt time.Time
	notify     func(Event)
	kill       func()
	killReason EventKind
	outPath    string
	outFile    *os.File
	pending    []byte // output before promotion (bounded, tail kept)
	pendingCut bool
	written    int64 // total output bytes
	tail       []byte
	partial    []byte // incomplete last line (pattern check-ins)
	lastOutput time.Time
	maxQuiet   time.Duration
	samples    []cpuSample
	procs      int
	memory     uint64
	cpuKnown   bool
	alerts     map[EventKind]bool
	quietMark  time.Time // lastOutput when the silence alerts last fired
	checkins   []*checkin
	thresholds Thresholds
	stats      cmdhistory.Stats
	statsOK    bool
	stop       chan struct{}
	stopOnce   sync.Once
	// fgAlert receives the first alert of a command still in the foreground
	// (WatchForeground); watching: the watchdog goroutine runs.
	fgAlert  chan Event
	watching bool
	ended      bool
	endedAt    time.Time
	exitText   string
}

type cpuSample struct {
	at  time.Time
	cpu time.Duration
}

type checkin struct {
	id    int
	at    time.Time      // zero = pattern only
	re    *regexp.Regexp // nil = time only
	lines int
	done  bool
}

const (
	tailBytes    = 16 << 10
	pendingBytes = 8 << 20
)

var (
	regMu    sync.Mutex
	running  = map[string]*Command{}
	recent   []*Command // finished background commands (status after the end)
	seq      atomic.Int64
	checkSeq atomic.Int64
	outDir   atomic.Pointer[string]
)

const recentKeep = 64

var (
	changeMu sync.Mutex
	changeCh = make(chan struct{})
)

// Changes returns a channel closed at the next change of the set of
// background commands (a promotion or an end). UIs wait on it instead of
// polling.
func Changes() <-chan struct{} {
	changeMu.Lock()
	defer changeMu.Unlock()
	return changeCh
}

func notifyChange() {
	changeMu.Lock()
	close(changeCh)
	changeCh = make(chan struct{})
	changeMu.Unlock()
}

// OwnedBackground lists the background commands of one owner, oldest first.
func OwnedBackground(owner string) []*Command {
	var out []*Command
	for _, c := range Running() {
		if c.Spec.Owner == owner && c.Background() {
			out = append(out, c)
		}
	}
	return out
}

// SetOutputDir sets where background output files go and removes files older
// than a week from it.
func SetOutputDir(dir string) {
	if dir == "" {
		return
	}
	outDir.Store(&dir)
	go func() {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 7*24*time.Hour {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}()
}

// OutputDir is where background output files go (process_session logs
// spill under it too).
func OutputDir() string { return outputDir() }

func outputDir() string {
	if p := outDir.Load(); p != nil {
		return *p
	}
	return filepath.Join(os.TempDir(), "supercli-bg-commands")
}

// Begin registers a starting command. Every ctx_execute is registered while
// it runs (load reports list foreground commands too); only Promote starts
// the watchdog and the output file.
func Begin(spec Spec) *Command {
	var b [3]byte
	_, _ = rand.Read(b[:])
	c := &Command{
		ID:         fmt.Sprintf("bgcmd-%d-%s", seq.Add(1), hex.EncodeToString(b[:])),
		Spec:       spec,
		Started:    now(),
		tracker:    childproc.NewTracker(),
		alerts:     map[EventKind]bool{},
		stop:       make(chan struct{}),
		lastOutput: now(),
	}
	regMu.Lock()
	running[c.ID] = c
	regMu.Unlock()
	return c
}

// Get finds a running or recently finished command.
func Get(id string) *Command {
	regMu.Lock()
	defer regMu.Unlock()
	if c := running[id]; c != nil {
		return c
	}
	for _, c := range recent {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// Running lists running commands, oldest first.
func Running() []*Command {
	regMu.Lock()
	out := make([]*Command, 0, len(running))
	for _, c := range running {
		out = append(out, c)
	}
	regMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// Observer adapts c to ctxexec.LiveObserver (processes and output).
func (c *Command) Observer() Observer { return Observer{c} }

// Observer feeds a command's processes and output into its monitor.
type Observer struct{ c *Command }

// Started records a process of the command (its tree is measured).
func (o Observer) Started(pid int) { o.c.tracker.Add(pid) }

// Output records output as it is written.
func (o Observer) Output(p []byte) { o.c.output(p) }

func (c *Command) output(p []byte) {
	if len(p) == 0 {
		return
	}
	t := now()
	var fire []Event
	c.mu.Lock()
	if gap := t.Sub(c.lastOutput); gap > c.maxQuiet {
		c.maxQuiet = gap
	}
	c.lastOutput = t
	c.written += int64(len(p))
	c.tail = appendTail(c.tail, p, tailBytes)
	if c.outFile != nil {
		_, _ = c.outFile.Write(p)
	} else if !c.ended {
		c.pending = append(c.pending, p...)
		if len(c.pending) > pendingBytes {
			c.pending = append(c.pending[:0], c.pending[len(c.pending)-pendingBytes/2:]...)
			c.pendingCut = true
		}
	}
	if c.background && c.hasPatternCheckins() {
		c.partial = append(c.partial, p...)
		for {
			i := strings.IndexByte(string(c.partial), '\n')
			if i < 0 {
				break
			}
			line := strings.TrimRight(string(c.partial[:i]), "\r")
			c.partial = c.partial[i+1:]
			for _, ck := range c.checkins {
				if !ck.done && ck.re != nil && ck.re.MatchString(line) {
					ck.done = true
					fire = append(fire, Event{Kind: EventCheckinMatch, Cmd: c, Text: c.checkinTextLocked(ck, line, t)})
				}
			}
		}
		if len(c.partial) > 64<<10 {
			c.partial = c.partial[len(c.partial)-(64<<10):]
		}
	}
	notify := c.notify
	c.mu.Unlock()
	for _, ev := range fire {
		if notify != nil {
			go notify(ev)
		}
	}
}

func (c *Command) hasPatternCheckins() bool {
	for _, ck := range c.checkins {
		if !ck.done && ck.re != nil {
			return true
		}
	}
	return false
}

func appendTail(tail, p []byte, limit int) []byte {
	tail = append(tail, p...)
	if len(tail) > limit {
		tail = append(tail[:0], tail[len(tail)-limit:]...)
	}
	return tail
}

// Promote moves a running command to the background: its output so far and
// from now on goes to a file, the watchdog starts, and notify receives its
// alerts and check-ins. kill stops the command's process tree (ceiling or
// owner end only, or an explicit request by the model or the user).
func (c *Command) Promote(notify func(Event), kill func()) {
	stats, ok := cmdhistory.Lookup(c.Spec.Tool, c.Spec.Pattern)
	cfg := CurrentConfig()
	c.mu.Lock()
	if c.background || c.ended {
		c.mu.Unlock()
		return
	}
	c.background, c.promotedAt = true, now()
	c.notify, c.kill = notify, kill
	c.stats, c.statsOK = stats, ok
	c.thresholds = cfg.Derive(stats, ok)
	dir := outputDir()
	if err := os.MkdirAll(dir, 0o755); err == nil {
		path := filepath.Join(dir, c.ID+".log")
		if f, err := os.Create(path); err == nil {
			if c.pendingCut {
				_, _ = f.WriteString("[earlier output omitted]\n")
			}
			_, _ = f.Write(c.pending)
			c.outFile, c.outPath = f, path
		}
	}
	c.pending = nil
	if c.fgAlert == nil {
		c.quietMark = time.Time{}
	}
	// A foreground watch already runs (and keeps its fired alerts, so the
	// alert that moved the command here is not sent twice).
	start := !c.watching
	c.watching = true
	c.mu.Unlock()
	notifyChange()
	if start {
		go c.watch(cfg.WatchEvery)
	}
}

// WatchForeground starts the watchdog while the command still runs in the
// foreground, with the thresholds a background command gets (from its
// history, else the settings). The first alert that finds the run unusual
// (no output and ~no CPU, busy without output, far beyond its usual time)
// arrives on the returned channel, so the caller can move the command to the
// background at once instead of waiting out its foreground time. Nothing is
// sent to an owner while the command is in the foreground.
func (c *Command) WatchForeground() <-chan Event {
	stats, ok := cmdhistory.Lookup(c.Spec.Tool, c.Spec.Pattern)
	cfg := CurrentConfig()
	ch := make(chan Event, 1)
	c.mu.Lock()
	if c.background || c.ended || c.watching {
		c.mu.Unlock()
		return ch
	}
	c.stats, c.statsOK = stats, ok
	c.thresholds = cfg.Derive(stats, ok)
	c.fgAlert, c.watching = ch, true
	c.mu.Unlock()
	go c.watch(cfg.WatchEvery)
	return ch
}

// Background reports whether the command moved to the background.
func (c *Command) Background() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.background
}

// OutputPath is the file holding the complete output ("" before promotion).
func (c *Command) OutputPath() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.outPath
}

// MaxQuiet is the longest silence so far (or of the whole run once ended).
func (c *Command) MaxQuiet() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return c.maxQuiet
	}
	return max(c.maxQuiet, now().Sub(c.lastOutput))
}

// KillReason says why code stopped the command ("" when it was not).
func (c *Command) KillReason() EventKind {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.killReason
}

// Finish records the end of the command and stops its watchdog. A
// background command stays queryable (status/output) for a while.
func (c *Command) Finish(exitText string) {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		return
	}
	end := now()
	c.maxQuiet = max(c.maxQuiet, end.Sub(c.lastOutput))
	c.ended, c.endedAt, c.exitText = true, end, exitText
	if c.outFile != nil {
		_ = c.outFile.Close()
		c.outFile = nil
	}
	c.pending = nil
	bg := c.background
	c.mu.Unlock()
	c.stopOnce.Do(func() { close(c.stop) })
	regMu.Lock()
	delete(running, c.ID)
	if bg {
		recent = append(recent, c)
		if len(recent) > recentKeep {
			recent = recent[len(recent)-recentKeep:]
		}
	}
	regMu.Unlock()
	if bg {
		notifyChange()
	}
}

// Kill stops the command for reason (the model's or user's request, the
// ceiling, the end of its owner). It reports false when it was not running.
func (c *Command) Kill(reason EventKind) bool {
	c.mu.Lock()
	if c.ended || c.kill == nil {
		c.mu.Unlock()
		return false
	}
	if c.killReason == "" {
		c.killReason = reason
	}
	kill := c.kill
	c.mu.Unlock()
	kill()
	return true
}

// AddCheckin asks for a notification after a delay, at the first output line
// matching re, or whichever comes first when both are given. lines is how
// many output lines the notification carries.
func (c *Command) AddCheckin(after time.Duration, re *regexp.Regexp, lines int) (int, error) {
	if after <= 0 && re == nil {
		return 0, fmt.Errorf("give after_minutes, pattern or both")
	}
	if lines <= 0 {
		lines = 20
	}
	lines = min(lines, 200)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return 0, fmt.Errorf("%s already ended", c.ID)
	}
	if !c.background {
		return 0, fmt.Errorf("%s is not in the background", c.ID)
	}
	ck := &checkin{id: int(checkSeq.Add(1)), re: re, lines: lines}
	if after > 0 {
		ck.at = now().Add(after)
	}
	c.checkins = append(c.checkins, ck)
	return ck.id, nil
}

func (c *Command) watch(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	c.sample()
	for {
		select {
		case <-c.stop:
			return
		case <-t.C:
			c.Tick()
		}
	}
}

// sample reads the tree's CPU and memory into the history of samples.
func (c *Command) sample() {
	act, ok := Sampler(c.tracker)
	t := now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cpuKnown = ok
	if !ok {
		return
	}
	c.procs, c.memory = act.Count, act.Memory
	c.samples = append(c.samples, cpuSample{at: t, cpu: act.CPU})
	// Keep enough history for the longest window in use.
	keep := max(c.thresholds.HangQuiet, c.thresholds.BusyQuiet) + 2*time.Minute
	for len(c.samples) > 2 && t.Sub(c.samples[0].at) > keep {
		c.samples = c.samples[1:]
	}
}

// cpuShareLocked is the tree's CPU use over the last window, as a percent of
// one core; ok is false without CPU data covering the window.
func (c *Command) cpuShareLocked(window time.Duration, t time.Time) (float64, bool) {
	if !c.cpuKnown || len(c.samples) < 2 {
		return 0, false
	}
	last := c.samples[len(c.samples)-1]
	base := c.samples[0]
	for _, s := range c.samples {
		if t.Sub(s.at) >= window {
			base = s
		}
	}
	span := last.at.Sub(base.at)
	if span <= 0 {
		return 0, false
	}
	return 100 * float64(last.cpu-base.cpu) / float64(span), true
}

// coversLocked reports whether the CPU samples span enough of window to
// judge it: the whole window, or at least five minutes of it.
func (c *Command) coversLocked(window time.Duration, t time.Time) bool {
	if !c.cpuKnown || len(c.samples) < 2 {
		return false
	}
	return t.Sub(c.samples[0].at) >= min(window, 5*time.Minute)
}

// Tick runs one watchdog round (the ticker calls it; tests call it directly).
func (c *Command) Tick() {
	c.sample()
	cfg := CurrentConfig()
	t := now()
	var fire []Event
	var killCeiling bool
	c.mu.Lock()
	if c.ended || (!c.background && c.fgAlert == nil) {
		c.mu.Unlock()
		return
	}
	foreground := !c.background
	runtime := t.Sub(c.Started)
	quiet := t.Sub(c.lastOutput)
	th := c.thresholds
	if c.quietMark != c.lastOutput {
		// Output resumed since the silence alerts fired: re-arm them.
		delete(c.alerts, EventHung)
		delete(c.alerts, EventBusy)
	}
	// CPU is judged only over a window the samples cover (a command just
	// promoted has seconds of samples); where CPU cannot be measured at all,
	// silence alone is reported, saying so.
	if quiet >= th.HangQuiet && !c.alerts[EventHung] && (!c.cpuKnown || c.coversLocked(th.HangQuiet, t)) {
		share, known := c.cpuShareLocked(th.HangQuiet, t)
		if !known || share < cfg.IdleCPUPercent {
			c.alerts[EventHung], c.quietMark = true, c.lastOutput
			fire = append(fire, Event{Kind: EventHung, Cmd: c, Text: c.alertTextLocked(EventHung, t, cfg)})
		}
	}
	if quiet >= th.BusyQuiet && !c.alerts[EventBusy] && !c.alerts[EventHung] && c.coversLocked(th.BusyQuiet, t) {
		if share, known := c.cpuShareLocked(th.BusyQuiet, t); known && share >= cfg.BusyCPUPercent {
			c.alerts[EventBusy], c.quietMark = true, c.lastOutput
			fire = append(fire, Event{Kind: EventBusy, Cmd: c, Text: c.alertTextLocked(EventBusy, t, cfg)})
		}
	}
	if th.Anomaly > 0 && runtime >= th.Anomaly && !c.alerts[EventSlow] {
		c.alerts[EventSlow] = true
		fire = append(fire, Event{Kind: EventSlow, Cmd: c, Text: c.alertTextLocked(EventSlow, t, cfg)})
	}
	for _, ck := range c.checkins {
		if foreground {
			break // check-ins are set on background commands
		}
		if !ck.done && !ck.at.IsZero() && !t.Before(ck.at) {
			ck.done = true
			fire = append(fire, Event{Kind: EventCheckinTime, Cmd: c, Text: c.checkinTextLocked(ck, "", t)})
		}
	}
	if !foreground && runtime >= cfg.Ceiling-cfg.CeilingLead() && !c.alerts[EventCeilingWarning] {
		c.alerts[EventCeilingWarning] = true
		fire = append(fire, Event{Kind: EventCeilingWarning, Cmd: c, Text: c.alertTextLocked(EventCeilingWarning, t, cfg)})
	}
	if !foreground && runtime >= cfg.Ceiling && c.killReason == "" {
		killCeiling = true
	}
	notify, fg := c.notify, c.fgAlert
	c.mu.Unlock()
	for _, ev := range fire {
		if ev.Kind == EventHung || ev.Kind == EventBusy || ev.Kind == EventSlow {
			// Contention is information: a slow run on a saturated machine
			// must not read as a hang. Outside the lock (it reads others).
			ev.Text = strings.Replace(ev.Text, machinePlaceholder, MachineContext(c), 1)
		} else {
			ev.Text = strings.Replace(ev.Text, machinePlaceholder, "", 1)
		}
		if foreground {
			// The caller moves the command to the background now; the
			// alert's facts go into that answer.
			select {
			case fg <- ev:
			default:
			}
			continue
		}
		if notify != nil {
			notify(ev)
		}
	}
	if killCeiling {
		c.Kill(EventCeilingStop)
	}
}

// View is a snapshot of a command for UIs, load reports and the model.
type View struct {
	ID          string        `json:"id"`
	Owner       string        `json:"owner,omitempty"`
	Pattern     string        `json:"pattern"`
	Display     string        `json:"command"`
	Background  bool          `json:"background"`
	StartedMS   int64         `json:"started_ms"`
	Runtime     time.Duration `json:"-"`
	Usual       time.Duration `json:"-"` // median of past runs; 0 = unknown
	P90         time.Duration `json:"-"`
	Runs        int           `json:"runs,omitempty"`
	UsualMS     int64         `json:"usual_ms,omitempty"`
	CPUPercent  float64       `json:"cpu_percent"` // recent share of one core; <0 unknown
	Memory      uint64        `json:"memory,omitempty"`
	Procs       int           `json:"procs,omitempty"`
	Quiet       time.Duration `json:"-"`
	LastLine    string        `json:"last_line,omitempty"`
	OutputPath  string        `json:"output_path,omitempty"`
	Ended       bool          `json:"ended,omitempty"`
	ExitText    string        `json:"exit,omitempty"`
	OutputBytes int64         `json:"output_bytes"`
}

// View returns the command's current facts. CPU comes from the watchdog's
// samples (background) or one fresh reading (foreground, at most every 2 s).
func (c *Command) View() View {
	c.mu.Lock()
	needSample := !c.ended && (len(c.samples) == 0 || now().Sub(c.samples[len(c.samples)-1].at) > 2*time.Second)
	c.mu.Unlock()
	if needSample {
		c.sample()
	}
	if !c.Background() {
		c.ensureStats()
	}
	t := now()
	c.mu.Lock()
	defer c.mu.Unlock()
	end := t
	if c.ended {
		end = c.endedAt
	}
	v := View{
		ID: c.ID, Owner: c.Spec.Owner, Pattern: c.Spec.Pattern, Display: c.Spec.Display,
		Background: c.background, StartedMS: c.Started.UnixMilli(), Runtime: end.Sub(c.Started),
		CPUPercent: -1, Memory: c.memory, Procs: c.procs, Quiet: end.Sub(c.lastOutput),
		LastLine: lastLine(c.tail), OutputPath: c.outPath, Ended: c.ended, ExitText: c.exitText,
		OutputBytes: c.written,
	}
	if c.statsOK && c.stats.Count > 0 {
		v.Usual, v.P90, v.Runs, v.UsualMS = c.stats.Median, c.stats.P90, c.stats.Count, c.stats.Median.Milliseconds()
	}
	if share, ok := c.cpuShareLocked(time.Minute, t); ok {
		v.CPUPercent = share
	}
	return v
}

func (c *Command) ensureStats() {
	c.mu.Lock()
	have := c.statsOK || c.stats.Count > 0
	c.mu.Unlock()
	if have {
		return
	}
	stats, ok := cmdhistory.Lookup(c.Spec.Tool, c.Spec.Pattern)
	c.mu.Lock()
	c.stats, c.statsOK = stats, ok
	c.mu.Unlock()
}

// Tail returns up to n last lines of output.
func (c *Command) Tail(n int) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return lastLines(c.tail, n)
}

func lastLines(tail []byte, n int) string {
	s := strings.ToValidUTF8(string(tail), "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i, l := range lines {
		if j := strings.LastIndexByte(l, '\r'); j >= 0 {
			lines[i] = l[j+1:]
		}
	}
	return strings.Join(lines, "\n")
}

func lastLine(tail []byte) string {
	l := strings.TrimSpace(lastLines(tail, 1))
	if len(l) > 160 {
		cut := len(l) - 160
		for cut < len(l) && !utf8.RuneStart(l[cut]) {
			cut++
		}
		l = "..." + l[cut:]
	}
	return l
}
