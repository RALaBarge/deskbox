package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mkTool writes a tool folder under root. yamlExtra is appended to a minimal
// contract; script is the body of run.sh.
func mkTool(t *testing.T, root, name, yamlExtra, script string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "tcs.yaml"), "name: "+name+`
summary: test tool
output: {schema: {type: object}}
allowed_side_effects: {files: [], network: false}
execution: {mode: queued, max_retries: 0, timeout_ms: 20000}
`+yamlExtra)
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// testTools is the fixed set the HTTP tests run against. No bubblewrap or
// systemd-run is involved: the Desk is built with both reported absent, the
// same way strict_test.go does.
func testTools(t *testing.T) map[string]*Tool {
	t.Helper()
	root := filepath.Join(t.TempDir(), "tools")
	mkTool(t, root, "echo", "", `echo '{"ok":true}'`)
	mkTool(t, root, "fail", "", `echo boom >&2; exit 1`)
	mkTool(t, root, "slow", "", `exec sleep 30`)
	mkTool(t, root, "needs-name", `input: {type: object, required: [name], properties: {name: {type: string}}}`,
		`echo '{"ok":true}'`)
	mkTool(t, root, "writer", `sandbox: {out: [result.json]}`, `echo '{"wrote":true}' > out/result.json`)
	tools, err := LoadTools(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 5 {
		t.Fatalf("expected 5 tools, loaded %d", len(tools))
	}
	return tools
}

// newMux registers the same routes main() does. main builds its mux inline,
// so the table is repeated here; TestMuxMatchesMain keeps them honest.
func newMux(d *Desk) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", d.handleStatus)
	mux.HandleFunc("GET /tools", d.handleListTools)
	mux.HandleFunc("GET /tools/{name}", d.handleGetTool)
	mux.HandleFunc("POST /tools/{name}", d.handleSubmit)
	mux.HandleFunc("GET /jobs", d.handleListInbox)
	mux.HandleFunc("GET /jobs/wait-any", d.handleWaitAnyJob)
	mux.HandleFunc("GET /jobs/{id}", d.handleGetJob)
	mux.HandleFunc("GET /jobs/{id}/wait", d.handleWaitJob)
	mux.HandleFunc("POST /jobs/{id}/ack", d.handleAckJob)
	mux.HandleFunc("DELETE /jobs/{id}", d.handleCancelJob)
	mux.HandleFunc("GET /jobs/{id}/out/{file...}", d.handleGetOutFile)
	mux.HandleFunc("POST /batches", d.handleCreateBatch)
	mux.HandleFunc("GET /batches/{id}", d.handleGetBatch)
	mux.HandleFunc("GET /queue", d.handleQueueStats)
	mux.HandleFunc("GET /preflight", d.handlePreflight)
	return mux
}

func TestMuxMatchesMain(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		`"GET /"`, `"GET /tools"`, `"GET /tools/{name}"`, `"POST /tools/{name}"`, `"GET /jobs"`,
		`"GET /jobs/wait-any"`, `"GET /jobs/{id}"`, `"GET /jobs/{id}/wait"`, `"POST /jobs/{id}/ack"`,
		`"DELETE /jobs/{id}"`, `"GET /jobs/{id}/out/{file...}"`, `"POST /batches"`,
		`"GET /batches/{id}"`, `"GET /queue"`, `"GET /preflight"`,
	} {
		if !strings.Contains(string(src), "mux.HandleFunc("+p+",") {
			t.Errorf("main.go no longer registers %s; update newMux", p)
		}
	}
}

type testServer struct {
	*httptest.Server
	desk *Desk
	data string
}

// startDesk builds a Desk over store (nil = memory), starts its queue and
// serves the real mux. Cleanup stops everything.
func startDesk(t *testing.T, store JobStore, workers int) *testServer {
	t.Helper()
	data := t.TempDir()
	q := NewQueue(workers, store)
	d := NewDesk(testTools(t), q, data, &Settings{ListenAddr: "127.0.0.1:0", JobMemoryMax: "512M", JobTasksMax: 64}, false, false)
	q.Start()
	srv := httptest.NewServer(newMux(d))
	t.Cleanup(func() { srv.Close(); q.Stop() })
	return &testServer{Server: srv, desk: d, data: data}
}

