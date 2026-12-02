package bgcmd

import (
	"fmt"
	"strings"
	"time"

	"supercli/internal/system/sysload"
)

// machinePlaceholder marks where an alert gets the machine-load facts,
// filled in after the command's lock is released.
const machinePlaceholder = "\x00machine\x00"

// Dur formats a duration for people and models (12m30s, 1h05m, 45s).
func Dur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	switch {
	case d >= time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	case d >= time.Minute:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

func (c *Command) usualLocked() string {
	if !c.statsOK || c.stats.Count == 0 {
		return "no earlier complete runs of this command"
	}
	return fmt.Sprintf("usual ~%s (median of %d runs, p90 %s)", Dur(c.stats.Median), c.stats.Count, Dur(c.stats.P90))
}

func (c *Command) cpuFactLocked(window time.Duration, t time.Time) string {
	share, ok := c.cpuShareLocked(window, t)
	if !ok {
		return "CPU of its processes: not measurable here"
	}
	mem := ""
	if c.memory > 0 {
		mem = fmt.Sprintf(", %d MB", c.memory>>20)
	}
	return fmt.Sprintf("CPU of its process tree: %.1f%% of one core over the last %s (%d processes%s)", share, Dur(window), c.procs, mem)
}

func (c *Command) alertTextLocked(kind EventKind, t time.Time, cfg Config) string {
	runtime, quiet := t.Sub(c.Started), t.Sub(c.lastOutput)
	th := c.thresholds
	var facts []string
	facts = append(facts, fmt.Sprintf("running %s; %s", Dur(runtime), c.usualLocked()))
	source := "default setting"
	if th.FromHistory {
		source = fmt.Sprintf("%.3gx the p90 of its longest silences in past runs", cfg.QuietFactor)
	}
	var note string
	switch kind {
	case EventHung:
		facts = append(facts, fmt.Sprintf("no output for %s (threshold %s, %s)", Dur(quiet), Dur(th.HangQuiet), source))
		facts = append(facts, c.cpuFactLocked(th.HangQuiet, t))
		note = "It may wait for input, a lock, the network or another process, or be deadlocked. "
	case EventBusy:
		facts = append(facts, fmt.Sprintf("no output for %s (threshold %s, %s)", Dur(quiet), Dur(th.BusyQuiet), source))
		facts = append(facts, c.cpuFactLocked(th.BusyQuiet, t))
		note = "It is computing but prints nothing: maybe a long silent step, maybe an endless loop. "
	case EventSlow:
		ratio := float64(runtime) / float64(max(c.stats.Median, time.Second))
		facts = append(facts, fmt.Sprintf("%.1fx its usual time (alert threshold %s = max(%.3gx median, p90))", ratio, Dur(th.Anomaly), cfg.AnomalyFactor))
		facts = append(facts, fmt.Sprintf("last output %s ago", Dur(quiet)))
		facts = append(facts, c.cpuFactLocked(time.Minute*5, t))
	case EventCeilingWarning:
		left := cfg.Ceiling - runtime
		return fmt.Sprintf("<background-command-alert>\n<id>%s</id>\n<kind>%s</kind>\n<command>%s</command>\n<facts>running %s; %s</facts>\n"+
			"<note>It will be stopped at the safety ceiling (bg_command_max_hours, %s) in %s unless it ends first. If it really needs longer, the user can raise that setting.</note>\n"+
			"<last-output>\n%s\n</last-output>\n</background-command-alert>",
			c.ID, kind, c.Spec.Display, Dur(runtime), c.usualLocked(), Dur(cfg.Ceiling), Dur(max(left, 0)), lastLines(c.tail, 10))
	}
	note += "SuperCli has not stopped it and will not. Decide: keep waiting (continue other work or end your response; the result arrives as a notification), " +
		"look closer (command_monitor action=status or output), or stop it (command_monitor action=kill). Do not start it again while it runs."
	return fmt.Sprintf("<background-command-alert>\n<id>%s</id>\n<kind>%s</kind>\n<command>%s</command>\n<facts>\n- %s%s\n</facts>\n<last-output>\n%s\n</last-output>\n<note>%s</note>\n</background-command-alert>",
		c.ID, kind, c.Spec.Display, strings.Join(facts, "\n- "), machinePlaceholder, lastLines(c.tail, 15), note)
}

func (c *Command) checkinTextLocked(ck *checkin, matched string, t time.Time) string {
	reason := "the timer you set"
	if ck.re != nil && matched != "" {
		reason = fmt.Sprintf("output matched /%s/: %s", ck.re.String(), strings.TrimSpace(matched))
	}
	return fmt.Sprintf("<background-command-checkin>\n<id>%s</id>\n<status>running</status>\n<reason>%s</reason>\n<command>%s</command>\n"+
		"<facts>running %s; %s; last output %s ago; %d bytes of output so far</facts>\n<last-output>\n%s\n</last-output>\n</background-command-checkin>",
		c.ID, reason, c.Spec.Display, Dur(t.Sub(c.Started)), c.usualLocked(), Dur(t.Sub(c.lastOutput)), c.written, lastLines(c.tail, ck.lines))
}

// MachineContext is a line of machine-load facts for an alert about self:
// overall CPU and memory and the other commands running now.
func MachineContext(self *Command) string {
	snap := sysload.Read()
	var others []string
	var otherCPU float64
	for _, o := range Running() {
		if o == self {
			continue
		}
		v := o.View()
		if v.CPUPercent > 0 {
			otherCPU += v.CPUPercent
		}
		if len(others) < 6 {
			others = append(others, CommandFact(v))
		}
	}
	line := "\n- machine: " + snap.Line()
	if n := len(Running()) - 1; n > 0 {
		line += fmt.Sprintf("; %d other command(s) running using %.1f cores: %s", n, otherCPU/100, strings.Join(others, "; "))
	}
	return line
}

// CommandFact is one command in a load report: owner, pattern, runtime vs
// usual, CPU cores and memory.
func CommandFact(v View) string {
	owner := v.Owner
	if owner == "" {
		owner = "coordinator"
	}
	s := fmt.Sprintf("%s %s %s", owner, v.Pattern, Dur(v.Runtime))
	if v.Usual > 0 {
		s += fmt.Sprintf(" (usual ~%s)", Dur(v.Usual))
	}
	if v.CPUPercent >= 0 {
		s += fmt.Sprintf(" %.1f cores", v.CPUPercent/100)
	}
	if v.Memory > 0 {
		s += fmt.Sprintf(" %d MB", v.Memory>>20)
	}
	if v.Background {
		s += " [background]"
	}
	return s
}

// LoadReport is the machine snapshot plus every running command grouped by
// owner, for the coordinator's wake context (short) and command_monitor
// action=load (full).
func LoadReport(short bool) string {
	snap := sysload.Read()
	cmds := Running()
	var b strings.Builder
	b.WriteString(snap.Line())
	if len(cmds) == 0 {
		b.WriteString("; no commands running")
		return b.String()
	}
	var heavy float64
	views := make([]View, 0, len(cmds))
	for _, c := range cmds {
		v := c.View()
		views = append(views, v)
		if v.CPUPercent > 0 {
			heavy += v.CPUPercent
		}
	}
	fmt.Fprintf(&b, "; %d command(s) running using %.1f cores", len(views), heavy/100)
	if short {
		var parts []string
		for i, v := range views {
			if i == 5 {
				parts = append(parts, fmt.Sprintf("+%d more", len(views)-5))
				break
			}
			parts = append(parts, CommandFact(v))
		}
		b.WriteString(": " + strings.Join(parts, "; "))
		return b.String()
	}
	if len(snap.PerCore) > 0 {
		b.WriteString("\nper core %:")
		for _, p := range snap.PerCore {
			fmt.Fprintf(&b, " %.0f", p)
		}
	}
	for _, v := range views {
		b.WriteString("\n- " + v.ID + " " + CommandFact(v))
		if v.LastLine != "" {
			b.WriteString(" | last: " + v.LastLine)
		}
	}
	return b.String()
}
