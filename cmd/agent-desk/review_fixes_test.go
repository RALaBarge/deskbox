package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// loadScriptTool writes a one-script tool with the given tcs.yaml execution
// line and returns it with a fresh data dir.
func loadScriptTool(t *testing.T, execution, script string) (*Tool, string) {
	t.Helper()
	dir := t.TempDir()
	toolDir := filepath.Join(dir, "tools", "t")
	if err := os.MkdirAll(toolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(toolDir, "tcs.yaml"), "name: t\ninput: {type: object}\noutput: {schema: {type: object}}\n"+
		"allowed_side_effects: {files: [], network: false}\nexecution: "+execution+"\n")
	writeFile(t, filepath.Join(toolDir, "run.sh"), script)
	if err := os.Chmod(filepath.Join(toolDir, "run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	tools, err := LoadTools(filepath.Join(dir, "tools"))
	if err != nil || tools["t"] == nil {
		t.Fatalf("tool did not load: %v", err)
	}
	return tools["t"], filepath.Join(dir, "data")
}

func TestValidatorEnumAppliesToEveryType(t *testing.T) {
	sch := Schema{"type": "integer", "enum": []any{443.0}}
	if got := Validate(sch, 22.0); len(got) == 0 {
		t.Fatal("an integer outside the enum must be refused")
	}
	if got := Validate(sch, 443.0); len(got) != 0 {
		t.Fatalf("an integer inside the enum must pass, got %v", got)
	}
}

func TestValidatorAppliesConstraintsWithoutType(t *testing.T) {
	sch := Schema{"required": []any{"api_key"}}
	if got := Validate(sch, map[string]any{}); len(got) == 0 {
		t.Fatal("a type-less schema with required must still require the property")
	}
	if got := Validate(sch, map[string]any{"api_key": "x"}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	if got := Validate(Schema{"minLength": 3.0}, "ab"); len(got) == 0 {
		t.Fatal("a type-less minLength must apply to a string")
	}
}

func TestFinishNeverOverwritesACancel(t *testing.T) {
	q := NewQueue(1, nil)
	job := &Job{ID: "job-cancel-race", Status: StatusCanceled}
	q.jobs[job.ID] = job
	q.finish(job, map[string]any{"ok": true}, nil)
	if job.Status != StatusCanceled || job.Result != nil {
		t.Fatalf("a result landing after Cancel must not resurrect the job, got %v %v", job.Status, job.Result)
	}
}

func TestMaxRetriesMeansRetriesNotAttempts(t *testing.T) {
	// A tool that always fails: max_retries 1 is one first run plus one retry.
	tool, data := loadScriptTool(t, "{mode: queued, max_retries: 1, timeout_ms: 5000}", "#!/bin/sh\nexit 1\n")
	q := NewQueue(1, nil)
	NewDesk(map[string]*Tool{"t": tool}, q, data, &Settings{JobMemoryMax: "512M", JobTasksMax: 64}, false, false)
	q.Start()
	defer q.Stop()
	job, err := q.Submit(tool, map[string]any{}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if j, _, _ := q.Get(job.ID); j != nil && j.Status.isTerminal() {
			if j.Attempt != 2 {
				t.Fatalf("max_retries 1 must run the tool twice, ran it %d time(s)", j.Attempt)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("job did not finish")
}

func TestAnAttemptStartsWithEmptyWorkspace(t *testing.T) {
	tool, data := strictTool(t)
	d := strictDesk(t, data, false, false)
	out := filepath.Join(data, "jobs", "job-stale", "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(out, "stale.json"), `{"from":"an earlier attempt"}`)
	if _, err := d.Execute(context.Background(), tool, &Job{ID: "job-stale", Tool: tool.Name}, map[string]any{}); err != nil {
		t.Fatalf("a leftover from an earlier attempt must not fail this one: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(out, "stale.json")); err == nil {
		t.Fatal("the earlier attempt's file survived into the new attempt")
	}
	if fi, err := os.Stat(filepath.Join(data, "jobs", "job-stale", "in")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("job directories must be private, got %v %v", fi, err)
	}
}

func TestTimeoutKillsTheWholeProcessGroup(t *testing.T) {
	// Run unsandboxed (no bwrap on PATH): under bwrap the PID namespace already
	// kills every descendant, so only the bare-host path needs the group kill.
	bin := t.TempDir()
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	if err := os.Symlink(sleepPath, filepath.Join(bin, "sleep")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	pidfile := filepath.Join(t.TempDir(), "pid")
	tool, data := loadScriptTool(t, "{mode: queued, max_retries: 0, timeout_ms: 500}",
		"#!/bin/sh\nsleep 60 &\necho $! > "+pidfile+"\nwait\n")
	d := strictDesk(t, data, false, false)
	d.tools = map[string]*Tool{"t": tool}
	start := time.Now()
	if _, err := d.Execute(context.Background(), tool, &Job{ID: "job-pg", Tool: "t"}, map[string]any{}); err == nil {
		t.Fatal("expected the timeout to fail the job")
	}
	if time.Since(start) > 8*time.Second {
		t.Fatalf("Execute blocked %v on a pipe a grandchild holds open", time.Since(start))
	}
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	time.Sleep(200 * time.Millisecond)
	if syscall.Kill(pid, 0) == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("grandchild %d outlived its job", pid)
	}
}

func TestReadRegularNoFollowRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	writeFile(t, secret, "hunter2")
	link := filepath.Join(dir, "result.json")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	if b, err := readRegularNoFollow(link, 1024); err == nil {
		t.Fatalf("a symlink must not be read, got %q", b)
	}
	writeFile(t, filepath.Join(dir, "real.json"), `{"a":1}`)
	if b, err := readRegularNoFollow(filepath.Join(dir, "real.json"), 1024); err != nil || string(b) != `{"a":1}` {
		t.Fatalf("a regular file must read: %q %v", b, err)
	}
}

func TestAuditReportsAnUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0000 directory")
	}
	out := t.TempDir()
	hidden := filepath.Join(out, "hidden")
	if err := os.Mkdir(hidden, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(hidden, "evil"), "x")
	if err := os.Chmod(hidden, 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(hidden, 0o700)
	var found bool
	for _, v := range auditOutDir(out, nil) {
		if strings.Contains(v, "hidden") && strings.Contains(v, "unreadable") {
			found = true
		}
	}
	if !found {
		t.Fatal("a directory the audit cannot read must be reported, not skipped")
	}
}
