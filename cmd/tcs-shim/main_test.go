package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"text/template"
)

func cfgFromYAML(t *testing.T, y string) *Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "shim.yaml")
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestInterpolatesInputData(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"-n", false},
		{"--", false},
		{"literal", false},
		{"{{.pattern}}", true},
		{"--glob={{.glob}}", true},
		{"{{json .obj}}", true},
		{"{{$x := .a}}{{$x}}", true},
		{"{{if .ignore_case}}-i{{end}}", false},
		{"{{if .a}}-i{{else}}-s{{end}}", false},
		{"{{if .a}}{{.b}}{{end}}", true},
		{"{{if .a}}-i{{else}}{{.b}}{{end}}", true},
		{"{{range .xs}}{{.}}{{end}}", true},
		{"{{with .x}}{{.}}{{end}}", true},
		{"{{\"lit\"}}", false},
	} {
		got, err := interpolatesInputData(tc.text)
		if err != nil {
			t.Errorf("%q: %v", tc.text, err)
			continue
		}
		if got != tc.want {
			t.Errorf("interpolatesInputData(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
	if _, err := interpolatesInputData("{{.unclosed"); err == nil {
		t.Error("a malformed template must be an error")
	}
}

func TestCheckFlagValue(t *testing.T) {
	strict, loose := &Config{}, &Config{AllowFlagValues: true}
	for _, v := range []string{"-exec", "--to-command=x", "-", "-1"} {
		if checkFlagValue(strict, "exec[1]", v) == nil {
			t.Errorf("%q must be refused", v)
		}
		if checkFlagValue(loose, "exec[1]", v) != nil {
			t.Errorf("%q must pass with allow_flag_values", v)
		}
	}
	for _, v := range []string{"", "plain", "a-b", " -x", "./-x"} {
		if err := checkFlagValue(strict, "exec[1]", v); err != nil {
			t.Errorf("%q must pass: %v", v, err)
		}
	}
}

func TestBuildArgv(t *testing.T) {
	in := map[string]any{
		"pattern": "foo", "bad": "-exec", "flag": true, "list": []any{"a", "b"},
		"badlist": []any{"ok", "--evil"}, "neg": []any{"-x", "y"}, "obj": map[string]any{"k": "v"},
	}
	ok := []struct {
		name string
		exec string
		cfg  *Config
		want []string
	}{
		{"literal and field", `["grep", "{{.pattern}}", "file"]`, nil, []string{"grep", "foo", "file"}},
		{"literal dash is the author's", `["grep", "-n", "{{.pattern}}"]`, nil, []string{"grep", "-n", "foo"}},
		{"optional flag present", `["ls", "{{if .flag}}-l{{end}}"]`, nil, []string{"ls", "-l"}},
		{"optional flag absent", `["ls", "{{if .missing}}-l{{end}}"]`, nil, []string{"ls"}},
		{"spread", `["echo", {spread: list}]`, nil, []string{"echo", "a", "b"}},
		{"absent spread", `["echo", {spread: nothing}]`, nil, []string{"echo"}},
		{"after -- dash values are positional", `["cat", "--", "{{.bad}}", {spread: badlist}]`, nil, []string{"cat", "--", "-exec", "ok", "--evil"}},
		{"json helper", `["echo", "{{json .obj}}"]`, nil, []string{"echo", `{"k":"v"}`}},
		{"opt-out", `["find", "{{.bad}}"]`, &Config{AllowFlagValues: true}, []string{"find", "-exec"}},
	}
	for _, tc := range ok {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			if cfg == nil {
				cfg = &Config{}
			}
			var raw []any
			y := "exec: " + tc.exec + "\noutput: {mode: raw}\n"
			c := cfgFromYAML(t, y)
			raw = c.Exec
			cfg.Exec = raw
			got, err := buildArgv(cfg, in)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}

	refused := []struct{ name, exec string }{
		{"input value as flag", `["find", ".", "{{.bad}}"]`},
		{"embedded in a larger element", `["find", "{{.bad}}"]`},
		{"range over input", `["echo", "{{range .neg}}{{.}} {{end}}"]`},
		{"spread element as flag", `["cat", {spread: badlist}]`},
		{"flag before the -- is still checked", `["cat", "{{.bad}}", "--"]`},
		{"-- derived from input is not a terminator", `["cat", "{{.bad}}"]`},
		{"bad spec object", `["cat", {nope: x}]`},
		{"spread of a non-array", `["cat", {spread: pattern}]`},
		{"non-string element", `["cat", 5]`},
		{"bad template", `["cat", "{{.x"]`},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			c := cfgFromYAML(t, "exec: "+tc.exec+"\noutput: {mode: raw}\n")
			if got, err := buildArgv(c, in); err == nil {
				t.Errorf("expected a refusal, got argv %q", got)
			}
		})
	}
}

