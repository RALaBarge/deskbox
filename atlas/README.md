# DeskBox Atlas

A map of DeskBox: every file and function, the calls between them, and the pieces that run (listener,
contract gate, queue, store, executor, sandbox, tool). Two ways to read it:

- **3D** (Layers, Everything, Findings): opens on the running pieces and goes in a layer at a time,
  piece → files → a file's functions → a function's callers and callees.
- **Linear**: one tool call from POST to answer, step by step with the functions that run in order and
  their source; then startup, then tcs-verify / tcs-shim / -pin; then every file top to bottom.
  `index.html#linear` opens straight into it.

Built page: `docs/atlas/index.html`. Rebuild after code changes, from anywhere (needs `go`):

    python3 atlas/build.py

| File | What it is |
|---|---|
| `goast.go` | Reads the Go with `go/ast` (build-ignored; `go run atlas/goast.go`). Resolves calls across packages, through receivers, struct fields and interfaces; tags HTTP handlers with their route. |
| `build.py` | Adds the tools' Python (by `ast`) and the other tracked files, works out callers, test reach and "nothing calls this", checks `linear.json` and `runtime.json` against the code, and writes the page. |
| `runtime.json` | The running pieces and the flows between them, written by hand. |
| `linear.json` | The step-by-step walks, written by hand. A name that no longer exists stops the build. |
| `template.html`, `engine.js` | The page and its renderer (three.js, one instanced mesh for all nodes; d3-force-3d layout; the linear view). Adapted from the Enclave Atlas. |

Limits: calls are found by reading the code, so a call through a function value, over HTTP or into another
language is missing. "Reached by tests" counts Go tests only; nothing in this repo tests the tools' Python.
