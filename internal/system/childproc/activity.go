package childproc

import "time"

// DescendantActivity is a cheap fingerprint of the work this process's child
// processes are doing: their summed CPU time and how many there are. Two
// readings that differ mean some child ran (or started or ended) between
// them. ok is false where it cannot be measured.
type DescendantActivity struct {
	CPU   time.Duration
	Count int
}

// Descendants reads the activity of every descendant of this process.
func Descendants() (DescendantActivity, bool) { return descendantActivity() }