func (s *testServer) do(t *testing.T, method, path, body string) (int, map[string]any, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, s.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m == nil {
		m = map[string]any{"_raw": string(raw)}
	}
	return resp.StatusCode, m, resp.Header
}

func (s *testServer) want(t *testing.T, code int, method, path, body string) map[string]any {
	t.Helper()
	got, m, _ := s.do(t, method, path, body)
	if got != code {
		t.Fatalf("%s %s: want %d, got %d: %v", method, path, code, got, m)
	}
	return m
}

// submit runs a tool and waits for it to finish.
func (s *testServer) run(t *testing.T, tool string) map[string]any {
	t.Helper()
	return s.want(t, 200, "POST", "/tools/"+tool+"?wait=10s", `{"input":{}}`)
}

func jobsOf(m map[string]any) []any { j, _ := m["jobs"].([]any); return j }

func TestRequireAuth(t *testing.T) {
	var reached int
	h := requireAuth("s3cret", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		w.WriteHeader(http.StatusNoContent)
	}))
	cases := []struct {
		name, header string
		want         int
	}{
		{"missing", "", 401},
		{"wrong token", "Bearer nope", 401},
		{"prefix of the token", "Bearer s3cre", 401},
		{"token with extra", "Bearer s3cret!", 401},
		{"wrong scheme", "Basic s3cret", 401},
		{"bare token", "s3cret", 401},
		{"lowercase scheme", "bearer s3cret", 401},
		{"right token", "Bearer s3cret", 204},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := reached
			req := httptest.NewRequest("GET", "/", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d", rec.Code, tc.want)
			}
			if (reached != before) != (tc.want == 204) {
				t.Fatalf("handler reached=%v for status %d", reached != before, rec.Code)
			}
		})
	}
}

// TestAuthGuardsEveryRoute wraps the real mux, as main does, and checks that
// no route answers without the token.
func TestAuthGuardsEveryRoute(t *testing.T) {
	s := startDesk(t, nil, 1)
	srv := httptest.NewServer(requireAuth("tok", newMux(s.desk)))
	defer srv.Close()
	for _, r := range [][2]string{
		{"GET", "/"}, {"GET", "/tools"}, {"POST", "/tools/echo"}, {"GET", "/jobs"},
		{"GET", "/jobs/x"}, {"DELETE", "/jobs/x"}, {"GET", "/jobs/x/out/a"}, {"POST", "/batches"},
		{"GET", "/queue"}, {"GET", "/preflight"},
	} {
		req, _ := http.NewRequest(r[0], srv.URL+r[1], strings.NewReader(`{}`))
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("%s %s without a token: got %d, want 401", r[0], r[1], resp.StatusCode)
		}
	}
	req, _ := http.NewRequest("GET", srv.URL+"/queue", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("with the token: got %d, want 200", resp.StatusCode)
	}
}

func TestOutFileServing(t *testing.T) {
	s := startDesk(t, nil, 1)
	job := s.run(t, "writer")
	if job["status"] != "done" {
		t.Fatalf("writer did not finish: %v", job)
	}
	id := job["id"].(string)
	outDir := filepath.Join(s.data, "jobs", id, "out")

	// The declared file is served.
	resp, err := http.Get(s.URL + "/jobs/" + id + "/out/result.json")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "wrote") {
		t.Fatalf("declared file: %d %q", resp.StatusCode, body)
	}

	// An undeclared file that exists on disk is refused.
	writeFile(t, filepath.Join(outDir, "other.txt"), "private")
	s.want(t, 404, "GET", "/jobs/"+id+"/out/other.txt", "")
	// The job's input is not an output either.
	s.want(t, 404, "GET", "/jobs/"+id+"/out/input.json", "")
	// Unknown job.
	s.want(t, 404, "GET", "/jobs/job-nope/out/result.json", "")

	// A declared name that the tool replaced with a symlink is not followed.
	secret := filepath.Join(t.TempDir(), "secret")
	writeFile(t, secret, "host secret")
	os.Remove(filepath.Join(outDir, "result.json"))
	if err := os.Symlink(secret, filepath.Join(outDir, "result.json")); err != nil {
		t.Fatal(err)
	}
	code, m, _ := s.do(t, "GET", "/jobs/"+id+"/out/result.json", "")
	if code != 403 || strings.Contains(m["error"].(string), "host secret") {
		t.Fatalf("symlinked output must be refused with 403, got %d %v", code, m)
	}

	// A declared name that was never written.
	os.Remove(filepath.Join(outDir, "result.json"))
	s.want(t, 404, "GET", "/jobs/"+id+"/out/result.json", "")
}

