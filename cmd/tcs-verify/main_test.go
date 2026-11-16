package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deskbox/agent-desk/internal/tcs"
)

// toolDir builds a tool folder. run == "" means no run script is written.
func toolDir(t *testing.T, contract, run string, mode os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tcs.yaml"), []byte(contract), 0o600); err != nil {
		t.Fatal(err)
	}
	if run != "" {
		p := filepath.Join(dir, "run.sh")
		if err := os.WriteFile(p, []byte(run), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil { // WriteFile is subject to umask
			t.Fatal(err)
		}
	}
	return dir
}

const okContract = "name: t\ninput: {type: object}\noutput: {schema: {type: object}}\n"

func has(fs []finding, warn bool, sub string) bool {
	for _, f := range fs {
		if f.warn == warn && strings.Contains(f.msg, sub) {
			return true
		}
	}
	return false
}

func TestResolveTarget(t *testing.T) {
	dir := toolDir(t, okContract, "#!/bin/sh\n", 0o700)
	if p, err := resolveTarget(dir); err != nil || p != filepath.Join(dir, "tcs.yaml") {
		t.Errorf("dir: %q %v", p, err)
	}
	file := filepath.Join(dir, "tcs.yaml")
	if p, err := resolveTarget(file); err != nil || p != file {
		t.Errorf("file: %q %v", p, err)
	}
	if _, err := resolveTarget(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing path")
	}
	if _, err := resolveTarget(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no tcs.yaml") {
		t.Errorf("dir without tcs.yaml: %v", err)
	}
}

func TestLintFileClean(t *testing.T) {
	dir := toolDir(t, okContract, "#!/bin/sh\n", 0o700)
	if got := lintFile(filepath.Join(dir, "tcs.yaml")); len(got) != 0 {
		t.Errorf("clean tool has findings: %v", got)
	}
}

func TestLintFileProblems(t *testing.T) {
	t.Run("unreadable", func(t *testing.T) {
		got := lintFile(filepath.Join(t.TempDir(), "nope.yaml"))
		if !has(got, false, "cannot read") {
			t.Errorf("%v", got)
		}
	})
	t.Run("bad yaml", func(t *testing.T) {
		dir := toolDir(t, "name: [unclosed", "#!/bin/sh\n", 0o700)
		if got := lintFile(filepath.Join(dir, "tcs.yaml")); !has(got, false, "invalid YAML") {
			t.Errorf("%v", got)
		}
	})
	t.Run("unsupported keywords in input and output", func(t *testing.T) {
		dir := toolDir(t, `name: t
input: {type: object, properties: {a: {type: string, pattern: "^x"}}}
output: {schema: {type: object, allOf: []}}
`, "#!/bin/sh\n", 0o700)
		got := lintFile(filepath.Join(dir, "tcs.yaml"))
		if !has(got, false, `input.a: "pattern" is not supported`) {
			t.Errorf("input: %v", got)
		}
		if !has(got, false, `output.schema: "allOf" is not supported`) {
			t.Errorf("output: %v", got)
		}
	})
	t.Run("typo is flagged", func(t *testing.T) {
		dir := toolDir(t, "name: t\ninput: {type: string, maxLenght: 3}\noutput: {schema: {}}\n", "#!/bin/sh\n", 0o700)
		if got := lintFile(filepath.Join(dir, "tcs.yaml")); !has(got, false, "unknown keyword") {
			t.Errorf("%v", got)
		}
	})
	t.Run("empty name warns", func(t *testing.T) {
		dir := toolDir(t, "input: {type: object}\noutput: {schema: {}}\n", "#!/bin/sh\n", 0o700)
		got := lintFile(filepath.Join(dir, "tcs.yaml"))
		if !has(got, true, "name is empty") {
			t.Errorf("%v", got)
		}
	})
	t.Run("errors sort before warnings", func(t *testing.T) {
		dir := toolDir(t, "input: {type: nope}\noutput: {schema: {}}\n", "#!/bin/sh\n", 0o700)
		got := lintFile(filepath.Join(dir, "tcs.yaml"))
		if len(got) < 2 || got[0].warn || !got[len(got)-1].warn {
			t.Errorf("%v", got)
		}
	})
}

