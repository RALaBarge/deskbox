package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openSQLite(t *testing.T, path string) *SQLiteStore {
	t.Helper()
	s, err := NewSQLiteStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func waitDone(t *testing.T, q *Queue, id string) *Job {
	t.Helper()
	j, err := q.WaitForTerminal(context.Background(), id, time.Now().Add(15*time.Second))
	if err != nil || j == nil || !j.Status.isTerminal() {
		t.Fatalf("job %s did not finish: %v %v", id, j, err)
	}
	return j
}

// TestResumeAfterRestart is the crash-resume promise: jobs left queued or
// running in the store by a previous process are re-enqueued by Resume and
// run to completion; finished jobs are not run again.
func TestResumeAfterRestart(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "desk.db")
	tools := testTools(t)
	echo := tools["echo"]

	// First lifetime: queue never started, so submitted jobs stay queued.
	store1 := openSQLite(t, dbPath)
	q1 := NewQueue(1, store1)
	NewDesk(tools, q1, t.TempDir(), &Settings{}, false, false)
	queued, err := q1.Submit(echo, map[string]any{}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	running, err := q1.Submit(echo, map[string]any{}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	running.Status = StatusRunning // a crash mid-run leaves this behind
	if err := store1.Update(running); err != nil {
		t.Fatal(err)
	}
	finished, err := q1.Submit(echo, map[string]any{}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	finished.Status, finished.Finished = StatusDone, &now
	if err := store1.Update(finished); err != nil {
		t.Fatal(err)
	}
	inc, err := store1.LoadIncomplete()
	if err != nil || len(inc) != 2 {
		t.Fatalf("LoadIncomplete: %v %v", inc, err)
	}
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	// Second lifetime: reopen, resume, run.
	store2 := openSQLite(t, dbPath)
	defer store2.Close()
	q2 := NewQueue(2, store2)
	NewDesk(tools, q2, t.TempDir(), &Settings{}, false, false)
	n, err := q2.Resume()
	if err != nil || n != 2 {
		t.Fatalf("Resume = %d, %v; want 2", n, err)
	}
	q2.Start()
	defer q2.Stop()
	for _, id := range []string{queued.ID, running.ID} {
		if j := waitDone(t, q2, id); j.Status != StatusDone {
			t.Errorf("resumed job %s ended %s: %s", id, j.Status, j.Error)
		}
	}
	if j, ok, _ := q2.Get(finished.ID); !ok || j.Attempt != 0 {
		t.Errorf("an already-finished job must not be rerun: %+v", j)
	}

	// With no store, Resume is a no-op.
	if n, err := NewQueue(1, nil).Resume(); n != 0 || err != nil {
		t.Errorf("storeless Resume = %d, %v", n, err)
	}
}

// TestInboxAndBatchListings runs the same assertions against the SQLite
// store and the in-memory fallback, so both ListTerminalUnacked and
// ListByBatch agree.
func TestInboxAndBatchListings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store func(t *testing.T) JobStore
	}{
		{"sqlite", func(t *testing.T) JobStore {
			s := openSQLite(t, filepath.Join(t.TempDir(), "d.db"))
			t.Cleanup(func() { s.Close() })
			return s
		}},
		{"memory", func(t *testing.T) JobStore { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := NewQueue(2, tc.store(t))
			NewDesk(testTools(t), q, t.TempDir(), &Settings{}, false, false)
			q.Start()
			defer q.Stop()
			echo := q.desk.tools["echo"]

			batchID, jobs, err := q.SubmitBatch(echo, []map[string]any{{}, {}, {}}, nil)
			if err != nil || len(jobs) != 3 {
				t.Fatal(batchID, jobs, err)
			}
			solo, err := q.Submit(echo, map[string]any{}, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, j := range jobs {
				waitDone(t, q, j.ID)
			}
			waitDone(t, q, solo.ID)

			in, err := q.ListByBatch(batchID)
			if err != nil || len(in) != 3 {
				t.Fatalf("ListByBatch: %v %v", in, err)
			}
			for i := 1; i < len(in); i++ {
				if in[i].Created.Before(in[i-1].Created) {
					t.Errorf("batch not in submission order")
				}
			}
			if none, _ := q.ListByBatch("batch-none"); len(none) != 0 {
				t.Errorf("unknown batch: %v", none)
			}

			inbox, err := q.ListTerminalUnacked(50)
			if err != nil || len(inbox) != 4 {
				t.Fatalf("inbox: %d %v", len(inbox), err)
			}
			for i := 1; i < len(inbox); i++ {
				if jobSortTime(inbox[i]).After(jobSortTime(inbox[i-1])) {
					t.Errorf("inbox not most-recent-first")
				}
			}
			if two, _ := q.ListTerminalUnacked(2); len(two) != 2 {
				t.Errorf("limit not honoured: %d", len(two))
			}
			if _, err := q.Ack(solo.ID); err != nil {
				t.Fatal(err)
			}
			if inbox, _ = q.ListTerminalUnacked(50); len(inbox) != 3 {
				t.Errorf("after ack: %d", len(inbox))
			}

			got, err := q.WaitForAnyTerminal(context.Background(), time.Now().Add(time.Second))
			if err != nil || len(got) == 0 {
				t.Errorf("WaitForAnyTerminal: %v %v", got, err)
			}
			for _, j := range inbox {
				q.Ack(j.ID)
			}
			start := time.Now()
			got, err = q.WaitForAnyTerminal(context.Background(), time.Now().Add(150*time.Millisecond))
			if err != nil || len(got) != 0 || time.Since(start) < 100*time.Millisecond {
				t.Errorf("empty inbox should wait out the deadline: %v %v %v", got, err, time.Since(start))
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if got, err = q.WaitForAnyTerminal(ctx, time.Now().Add(time.Minute)); err != nil || len(got) != 0 {
				t.Errorf("canceled ctx: %v %v", got, err)
			}

			st := q.Stats()
			if st["done"].(int) != 4 || st["workers"].(int) != 2 || len(st["recent"].([]map[string]any)) != 4 {
				t.Errorf("Stats: %v", st)
			}
		})
	}
}

func TestStatsKeepsOnlyTenRecent(t *testing.T) {
	q := NewQueue(1, nil)
	for i := 0; i < 15; i++ {
		id := newJobID()
		q.jobs[id] = &Job{ID: id, Status: StatusQueued, Created: time.Now().Add(time.Duration(i) * time.Second)}
	}
	st := q.Stats()
	if st["queued"].(int) != 15 || len(st["recent"].([]map[string]any)) != 10 {
		t.Errorf("Stats: %v", st)
	}
}

func TestSQLiteIdempotencyAndErrors(t *testing.T) {
	s := openSQLite(t, filepath.Join(t.TempDir(), "d.db"))
	defer s.Close()
	q := NewQueue(1, s)
	NewDesk(testTools(t), q, t.TempDir(), &Settings{}, false, false)
	echo := q.desk.tools["echo"]
	a, err := q.Submit(echo, map[string]any{}, nil, "key1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := q.Submit(echo, map[string]any{}, nil, "key1")
	if err != nil || b.ID != a.ID {
		t.Fatalf("same idempotency key must return the same job: %v %v %v", a.ID, b, err)
	}
	if _, err := NewSQLiteStore(filepath.Join(t.TempDir(), "no", "such", "dir", "d.db")); err == nil {
		t.Error("opening a database in a missing directory must fail")
	}
}

func TestJobSortTime(t *testing.T) {
	created := time.Unix(100, 0)
	fin := time.Unix(200, 0)
	if got := jobSortTime(&Job{Created: created}); !got.Equal(created) {
		t.Errorf("unfinished job sorts by Created, got %v", got)
	}
	if got := jobSortTime(&Job{Created: created, Finished: &fin}); !got.Equal(fin) {
		t.Errorf("finished job sorts by Finished, got %v", got)
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	cfg, err := LoadConfig(filepath.Join(dir, "missing.yaml"))
	if err != nil || cfg == nil || cfg.Store.Kind != "" {
		t.Fatalf("a missing file is a zero config: %+v %v", cfg, err)
	}
	p := filepath.Join(dir, "deskbox.yaml")
	writeFile(t, p, "store:\n  kind: postgres\n  sqlite:\n    path: /x/y.db\n")
	if cfg, err = LoadConfig(p); err != nil || cfg.Store.Kind != "postgres" || cfg.Store.SQLite.Path != "/x/y.db" {
		t.Fatalf("parse: %+v %v", cfg, err)
	}
	writeFile(t, p, "store: [unclosed")
	if _, err = LoadConfig(p); err == nil {
		t.Error("invalid YAML must be an error")
	}
	if _, err = LoadConfig(dir); err == nil {
		t.Error("an unreadable path (a directory) must be an error, not treated as missing")
	}
}

func TestLoadDotenv(t *testing.T) {
	dir := t.TempDir()
	// t.Setenv registers restoration; unsetting right after leaves the
	// variable absent for the test and restored (unset) at the end.
	for _, k := range []string{"DB_T_NEW", "DB_T_QUOTED", "DB_T_SINGLE", "DB_T_SPACED"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Setenv("DB_T_EXISTING", "from-env")

	p := filepath.Join(dir, ".env")
	writeFile(t, p, "# comment\n\nDB_T_NEW=one\nDB_T_QUOTED=\"two words\"\nDB_T_SINGLE='x'\n"+
		"  DB_T_SPACED = spaced  \nnot a pair\nDB_T_EXISTING=from-file\n")
	if err := loadDotenv(p); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"DB_T_NEW": "one", "DB_T_QUOTED": "two words", "DB_T_SINGLE": "x",
		"DB_T_SPACED": "spaced", "DB_T_EXISTING": "from-env",
	} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if err := loadDotenv(filepath.Join(dir, "absent")); err != nil {
		t.Errorf("a missing .env is not an error: %v", err)
	}
	if err := loadDotenv(dir); err == nil {
		t.Error("an unreadable .env must be an error")
	}
}

func TestLoadSettings(t *testing.T) {
	keys := []string{"DESKBOX_AUTH_ENABLED", "DESKBOX_AUTH_TOKEN", "DESKBOX_STRICT",
		"DESKBOX_JOB_MEMORY_MAX", "DESKBOX_JOB_TASKS_MAX", "DESKBOX_STORE",
		"DESKBOX_SQLITE_PATH", "DESKBOX_POSTGRES_DSN"}
	clear := func(t *testing.T) {
		for _, k := range keys {
			t.Setenv(k, "")
		}
	}

	clear(t)
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.AuthEnabled || s.Strict || s.JobMemoryMax != "512M" || s.JobTasksMax != 64 || s.StoreKind != "" {
		t.Errorf("defaults: %+v", s)
	}

	clear(t)
	t.Setenv("DESKBOX_AUTH_ENABLED", "true")
	t.Setenv("DESKBOX_AUTH_TOKEN", "tok")
	t.Setenv("DESKBOX_STRICT", "1")
	t.Setenv("DESKBOX_JOB_MEMORY_MAX", "1G")
	t.Setenv("DESKBOX_JOB_TASKS_MAX", "8")
	t.Setenv("DESKBOX_STORE", "memory")
	t.Setenv("DESKBOX_SQLITE_PATH", "/p.db")
	t.Setenv("DESKBOX_POSTGRES_DSN", "dsn")
	if s, err = LoadSettings(); err != nil {
		t.Fatal(err)
	}
	if !s.AuthEnabled || s.AuthToken != "tok" || !s.Strict || s.JobMemoryMax != "1G" ||
		s.JobTasksMax != 8 || s.StoreKind != "memory" || s.SQLitePath != "/p.db" || s.PostgresDSN != "dsn" {
		t.Errorf("explicit: %+v", s)
	}

	for k, v := range map[string]string{
		"DESKBOX_AUTH_ENABLED": "maybe", "DESKBOX_STRICT": "perhaps",
		"DESKBOX_JOB_TASKS_MAX": "0",
	} {
		clear(t)
		t.Setenv(k, v)
		if _, err := LoadSettings(); err == nil {
			t.Errorf("%s=%q must be rejected", k, v)
		}
	}
	clear(t)
	t.Setenv("DESKBOX_JOB_TASKS_MAX", "lots")
	if _, err := LoadSettings(); err == nil {
		t.Error("non-numeric tasks max must be rejected")
	}
}

func TestSmallHelpers(t *testing.T) {
	if plural(1, "dependency", "dependencies") != "dependency" || plural(0, "a", "b") != "b" || plural(2, "a", "b") != "b" {
		t.Error("plural")
	}

	old := commit
	defer func() { commit = old }()
	commit = ""
	if v := versionString(); v != "deskbox agent-desk "+version {
		t.Errorf("versionString: %q", v)
	}
	commit = "abc123"
	if v := versionString(); !strings.HasSuffix(v, "(abc123)") {
		t.Errorf("versionString with commit: %q", v)
	}

	t.Setenv("HOME", "/home/test")
	if got := defaultDataDir(); got != "/home/test/.local/share/deskbox" {
		t.Errorf("defaultDataDir: %q", got)
	}
	t.Setenv("HOME", "")
	if got := defaultDataDir(); got != filepath.Join(os.TempDir(), "deskbox-data") {
		t.Errorf("defaultDataDir without HOME: %q", got)
	}
}

func TestPreflightFormatting(t *testing.T) {
	deps := []Dependency{
		{Tool: "a", Kind: "interpreter", Name: "sh", Path: "/bin/sh", Status: PreflightOK},
		{Tool: "a", Kind: "command", Name: "gone", Status: PreflightMissing, Detail: "not found"},
		{Tool: "b", Kind: "command", Name: "tool", Path: "/opt/tool", Status: PreflightOutside,
			Detail: strings.Repeat("word ", 40)},
	}
	probs := PreflightProblems(deps)
	if len(probs) != 2 || probs[0].Name != "gone" || probs[1].Name != "tool" {
		t.Errorf("PreflightProblems: %v", probs)
	}
	if len(PreflightProblems(deps[:1])) != 0 {
		t.Error("clean deps have no problems")
	}

	out := FormatPreflight(deps, true)
	for _, want := range []string{"a\n", "b\n", "ok   interpreter", "FAIL command", "NOT FOUND"} {
		if !strings.Contains(out, want) {
			t.Errorf("sandboxed output missing %q:\n%s", want, out)
		}
	}
	// Outside the sandbox roots is only a warning when there is no sandbox.
	if out := FormatPreflight(deps, false); !strings.Contains(out, "warn command") {
		t.Errorf("unsandboxed output should warn:\n%s", out)
	}

	wrapped := wrapDetail(strings.Repeat("word ", 40), 20, "  ")
	for i, line := range strings.Split(wrapped, "\n") {
		if len(strings.TrimSpace(line)) > 20 {
			t.Errorf("line %d too long: %q", i, line)
		}
		if i > 0 && !strings.HasPrefix(line, "  ") {
			t.Errorf("line %d not indented: %q", i, line)
		}
	}
	if wrapDetail("", 20, "  ") != "" || wrapDetail("short", 20, "  ") != "short" {
		t.Error("wrapDetail edge cases")
	}
	if got := wrapDetail("averyveryverylongwordthatdoesnotfit x", 10, ""); got != "averyveryverylongwordthatdoesnotfit\nx" {
		t.Errorf("an over-long word gets its own line: %q", got)
	}
}