// TestOutFileRefusesTraversal calls the handler directly because the mux
// would redirect a raw ".." path before the handler saw it; the handler has
// to hold on its own.
func TestOutFileRefusesTraversal(t *testing.T) {
	s := startDesk(t, nil, 1)
	job := s.run(t, "writer")
	id := job["id"].(string)
	writeFile(t, filepath.Join(s.data, "secret.txt"), "top secret")

	for _, rel := range []string{
		"../in/input.json", "../../secret.txt", "../../../secret.txt", "/etc/passwd",
		"result.json/../../in/input.json", "..", "a/../../x",
	} {
		req := httptest.NewRequest("GET", "/x", nil)
		req.SetPathValue("id", id)
		req.SetPathValue("file", rel)
		rec := httptest.NewRecorder()
		s.desk.handleGetOutFile(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("file %q: want 400, got %d: %s", rel, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("file %q leaked content", rel)
		}
	}

	// Through the real server a traversal never reaches a file either.
	for _, p := range []string{"/jobs/" + id + "/out/../in/input.json", "/jobs/" + id + "/out/%2e%2e/in/input.json"} {
		code, m, _ := s.do(t, "GET", p, "")
		// The mux cleans the path and redirects it to a route that does not
		// exist, which falls through to the status page; anything but that
		// 200 or an error would be a file.
		if code == 200 && m["service"] == nil {
			t.Errorf("%s served a file: %v", p, m)
		}
	}
}

func TestDeclaresOut(t *testing.T) {
	tool := &Tool{Sandbox: SandboxSpec{Out: []string{"result.json", "logs/run.txt"}}}
	for rel, want := range map[string]bool{
		"result.json": true, "./result.json": true, "logs/run.txt": true, "logs//run.txt": true,
		"logs": false, "run.txt": false, "other.json": false, "": false, "result.json/x": false,
		"../result.json": false,
	} {
		if got := declaresOut(tool, rel); got != want {
			t.Errorf("declaresOut(%q) = %v, want %v", rel, got, want)
		}
	}
	if declaresOut(&Tool{}, "result.json") {
		t.Error("a tool that declares no outputs serves nothing")
	}
}

func TestToolEndpoints(t *testing.T) {
	s := startDesk(t, nil, 1)

	req, _ := http.NewRequest("GET", s.URL+"/tools", nil)
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var list []map[string]any
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list) != 5 || list[0]["name"] != "echo" || list[4]["name"] != "writer" {
		t.Fatalf("expected 5 tools sorted by name, got %v", list)
	}
	if list[0]["execution_mode"] != "queued" {
		t.Errorf("execution_mode: %v", list[0])
	}

	c := s.want(t, 200, "GET", "/tools/needs-name", "")
	if c["name"] != "needs-name" || c["input"] == nil {
		t.Errorf("contract not served as JSON: %v", c)
	}
	s.want(t, 404, "GET", "/tools/nope", "")

	// A tool whose stored contract cannot be decoded is a 500, not a crash.
	s.desk.tools["broken"] = &Tool{Name: "broken", raw: []byte("a: [unclosed")}
	s.want(t, 500, "GET", "/tools/broken", "")
	if _, err := (&Tool{raw: []byte("a: [unclosed")}).AsJSON(); err == nil {
		t.Error("AsJSON must fail on invalid YAML")
	}
}

