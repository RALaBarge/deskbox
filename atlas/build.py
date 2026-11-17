"""Build docs/atlas/index.html, the DeskBox Atlas.

    python3 atlas/build.py                      (from anywhere; needs go on PATH)
    python3 atlas/build.py --fragment FILE      (also write the page without its document skeleton)

Go comes from goast.go (go/ast, calls resolved with light type tracking). The
tools' Python is read with the ast module; tcs.yaml, shell and the rest are
listed as files. runtime.json (services and flows) and linear.json (the
step-by-step walk) are written by hand; every symbol linear.json names must
exist, or the build stops.
"""
import ast, json, os, re, subprocess, sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
sh = lambda *a: subprocess.run(a, cwd=ROOT, capture_output=True, text=True, check=True).stdout

# ---------- Go
g = json.loads(sh("go", "run", "atlas/goast.go"))
files = {f["id"]: f for f in g["files"]}
symbols, calls, modcalls = g["symbols"], [tuple(c) for c in g["calls"]], g["modcalls"]

# ---------- everything else git tracks (Python by AST, the rest as plain files)
PY_PENDING = []            # (file, symbol, node, class, imported names) to resolve once all files are read
SKIP = (".md", ".sum", ".gitignore", "LICENSE")
for p in sh("git", "ls-files").split():
    if p in files or p.startswith(("atlas/", "docs/", ".")) or p.endswith(SKIP) or p == "LICENSE":
        continue
    text = open(os.path.join(ROOT, p), encoding="utf-8", errors="replace").read()
    head = ""
    m = re.search(r"^summary:\s*\|?\s*\n?\s*(.+)", text, re.M) if p.endswith(".yaml") else None
    if m:
        head = m.group(1).strip()
    files[p] = {"id": p, "lines": text.count("\n") + 1, "head": head}
    first = text.split("\n", 1)[0]
    if not (p.endswith(".py") or "python" in first):
        if not head:
            com = [l.lstrip("# ").strip() for l in text.split("\n")[:8] if l.startswith("#") and not l.startswith("#!")]
            files[p]["head"] = " ".join(com)[:300]
        continue
    try:
        tree = ast.parse(text)
    except SyntaxError:
        continue
    files[p]["head"] = (ast.get_docstring(tree) or "").split("\n\n")[0].replace("\n", " ")[:300]
    lines = text.split("\n")
    local, imported = [], {}
    for n in tree.body:
        if isinstance(n, ast.ImportFrom) and n.module:
            for a in n.names:
                imported[a.asname or a.name] = os.path.join(os.path.dirname(p), n.module + ".py")
    def add(n, kind, parent=None):
        sig = ("def " if kind != "class" else "class ") + n.name
        if kind != "class":
            try: sig += "(" + ast.unparse(n.args) + ")"
            except Exception: pass
        s = {"id": f"{p}#{parent + '.' if parent else ''}{n.name}@{n.lineno}", "file": p, "name": n.name, "kind": kind,
             "line": n.lineno, "end": n.end_lineno, "sig": sig, "parent": parent,
             "doc": (ast.get_docstring(n) or "").split("\n\n")[0].replace("\n", " ")[:500],
             "src": "\n".join(lines[n.lineno - 1 - len(getattr(n, "decorator_list", [])):n.end_lineno])}
        symbols.append(s); local.append((s, n, parent))
    for n in tree.body:
        if isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef)): add(n, "function")
        elif isinstance(n, ast.ClassDef):
            add(n, "class")
            for m in n.body:
                if isinstance(m, (ast.FunctionDef, ast.AsyncFunctionDef)):
                    add(m, "method", n.name)
                    symbols[-1]["override"] = bool(n.bases)     # may be a callback the base class calls
    modcalls[p] = sorted({x.id for n in tree.body if not isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef))
                          for x in ast.walk(n) if isinstance(x, ast.Name)} |
                         {d.id for n in tree.body if isinstance(n, (ast.FunctionDef, ast.ClassDef)) for dd in n.decorator_list
                          for d in ast.walk(dd) if isinstance(d, ast.Name)})
    PY_PENDING.extend((p, s, n, parent, imported) for s, n, parent in local if s["kind"] != "class")