func TestLintRunScript(t *testing.T) {
	var c contract

	t.Run("missing", func(t *testing.T) {
		got := lintRunScript(t.TempDir(), c)
		if !has(got, false, "no executable run script") {
			t.Errorf("%v", got)
		}
	})
	t.Run("not executable", func(t *testing.T) {
		dir := toolDir(t, okContract, "#!/bin/sh\n", 0o600)
		if got := lintRunScript(dir, c); !has(got, false, "not executable") {
			t.Errorf("%v", got)
		}
	})
	t.Run("group/other readable warns", func(t *testing.T) {
		dir := toolDir(t, okContract, "#!/bin/sh\n", 0o755)
		got := lintRunScript(dir, c)
		if !has(got, true, "readable or executable by group/other") || has(got, false, "") {
			t.Errorf("%v", got)
		}
	})
	t.Run("owner-only is clean", func(t *testing.T) {
		dir := toolDir(t, okContract, "#!/bin/sh\n", 0o700)
		if got := lintRunScript(dir, c); len(got) != 0 {
			t.Errorf("%v", got)
		}
	})
	t.Run("run.py is found when run.sh is absent", func(t *testing.T) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "run.py"), []byte("#!/usr/bin/python3\n"), 0o700)
		if got := lintRunScript(dir, c); len(got) != 0 {
			t.Errorf("%v", got)
		}
	})
	t.Run("directory named run.sh does not count", func(t *testing.T) {
		dir := t.TempDir()
		os.Mkdir(filepath.Join(dir, "run.sh"), 0o700)
		if got := lintRunScript(dir, c); !has(got, false, "no executable run script") {
			t.Errorf("%v", got)
		}
	})
}

func TestLintRunScriptPins(t *testing.T) {
	dir := toolDir(t, okContract, "#!/bin/sh\necho hi\n", 0o700)
	sum, err := tcs.HashFile(filepath.Join(dir, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}

	var c contract
	c.Integrity.RunSHA256 = strings.ToUpper(" " + sum + " ") // case and spaces are forgiven
	if got := lintRunScript(dir, c); len(got) != 0 {
		t.Errorf("matching pin: %v", got)
	}
	c.Integrity.RunSHA256 = strings.Repeat("0", 64)
	if got := lintRunScript(dir, c); !has(got, false, "run_sha256 does not match") {
		t.Errorf("stale pin: %v", got)
	}

	// Interpreter pin: /bin/sh resolves on the sandbox PATH on any Linux
	// box; a pin of the wrong value fails and the right value passes.
	c = contract{}
	c.Integrity.InterpreterSHA256 = strings.Repeat("0", 64)
	got := lintRunScript(dir, c)
	if !has(got, false, "interpreter_sha256 does not match") {
		t.Errorf("stale interpreter pin: %v", got)
	}
	_, ipath, ok := tcs.ResolveInterpreter(filepath.Join(dir, "run.sh"), tcs.SandboxPath)
	if !ok {
		t.Skip("no /bin/sh on the sandbox PATH here")
	}
	isum, _ := tcs.HashFile(ipath)
	c.Integrity.InterpreterSHA256 = isum
	if got := lintRunScript(dir, c); len(got) != 0 {
		t.Errorf("matching interpreter pin: %v", got)
	}

	// A pin on a script with no shebang cannot be checked, and says why.
	nodir := toolDir(t, okContract, "echo hi\n", 0o700)
	if got := lintRunScript(nodir, c); !has(got, false, "none — no shebang") {
		t.Errorf("no shebang: %v", got)
	}
	bad := toolDir(t, okContract, "#!/usr/bin/env deskbox-no-such-runtime\n", 0o700)
	if got := lintRunScript(bad, c); !has(got, false, "could not be resolved") {
		t.Errorf("unresolvable interpreter: %v", got)
	}
}

func TestSmallHelpers(t *testing.T) {
	for in, want := range map[string]string{"": "none — no shebang", "  ": "none — no shebang", "python3": "python3"} {
		if got := orNone(in); got != want {
			t.Errorf("orNone(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{"$.a: x": ".a: x", "$: x": ": x", "$[]: x": "[]: x", "no": "no"} {
		if got := trimDollar(in); got != want {
			t.Errorf("trimDollar(%q) = %q", in, got)
		}
	}
}