func TestStatusQueueAndPreflight(t *testing.T) {
	s := startDesk(t, nil, 2)
	s.run(t, "echo")

	st := s.want(t, 200, "GET", "/", "")
	if st["service"] != "deskbox-agent-desk" || st["tools"].(float64) != 5 || st["enforcement"] == nil {
		t.Errorf("status: %v", st)
	}
	q := s.want(t, 200, "GET", "/queue", "")
	if q["workers"].(float64) != 2 || q["done"].(float64) != 1 {
		t.Errorf("queue stats: %v", q)
	}

	p := s.want(t, 200, "GET", "/preflight", "")
	if p["sandboxed"] != false {
		t.Errorf("preflight sandboxed: %v", p)
	}
	deps, _ := p["dependencies"].([]any)
	if len(deps) != 5 { // one /bin/sh interpreter per tool
		t.Errorf("expected one dependency per tool, got %v", deps)
	}
	if p["problems"] == nil || p["unusable"] == nil || p["ok"] == nil {
		t.Errorf("preflight missing fields: %v", p)
	}
}

func TestJobLifecycleOverHTTP(t *testing.T) {
	s := startDesk(t, nil, 2)

	// Async submit: 202 + Location, then wait.
	code, job, hdr := s.do(t, "POST", "/tools/echo", `{"input":{}}`)
	if code != 202 || !strings.HasPrefix(hdr.Get("Location"), "/jobs/job-") {
		t.Fatalf("async submit: %d %v %v", code, job, hdr)
	}
	id := job["id"].(string)
	done := s.want(t, 200, "GET", "/jobs/"+id+"/wait?timeout=10s", "")
	if done["status"] != "done" {
		t.Fatalf("wait: %v", done)
	}
	if got := s.want(t, 200, "GET", "/jobs/"+id, ""); got["status"] != "done" || got["acked"] != false {
		t.Errorf("get: %v", got)
	}
	s.want(t, 404, "GET", "/jobs/job-missing", "")
	s.want(t, 404, "GET", "/jobs/job-missing/wait?timeout=10ms", "")

	// A failing tool ends failed, with its stderr in the error.
	failed := s.run(t, "fail")
	if failed["status"] != "failed" || !strings.Contains(failed["error"].(string), "boom") {
		t.Errorf("fail tool: %v", failed)
	}

	// Inbox: both terminal jobs, unacked.
	inbox := s.want(t, 200, "GET", "/jobs", "")
	if len(jobsOf(inbox)) != 2 {
		t.Fatalf("inbox: %v", inbox)
	}
	if got := jobsOf(s.want(t, 200, "GET", "/jobs?limit=1", "")); len(got) != 1 {
		t.Errorf("limit=1 returned %d", len(got))
	}
	for _, bad := range []string{"0", "-1", "abc"} {
		s.want(t, 400, "GET", "/jobs?limit="+bad, "")
	}
	// wait-any returns immediately when the inbox is non-empty.
	if got := jobsOf(s.want(t, 200, "GET", "/jobs/wait-any?timeout=5s", "")); len(got) != 2 {
		t.Errorf("wait-any: %v", got)
	}

	// Ack empties the inbox one job at a time; acking twice is fine.
	s.want(t, 200, "POST", "/jobs/"+id+"/ack", "")
	if a := s.want(t, 200, "POST", "/jobs/"+id+"/ack", ""); a["acked"] != true {
		t.Errorf("second ack: %v", a)
	}
	s.want(t, 404, "POST", "/jobs/job-missing/ack", "")
	inbox = s.want(t, 200, "GET", "/jobs", "")
	if len(jobsOf(inbox)) != 1 {
		t.Errorf("after ack: %v", inbox)
	}
	s.want(t, 200, "POST", "/jobs/"+failed["id"].(string)+"/ack", "")

	// Empty inbox: wait-any times out with [] (not null); bad timeouts are 400.
	empty := s.want(t, 200, "GET", "/jobs/wait-any?timeout=50ms", "")
	if j, ok := empty["jobs"].([]any); !ok || len(j) != 0 {
		t.Errorf("empty wait-any: %v", empty)
	}
	s.want(t, 400, "GET", "/jobs/wait-any?timeout=soon", "")
	s.want(t, 400, "GET", "/jobs/wait-any?timeout=-1s", "")
	s.want(t, 400, "GET", "/jobs/"+id+"/wait?timeout=soon", "")
	s.want(t, 400, "GET", "/jobs/"+id+"/wait?timeout=-1s", "")

	// A finished job cannot be canceled.
	s.want(t, 409, "DELETE", "/jobs/"+id, "")
	s.want(t, 404, "DELETE", "/jobs/job-missing", "")
}