# resolve Python calls: same-file top-level names, self.method, and names imported from a sibling module
top = {(s["file"], s["name"]): s["id"] for s in symbols if s["file"].endswith(".py") and not s.get("parent")}
meth = {(s["file"], s["parent"], s["name"]): s["id"] for s in symbols if s["file"].endswith(".py") and s["parent"]}
for p, s, n, parent, imported in PY_PENDING:
    for c in ast.walk(n):
        t = None
        if isinstance(c, ast.Name) and isinstance(c.ctx, ast.Load):
            t = top.get((p, c.id)) or (imported.get(c.id) and top.get((imported[c.id], c.id)))
        elif isinstance(c, ast.Attribute) and isinstance(c.value, ast.Name) and c.value.id in ("self", "cls") and parent:
            t = meth.get((p, parent, c.attr))
        elif isinstance(c, ast.Attribute):          # obj.method(): a method name only one class in this file has
            hit = [i for (f, _, m), i in meth.items() if f == p and m == c.attr]
            t = hit[0] if len(hit) == 1 else None
        if t and t != s["id"]:
            calls.append((s["id"], t))
calls = sorted(set(calls))

# ---------- where each file sits: area / component
DESK = {"api": ["main", "posture", "settings", "config"], "contract": ["tools", "validator", "integrity", "preflight", "interpreter_pin", "strict"],
        "queue": ["queue", "queue_race"], "store": ["store", "store_sqlite", "store_postgres"], "sandbox": ["executor", "seccomp", "limits"]}
DESK_OF = {b: k for k, v in DESK.items() for b in v}
def place(p):
    parts = p.split("/")
    if parts[0] == "cmd" and parts[1] == "agent-desk":
        base = re.sub(r"_test$", "", parts[2][:-3])
        return "desk", "desk/" + DESK_OF[base]
    if parts[0] == "cmd": return {"tcs-shim": "shim", "tcs-verify": "verify"}[parts[1]], None
    if parts[0] == "internal": return "tcs", None
    if parts[0] == "tools" and len(parts) > 2: return "tools", "tools/" + parts[1]
    if parts[0] == "examples" and len(parts) > 3: return "examples", "examples/" + parts[2]
    return "root", None
LANG = {".go": "go", ".py": "python", ".sh": "shell", ".yaml": "yaml", ".mod": "go.mod"}
for f in files.values():
    f["area"], f["comp"] = place(f["id"])
    ext = os.path.splitext(f["id"])[1]
    first = open(os.path.join(ROOT, f["id"]), errors="replace").readline()
    f["lang"] = LANG.get(ext) or ("python" if "python" in first else "shell" if first.startswith("#!") and "sh" in first
                                  else "perl" if "perl" in first else "make" if f["id"] == "Makefile" else ext.lstrip(".") or "text")
    f["test"] = f["id"].endswith("_test.go")

# ---------- enrich: callers, reached from tests, nothing calls it
out, inn = {}, {}
for a, b in calls:
    out.setdefault(a, []).append(b); inn.setdefault(b, []).append(a)
byid = {s["id"]: s for s in symbols}
for s in symbols:
    s["test"] = files[s["file"]]["test"]
tests = [s["id"] for s in symbols if s["test"]]
reach, stack = set(tests), list(tests)
while stack:
    for b in out.get(stack.pop(), []):
        if b not in reach: reach.add(b); stack.append(b)
