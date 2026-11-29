package files

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Files anywhere: editing a file in another folder (a sibling project, the
// temp folder) works without a prompt; deleting a system folder, the home
// folder or the whole project is still refused.
func TestFileToolsWorkOutsideTheWorkspace(t *testing.T) {
	filesAnywhere(t)
	root := t.TempDir()
	home := filepath.Join(root, "project")
	sibling := filepath.Join(root, "other-project", "notes.txt")
	for _, dir := range []string{home, filepath.Dir(sibling)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := NewWriteFile(home).Spec()
	args, _ := json.Marshal(map[string]string{"path": sibling, "content": "from another project\n"})
	if write.Approval != nil {
		if req, _ := write.Approval(context.Background(), args); req != nil {
			t.Fatalf("writing outside the workspace asked: %+v", req)
		}
	}
	if res, _ := write.Fn(context.Background(), args); res.Err != nil {
		t.Fatalf("write outside the workspace refused: %v", res.Err)
	}
	if got, _ := os.ReadFile(sibling); string(got) != "from another project\n" {
		t.Fatalf("file = %q", got)
	}
	temp := filepath.Join(os.TempDir(), "supercli-anywhere-"+filepath.Base(root)+".txt")
	t.Cleanup(func() { os.Remove(temp) })
	args, _ = json.Marshal(map[string]string{"path": temp, "content": "x"})
	if res, _ := write.Fn(context.Background(), args); res.Err != nil {
		t.Fatalf("write to the temp folder refused: %v", res.Err)
	}
	trash := NewTrash(home).Spec()
	args, _ = json.Marshal(map[string]string{"path": sibling})
	if trash.Approval != nil {
		if req, _ := trash.Approval(context.Background(), args); req != nil {
			t.Fatalf("trashing outside the workspace asked: %+v", req)
		}
	}
	if res, _ := trash.Fn(context.Background(), args); res.Err != nil {
		t.Fatalf("trash outside the workspace refused: %v", res.Err)
	}
}

func TestCatastrophicDeletesStayBlocked(t *testing.T) {
	filesAnywhere(t)
	home := t.TempDir()
	userHome, _ := os.UserHomeDir()
	targets := []string{home} // the whole project
	if userHome != "" {
		targets = append(targets, userHome, filepath.Join(userHome, "Documents"))
	}
	if runtime.GOOS == "windows" {
		targets = append(targets, `C:\Windows\System32\drivers`, `C:\Windows`, `C:\Users`)
	}
	for _, target := range targets {
		// CI homes may lack Documents: only an existing target must survive.
		_, statErr := os.Stat(target)
		existed := statErr == nil
		args, _ := json.Marshal(map[string]string{"path": target})
		res, _ := NewTrash(home).Spec().Fn(context.Background(), args)
		if res.Err == nil {
			t.Fatalf("deleting %s was not refused", target)
		}
		if !strings.Contains(res.Err.Error(), "refused") && !strings.Contains(res.Err.Error(), "denied") {
			t.Fatalf("deleting %s: unexpected error %v", target, res.Err)
		}
		if _, err := os.Stat(target); existed && err != nil {
			t.Fatalf("%s is gone: %v", target, err)
		}
	}
	args, _ := json.Marshal(map[string]string{"src": filepath.Join(home, ".git"), "dest": filepath.Join(home, "git-away")})
	_ = os.MkdirAll(filepath.Join(home, ".git"), 0o755)
	if res, _ := NewMove(home).Spec().Fn(context.Background(), args); res.Err == nil {
		t.Fatal("moving the project's .git away was not refused")
	}
}