// TestDoubleDashMustBeLiteral: a "--" that the caller supplies must not
// switch the guard off for what follows.
func TestDoubleDashMustBeLiteral(t *testing.T) {
	c := cfgFromYAML(t, "exec: [cat, '{{.dd}}', '{{.bad}}']\noutput: {mode: raw}\n")
	if argv, err := buildArgv(c, map[string]any{"dd": "--", "bad": "-exec"}); err == nil {
		t.Fatalf("caller-supplied -- disarmed the flag guard: %q", argv)
	}
}

func TestRenderTemplate(t *testing.T) {
	in := map[string]any{"a": "x", "n": 3, "obj": map[string]any{"k": []any{1, "two"}}}
	for tmpl, want := range map[string]string{
		"{{.a}}": "x", "{{.n}}": "3", "{{if .missing}}y{{end}}": "",
		"{{json .obj}}": `{"k":[1,"two"]}`, "plain": "plain",
		// Values are inserted verbatim: no shell, no second pass over them.
		"{{.a}}{{.a}}": "xx",
	} {
		got, err := renderTemplate("t", tmpl, in)
		if err != nil || got != want {
			t.Errorf("renderTemplate(%q) = %q, %v; want %q", tmpl, got, err, want)
		}
	}
	// Input that looks like a template stays text.
	got, err := renderTemplate("t", "{{.a}}", map[string]any{"a": "{{.secret}}"})
	if err != nil || got != "{{.secret}}" {
		t.Errorf("input must not be re-interpreted: %q %v", got, err)
	}
	// Input that merely contains "<no value>" is legitimate data.
	if got, _ := renderTemplate("t", "{{.a}}", map[string]any{"a": "<no value>"}); got != "<no value>" {
		t.Errorf("got %q", got)
	}
	if _, err := renderTemplate("t", "{{.a", in); err == nil {
		t.Error("parse error expected")
	}
	if _, err := renderTemplate("t", "{{index .a 5}}", in); err == nil {
		t.Error("execution error expected")
	}
}