ENTRY = {"main", "init", "run", "Error", "String", "Write", "Close", "ServeHTTP"}
for s in symbols:
    s["callers"], s["callees"] = len(inn.get(s["id"], [])), len(out.get(s["id"], []))
    s["tested"] = s["id"] in reach and not s["test"]
    s["unused"] = bool(not s["test"] and not s.get("override") and s["kind"] in ("function", "method") and not s["callers"] and not s.get("route")
                       and s["name"] not in ENTRY and not s["name"].startswith(("Test", "Benchmark", "_", "do_"))
                       and s["name"] not in modcalls.get(s["file"], [])
                       and not (s["file"].endswith(".go") and s["name"][:1].isupper() and s["file"].startswith("internal/")))

# ---------- the linear walk: check every name it uses
def find(ref):
    path, name = ref.split("#")
    parent, _, name = name.rpartition(".")
    hits = [s["id"] for s in symbols if s["file"] == path and s["name"] == name and (s.get("parent") or "") == parent]
    if len(hits) != 1:
        sys.exit(f"linear.json: {ref} matches {len(hits)} symbols")
    return hits[0]
linear = json.load(open(os.path.join(HERE, "linear.json")))
for part in linear["parts"]:
    for st in part["steps"]:
        st["syms"] = [find(r) for r in st.get("syms", [])]
        for f in st.get("files", []):
            if f not in files: sys.exit(f"linear.json: no file {f}")
runtime = json.load(open(os.path.join(HERE, "runtime.json")))
for r in runtime["nodes"]:
    for f in r.get("files", []):
        if f not in files: sys.exit(f"runtime.json: {r['id']}: no file {f}")

graph = {"files": sorted(files.values(), key=lambda f: f["id"]), "symbols": symbols, "calls": calls,
         "meta": {"rev": sh("git", "rev-parse", "--short", "HEAD").strip(), "date": sh("git", "log", "-1", "--format=%cs").strip()}}
dump = lambda o: json.dumps(o, separators=(",", ":"), ensure_ascii=False).replace("</", "<\\/")
eng = open(os.path.join(HERE, "engine.js")).read()
for k, v in (("/*DATA*/null", graph), ("/*RUNTIME*/null", runtime), ("/*LINEAR*/null", linear)):
    assert k in eng, k
    eng = eng.replace(k, dump(v), 1)
libs = "".join(f'<script src="https://cdn.jsdelivr.net/npm/{u}"></script>\n' for u in [
    "three@0.147.0/build/three.min.js", "three@0.147.0/examples/js/controls/OrbitControls.js",
    "d3-dispatch@3.0.1/dist/d3-dispatch.min.js", "d3-quadtree@3.0.1/dist/d3-quadtree.min.js", "d3-timer@3.0.1/dist/d3-timer.min.js",
    "d3-binarytree@1.0.2/dist/d3-binarytree.min.js", "d3-octree@1.0.2/dist/d3-octree.min.js", "d3-force-3d@3.0.5/dist/d3-force-3d.min.js"])
frag = open(os.path.join(HERE, "template.html")).read().replace("<!--LIBS-->", libs).replace("/*ENGINE*/", eng)
if len(sys.argv) == 3 and sys.argv[1] == "--fragment":      # the page without a document skeleton, for hosts that add one
    from treeview import add_tree as _t; open(sys.argv[2], "w").write(_t(frag))
frag = frag.replace('<meta name="claude:viewport-fit-sides" content="cover">\n', "")
i = frag.index("</style>") + len("</style>")
page = ("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n"
        "<meta name=\"viewport\" content=\"width=device-width, initial-scale=1, viewport-fit=cover\">\n"
        "<style>body{margin:0}[hidden]{display:none!important}</style>\n" + frag[:i] + "\n</head>\n<body>\n" + frag[i:] + "</body>\n</html>\n")
from treeview import add_tree
page = add_tree(page)
dst = os.path.join(ROOT, "docs", "atlas", "index.html")
os.makedirs(os.path.dirname(dst), exist_ok=True)
open(dst, "w").write(page)
print(f"wrote docs/atlas/index.html {len(page) // 1024} KiB: {len(files)} files, {len(symbols)} symbols, {len(calls)} calls")
