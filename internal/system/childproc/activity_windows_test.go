//go:build windows

package childproc

import (
	"os/exec"
	"testing"
	"time"
)

func TestDescendantsSeesABusyChild(t *testing.T) {
	before, ok := Descendants()
	if !ok {
		t.Fatal("descendant activity unavailable on Windows")
	}
	cmd := exec.Command("powershell", "-NoProfile", "-Command", "$x=0; $end=(Get-Date).AddSeconds(3); while((Get-Date) -lt $end){$x++}")
	if err := cmd.Start(); err != nil {
		t.Skip("no powershell:", err)
	}
	defer cmd.Process.Kill()
	time.Sleep(1500 * time.Millisecond)
	during, _ := Descendants()
	if during.Count <= before.Count || during.CPU <= before.CPU {
		t.Fatalf("busy child not seen: before %+v during %+v", before, during)
	}
	_ = cmd.Wait()
}