func TestCancelAndAckOfRunningJob(t *testing.T) {
	s := startDesk(t, nil, 1)
	_, job, _ := s.do(t, "POST", "/tools/slow", `{"input":{}}`)
	id := job["id"].(string)

	// Not terminal yet: cannot be acked; wait times out with 202.
	s.want(t, 409, "POST", "/jobs/"+id+"/ack", "")
	s.want(t, 202, "GET", "/jobs/"+id+"/wait?timeout=100ms", "")

	deadline := time.Now().Add(10 * time.Second)
	for {
		g := s.want(t, 200, "GET", "/jobs/"+id, "")
		if g["status"] == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never started: %v", g)
		}
		time.Sleep(20 * time.Millisecond)
	}
	c := s.want(t, 200, "DELETE", "/jobs/"+id, "")
	if c["status"] != "canceled" {
		t.Fatalf("cancel: %v", c)
	}
	done := s.want(t, 200, "GET", "/jobs/"+id+"/wait?timeout=10s", "")
	if done["status"] != "canceled" {
		t.Fatalf("after cancel: %v", done)
	}
	s.want(t, 409, "DELETE", "/jobs/"+id, "")
}

func TestSubmitGate(t *testing.T) {
	s := startDesk(t, nil, 1)
	s.want(t, 404, "POST", "/tools/nope", `{}`)
	s.want(t, 400, "POST", "/tools/needs-name", `{"input":{}}`)
	s.want(t, 400, "POST", "/tools/needs-name", `{"input":{"name":5}}`)
	s.want(t, 400, "POST", "/tools/echo", `not json`)
	s.want(t, 400, "POST", "/tools/echo?wait=soon", `{}`)
	s.want(t, 400, "POST", "/tools/echo?wait=-1s", `{}`)
	if j := s.want(t, 200, "POST", "/tools/needs-name?wait=10s", `{"input":{"name":"x"}}`); j["status"] != "done" {
		t.Errorf("valid input: %v", j)
	}
}

func TestBatchOverHTTP(t *testing.T) {
	s := startDesk(t, nil, 3)
	s.want(t, 404, "POST", "/batches", `{"tool":"nope","items":[{}]}`)
	s.want(t, 400, "POST", "/batches", `{"tool":"echo","items":[]}`)
	s.want(t, 400, "POST", "/batches", `garbage`)
	// One bad item fails the whole batch before any job exists.
	bad := s.want(t, 400, "POST", "/batches", `{"tool":"needs-name","items":[{"name":"a"},{}]}`)
	if bad["violations"] == nil {
		t.Errorf("expected per-item violations: %v", bad)
	}
	if q := s.want(t, 200, "GET", "/queue", ""); q["queued"].(float64)+q["running"].(float64)+q["done"].(float64) != 0 {
		t.Errorf("a refused batch must create no jobs: %v", q)
	}

	code, b, hdr := s.do(t, "POST", "/batches", `{"tool":"echo","items":[{},{},{}]}`)
	if code != 202 || len(b["job_ids"].([]any)) != 3 {
		t.Fatalf("create batch: %d %v", code, b)
	}
	id := b["batch_id"].(string)
	if hdr.Get("Location") != "/batches/"+id {
		t.Errorf("Location: %q", hdr.Get("Location"))
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		g := s.want(t, 200, "GET", "/batches/"+id, "")
		if g["done"].(float64) == 3 {
			if g["total"].(float64) != 3 || len(jobsOf(g)) != 3 {
				t.Errorf("batch: %v", g)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("batch never finished: %v", g)
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.want(t, 404, "GET", "/batches/batch-missing", "")
}