func TestValidateTemplates(t *testing.T) {
	declared := map[string]bool{"pattern": true, "files": true, "flag": true}
	good := `exec: [grep, "{{.pattern}}", "{{if .flag}}-i{{end}}", {spread: files}]
stdin: "{{.pattern}}"
output: {mode: raw}
`
	if err := validateTemplates(cfgFromYAML(t, good), declared); err != nil {
		t.Errorf("valid config rejected: %v", err)
	}
	for name, y := range map[string]string{
		"typo in exec":      `exec: [grep, "{{.patern}}"]`,
		"typo in condition": `exec: [grep, "{{if .flg}}-i{{end}}"]`,
		"typo in range":     `exec: [grep, "{{range .fles}}{{.}}{{end}}"]`,
		"typo in with":      `exec: [grep, "{{with .fles}}x{{end}}"]`,
		"typo in func arg":  `exec: [grep, "{{json .nope}}"]`,
		"typo in spread":    `exec: [grep, {spread: fles}]`,
		"typo in stdin":     "exec: [grep]\nstdin: \"{{.nope}}\"",
		"unparseable":       `exec: [grep, "{{.pattern"]`,
		"unparseable stdin": "exec: [grep]\nstdin: \"{{.pattern\"",
	} {
		if err := validateTemplates(cfgFromYAML(t, y+"\noutput: {mode: raw}\n"), declared); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	// A free-form contract (no declared properties) has nothing to check.
	if err := validateTemplates(cfgFromYAML(t, "exec: [x, '{{.anything}}']\noutput: {mode: raw}\n"), map[string]bool{}); err != nil {
		t.Errorf("free-form contract: %v", err)
	}
}

func TestReferencedFields(t *testing.T) {
	c := cfgFromYAML(t, `exec: ["{{if .a}}{{json .b}}{{else}}{{.c.d}}{{end}}{{range .e}}{{end}}{{with .f}}{{.g}}{{end}}"]
output: {mode: raw}
`)
	_ = c
	got := fieldsOf(t, `{{if .a}}{{json .b}}{{else}}{{.c.d}}{{end}}{{range .e}}x{{else}}{{.h}}{{end}}{{with .f}}y{{end}}`)
	want := []string{"a", "b", "c", "e", "h", "f"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestDeclaredInputFields(t *testing.T) {
	dir := t.TempDir()
	if _, err := declaredInputFields(dir); err == nil {
		t.Error("missing tcs.yaml must be an error")
	}
	os.WriteFile(filepath.Join(dir, "tcs.yaml"), []byte("input:\n  properties:\n    a: {type: string}\n    b: {}\n"), 0o600)
	got, err := declaredInputFields(dir)
	if err != nil || !got["a"] || !got["b"] || len(got) != 2 {
		t.Errorf("%v %v", got, err)
	}
	os.WriteFile(filepath.Join(dir, "tcs.yaml"), []byte("input: [unclosed"), 0o600)
	if _, err := declaredInputFields(dir); err == nil {
		t.Error("bad YAML must be an error")
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadConfig(filepath.Join(dir, "none.yaml")); err == nil {
		t.Error("missing file")
	}
	for name, y := range map[string]string{
		"bad yaml":    "exec: [unclosed",
		"no exec":     "output: {mode: raw}",
		"no mode":     "exec: [x]",
		"unknown mod": "exec: [x]\noutput: {mode: xml}",
	} {
		p := filepath.Join(dir, "s.yaml")
		os.WriteFile(p, []byte(y), 0o600)
		if _, err := loadConfig(p); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	for _, m := range []string{"json", "raw", "lines", "jsonl", "base64"} {
		cfgFromYAML(t, "exec: [x]\noutput: {mode: "+m+"}")
	}
}

func TestIsSuccess(t *testing.T) {
	if !isSuccess(0, nil) || isSuccess(1, nil) || isSuccess(0, []int{}) == false {
		t.Error("default is exit 0 only")
	}
	if !isSuccess(1, []int{0, 1}) || isSuccess(2, []int{0, 1}) || isSuccess(0, []int{1}) {
		t.Error("explicit list replaces the default")
	}
}

func TestSplitLines(t *testing.T) {
	for in, want := range map[string][]string{
		"": {}, "\n": {}, "a": {"a"}, "a\n": {"a"}, "a\nb\n": {"a", "b"}, "a\n\nb": {"a", "", "b"},
	} {
		if got := splitLines([]byte(in)); !reflect.DeepEqual(got, want) {
			t.Errorf("splitLines(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCapWriter(t *testing.T) {
	w := &capWriter{max: 5}
	if n, err := w.Write([]byte("abc")); n != 3 || err != nil || w.overflow {
		t.Fatal(n, err, w.overflow)
	}
	if n, err := w.Write([]byte("defgh")); n != 5 || err != nil || !w.overflow {
		t.Fatalf("a writer must report full success so the child is not killed: %d %v %v", n, err, w.overflow)
	}
	if w.buf.String() != "abcde" {
		t.Errorf("buffer holds %q", w.buf.String())
	}
	w.Write([]byte("more"))
	if w.buf.Len() != 5 {
		t.Error("nothing is kept after overflow")
	}
}

func TestBuildOutput(t *testing.T) {
	mk := func(mode string, code bool) *Config {
		c := &Config{}
		c.Output.Mode, c.Output.IncludeExitCode = mode, code
		return c
	}
	j, err := buildOutput(mk("json", false), []byte(` {"a":1} `), 0)
	if err != nil || !reflect.DeepEqual(j, map[string]any{"a": float64(1)}) {
		t.Errorf("json: %v %v", j, err)
	}
	if j, _ = buildOutput(mk("json", true), []byte(`{"a":1}`), 3); j.(map[string]any)["exit_code"] != 3 {
		t.Errorf("exit code: %v", j)
	}
	if _, err = buildOutput(mk("json", false), []byte("not json"), 0); err == nil {
		t.Error("invalid JSON")
	}
	if _, err = buildOutput(mk("json", true), []byte(`[1]`), 0); err == nil {
		t.Error("include_exit_code needs an object")
	}
	if _, err = buildOutput(mk("json", true), []byte(`{"exit_code":9}`), 0); err == nil {
		t.Error("must not overwrite the command's own exit_code")
	}

	if d, _ := buildOutput(mk("raw", false), []byte("hi\n"), 0); d.(map[string]any)["data"] != "hi\n" {
		t.Errorf("raw: %v", d)
	}
	c := mk("raw", true)
	c.Output.Field = "out"
	if d, _ := buildOutput(c, []byte("x"), 2); !reflect.DeepEqual(d, map[string]any{"out": "x", "exit_code": 2}) {
		t.Errorf("raw with field: %v", d)
	}
	for _, mode := range []string{"raw", "lines"} {
		if _, err = buildOutput(mk(mode, false), []byte{0xff, 0xfe}, 0); err == nil {
			t.Errorf("%s must refuse invalid UTF-8", mode)
		}
	}
	if d, _ := buildOutput(mk("base64", false), []byte{0xff, 0xfe}, 0); d.(map[string]any)["data"] != "//4=" {
		t.Errorf("base64: %v", d)
	}
	if d, _ := buildOutput(mk("lines", false), []byte("a\nb\n"), 0); !reflect.DeepEqual(d.(map[string]any)["data"], []string{"a", "b"}) {
		t.Errorf("lines: %v", d)
	}
	if d, _ := buildOutput(mk("jsonl", false), []byte("{\"a\":1}\n2\n"), 0); len(d.(map[string]any)["data"].([]any)) != 2 {
		t.Errorf("jsonl: %v", d)
	}
	if d, _ := buildOutput(mk("jsonl", false), nil, 0); d.(map[string]any)["data"] == nil {
		t.Error("empty jsonl must be [], not null")
	}
	if _, err = buildOutput(mk("jsonl", false), []byte("{\n"), 0); err == nil {
		t.Error("bad jsonl line")
	}
}

// runShim drives run() end to end the way the desk does: env var, JSON on
// stdin, one JSON document on stdout.
func runShim(t *testing.T, shim, tcs, stdin string) (map[string]any, error) {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "shim.yaml"), []byte(shim), 0o600)
	os.WriteFile(filepath.Join(dir, "tcs.yaml"), []byte(tcs), 0o600)
	t.Setenv("DESKBOX_TOOL_DIR", dir)

	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut }()
	inW.WriteString(stdin)
	inW.Close()

	err := run()
	outW.Close()
	raw, _ := io.ReadAll(outR)
	var m map[string]any
	if err == nil {
		if jerr := json.Unmarshal(raw, &m); jerr != nil {
			t.Fatalf("stdout is not one JSON document: %q", raw)
		}
	}
	return m, err
}

const freeform = "input: {type: object}\n"

func TestRunEndToEnd(t *testing.T) {
	m, err := runShim(t, "exec: [echo, '{{.word}}']\noutput: {mode: lines, field: out}\n", freeform, `{"word":"hello"}`)
	if err != nil || !reflect.DeepEqual(m["out"], []any{"hello"}) {
		t.Fatalf("%v %v", m, err)
	}

	// stdin template, exit code policy.
	m, err = runShim(t, "exec: [cat]\nstdin: '{{.text}}'\noutput: {mode: raw, include_exit_code: true}\n", freeform, `{"text":"piped"}`)
	if err != nil || m["data"] != "piped" || m["exit_code"] != float64(0) {
		t.Fatalf("%v %v", m, err)
	}
	m, err = runShim(t, "exec: [sh, -c, 'exit 1']\nsuccess_exit_codes: [0, 1]\noutput: {mode: raw}\n", freeform, `{}`)
	if err != nil {
		t.Fatalf("exit 1 is allowed here: %v %v", m, err)
	}
}

func TestRunRefusals(t *testing.T) {
	cases := []struct{ name, shim, tcs, in, errHas string }{
		{"flag injection", "exec: [echo, '{{.v}}']\noutput: {mode: raw}\n", freeform, `{"v":"-n"}`, "starts with"},
		{"undeclared field", "exec: [echo, '{{.vv}}']\noutput: {mode: raw}\n", "input: {type: object, properties: {v: {type: string}}}\n", `{}`, "does not declare"},
		{"command fails", "exec: [sh, -c, 'echo oops >&2; exit 3']\noutput: {mode: raw}\n", freeform, `{}`, "oops"},
		{"command fails silently", "exec: [sh, -c, 'exit 3']\noutput: {mode: raw}\n", freeform, `{}`, "exit code 3"},
		{"missing binary", "exec: [no-such-binary-xyz]\noutput: {mode: raw}\n", freeform, `{}`, "no-such-binary-xyz"},
		{"output cap", "exec: [sh, -c, 'yes | head -c 5000']\nmax_output_bytes: 100\noutput: {mode: raw}\n", freeform, `{}`, "more than 100 bytes"},
		{"bad stdin json", "exec: [echo]\noutput: {mode: raw}\n", freeform, `nope`, "stdin"},
		{"empty command", "exec: ['{{if .none}}x{{end}}']\noutput: {mode: raw}\n", freeform, `{}`, "no command"},
		{"bad stdin template", "exec: [cat]\nstdin: '{{.a'\noutput: {mode: raw}\n", freeform, `{}`, "stdin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runShim(t, tc.shim, tc.tcs, tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.errHas) {
				t.Fatalf("want an error containing %q, got %v", tc.errHas, err)
			}
		})
	}
	t.Setenv("DESKBOX_TOOL_DIR", "")
	if err := run(); err == nil {
		t.Error("run without DESKBOX_TOOL_DIR must fail")
	}
	t.Setenv("DESKBOX_TOOL_DIR", t.TempDir())
	if err := run(); err == nil {
		t.Error("run without shim.yaml must fail")
	}
}

func fieldsOf(t *testing.T, text string) []string {
	t.Helper()
	tmpl, err := template.New("x").Funcs(templateFuncs).Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return referencedFields(tmpl.Tree.Root)
}

// BUG: an absent optional field used bare ({{.opt}}) renders "<no value>",
// not "". The comment on renderTemplate says missingkey=zero makes it empty,
// but for a map[string]any the zero value is nil, which text/template prints
// as "<no value>"; that literal string then reaches the command as an
// argument (and is not dropped as an empty element).
func TestAbsentOptionalFieldRendersEmpty(t *testing.T) {
	for _, c := range []struct{ tmpl, want string }{
		{"{{.missing}}", ""},
		{"--x={{.missing}}", "--x="},
		{"{{if .missing}}-i{{end}}", ""},
		{"{{.missing}}{{.present}}", "p"},
	} {
		got, err := renderTemplate("t", c.tmpl, map[string]any{"present": "p"})
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.tmpl, got, err, c.want)
		}
	}
	argv, err := buildArgv(&Config{Exec: []any{"cmd", "{{.missing}}", "{{.present}}"}}, map[string]any{"present": "p"})
	if err != nil || strings.Join(argv, " ") != "cmd p" {
		t.Errorf("buildArgv: got %q, %v; want [cmd p]", argv, err)
	}
}
