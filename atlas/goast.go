//go:build ignore

// goast walks every Go package in the repo and prints the graph as JSON on stdout:
// functions, methods and types with their source, and the calls between them.
// Calls are resolved by syntax plus a little type tracking (receivers, params,
// struct fields, constructor results); a call through an interface links to
// every method of that name in the package.
//
//	go run atlas/goast.go            (from the repo root)
package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const module = "deskbox/agent-desk"

type Sym struct {
	ID     string `json:"id"`
	File   string `json:"file"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Line   int    `json:"line"`
	End    int    `json:"end"`
	Sig    string `json:"sig"`
	Doc    string `json:"doc"`
	Parent string `json:"parent,omitempty"`
	Src    string `json:"src"`
	Route  string `json:"route,omitempty"`
}

type File struct {
	ID    string `json:"id"`
	Lines int    `json:"lines"`
	Head  string `json:"head"`
}

type pkg struct {
	dir    string
	funcs  map[string]*Sym            // top-level functions
	meths  map[string]map[string]*Sym // type -> method -> sym
	fields map[string]map[string]string
	ifaces map[string]bool
	result map[string]string // function -> named result type
	types  map[string]bool
}

var (
	fset  = token.NewFileSet()
	pkgs  = map[string]*pkg{}
	syms  []*Sym
	calls = map[[2]string]bool{}
	srcs  = map[string][]byte{}
	mod   = map[string]map[string]bool{} // file -> names used outside any function
)

func typeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return typeName(t.X)
	}
	return ""
}

func text(file string, a, b token.Pos) string {
	s := srcs[file]
	return string(s[fset.Position(a).Offset:fset.Position(b).Offset])
}

func firstPara(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "\n\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 500 {
		s = s[:500] + "…"
	}
	return s
}

func main() {
	out, err := exec.Command("git", "ls-files", "*.go").Output()
	if err != nil {
		panic(err)
	}
	var paths []string
	for _, p := range strings.Fields(string(out)) {
		if !strings.HasPrefix(p, "atlas/") {
			paths = append(paths, p)
		}
	}
	files := map[string]*ast.File{}
	var fl []File
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			panic(err)
		}
		srcs[p] = b
		f, err := parser.ParseFile(fset, p, b, parser.ParseComments)
		if err != nil {
			panic(err)
		}
		files[p] = f
		head := ""
		if f.Doc != nil {
			head = firstPara(f.Doc.Text())
		}
		fl = append(fl, File{ID: p, Lines: strings.Count(string(b), "\n") + 1, Head: head})
		dir := filepath.Dir(p)
		if pkgs[dir] == nil {
			pkgs[dir] = &pkg{dir: dir, funcs: map[string]*Sym{}, meths: map[string]map[string]*Sym{},
				fields: map[string]map[string]string{}, ifaces: map[string]bool{}, result: map[string]string{}, types: map[string]bool{}}
		}
	}
	// pass 1: declarations
	bodies := map[*Sym]*ast.FuncDecl{}
	for _, p := range paths {
		f, pk := files[p], pkgs[filepath.Dir(p)]
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				s := &Sym{File: p, Name: d.Name.Name, Kind: "function", Line: fset.Position(d.Pos()).Line, End: fset.Position(d.End()).Line}
				start := d.Pos()
				if d.Doc != nil {
					s.Doc = firstPara(d.Doc.Text())
				}
				hdrEnd := d.Type.End()
				s.Sig = strings.Join(strings.Fields(text(p, start, hdrEnd)), " ")
				s.Src = text(p, start, d.End())
				if d.Recv != nil && len(d.Recv.List) > 0 {
					s.Kind, s.Parent = "method", typeName(d.Recv.List[0].Type)
					if pk.meths[s.Parent] == nil {
						pk.meths[s.Parent] = map[string]*Sym{}
					}
					pk.meths[s.Parent][s.Name] = s
				} else {
					pk.funcs[s.Name] = s
					if d.Type.Results != nil && len(d.Type.Results.List) > 0 {
						pk.result[s.Name] = typeName(d.Type.Results.List[0].Type)
					}
				}
				syms = append(syms, s)
				bodies[s] = d
			case *ast.GenDecl:
				for _, sp := range d.Specs {
					if ts, ok := sp.(*ast.TypeSpec); ok {
						kind := ""
						pk.types[ts.Name.Name] = true
						switch t := ts.Type.(type) {
						case *ast.StructType:
							kind = "type"
							m := map[string]string{}
							for _, fld := range t.Fields.List {
								for _, n := range fld.Names {
									m[n.Name] = typeName(fld.Type)
								}
							}
							pk.fields[ts.Name.Name] = m
						case *ast.InterfaceType:
							kind = "type"
							pk.ifaces[ts.Name.Name] = true
						}
						if kind == "" {
							continue
						}
						doc := ts.Doc
						if doc == nil {
							doc = d.Doc
						}
						s := &Sym{File: p, Name: ts.Name.Name, Kind: kind, Line: fset.Position(ts.Pos()).Line, End: fset.Position(ts.End()).Line}
						if doc != nil {
							s.Doc = firstPara(doc.Text())
						}
						s.Sig = "type " + ts.Name.Name
						if pk.ifaces[ts.Name.Name] {
							s.Sig += " interface"
						} else {
							s.Sig += " struct"
						}
						s.Src = text(p, ts.Pos(), ts.End())
						syms = append(syms, s)
					} else if vs, ok := sp.(*ast.ValueSpec); ok {
						for _, v := range vs.Values {
							ast.Inspect(v, func(n ast.Node) bool {
								if id, ok := n.(*ast.Ident); ok {
									if mod[p] == nil {
										mod[p] = map[string]bool{}
									}
									mod[p][id.Name] = true
								}
								return true
							})
						}
					}
				}
			}
		}
	}
	for _, s := range syms {
		s.ID = s.File + "#" + s.Name + "@" + strconv.Itoa(s.Line)
		if s.Parent != "" {
			s.ID = s.File + "#" + s.Parent + "." + s.Name + "@" + strconv.Itoa(s.Line)
		}
	}
	// pass 2: calls and references
	for s, d := range bodies {
		if d.Body == nil {
			continue
		}
		f, pk := files[s.File], pkgs[filepath.Dir(s.File)]
		imports := map[string]string{}
		for _, im := range f.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			name := filepath.Base(path)
			if im.Name != nil {
				name = im.Name.Name
			}
			if strings.HasPrefix(path, module+"/") {
				imports[name] = strings.TrimPrefix(path, module+"/")
			} else {
				imports[name] = "" // stdlib or third party: known, not ours
			}
		}
		vars := map[string]string{}
		addField := func(fl *ast.FieldList) {
			if fl == nil {
				return
			}
			for _, x := range fl.List {
				for _, n := range x.Names {
					vars[n.Name] = typeName(x.Type)
				}
			}
		}
		addField(d.Recv)
		addField(d.Type.Params)
		var typeOf func(e ast.Expr) string
		typeOf = func(e ast.Expr) string {
			switch e := e.(type) {
			case *ast.Ident:
				return vars[e.Name]
			case *ast.ParenExpr:
				return typeOf(e.X)
			case *ast.StarExpr:
				return typeOf(e.X)
			case *ast.UnaryExpr:
				return typeOf(e.X)
			case *ast.CompositeLit:
				return typeName(e.Type)
			case *ast.SelectorExpr:
				if t := typeOf(e.X); t != "" {
					return pk.fields[t][e.Sel.Name]
				}
			case *ast.CallExpr:
				if id, ok := e.Fun.(*ast.Ident); ok {
					if pk.types[id.Name] {
						return id.Name
					}
					return pk.result[id.Name]
				}
			}
			return ""
		}
		link := func(t *Sym) {
			if t != nil && t != s {
				calls[[2]string{s.ID, t.ID}] = true
			}
		}
		ast.Inspect(d.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) == len(n.Rhs) {
					for i, l := range n.Lhs {
						if id, ok := l.(*ast.Ident); ok {
							if t := typeOf(n.Rhs[i]); t != "" {
								vars[id.Name] = t
							}
						}
					}
				} else if len(n.Rhs) == 1 {
					if id, ok := n.Lhs[0].(*ast.Ident); ok {
						if t := typeOf(n.Rhs[0]); t != "" {
							vars[id.Name] = t
						}
					}
				}
			case *ast.ValueSpec:
				for i, nm := range n.Names {
					if n.Type != nil {
						vars[nm.Name] = typeName(n.Type)
					} else if i < len(n.Values) {
						vars[nm.Name] = typeOf(n.Values[i])
					}
				}
			case *ast.Ident:
				if t := pk.funcs[n.Name]; t != nil && vars[n.Name] == "" {
					link(t)
				}
			case *ast.SelectorExpr:
				if x, ok := n.X.(*ast.Ident); ok {
					if dir, isImp := imports[x.Name]; isImp && vars[x.Name] == "" {
						if dir != "" && pkgs[dir] != nil {
							link(pkgs[dir].funcs[n.Sel.Name])
						}
						return true
					}
				}
				name := n.Sel.Name
				if t := typeOf(n.X); t != "" {
					if pk.ifaces[t] {
						for _, ms := range pk.meths {
							link(ms[name])
						}
						return true
					}
					if m := pk.meths[t][name]; m != nil {
						link(m)
						return true
					}
					if _, isField := pk.fields[t][name]; isField {
						return true
					}
				}
				// fallback: a method name defined on exactly one type in this package
				var only *Sym
				count := 0
				for _, ms := range pk.meths {
					if m := ms[name]; m != nil {
						only, count = m, count+1
					}
				}
				if count == 1 && len(name) > 3 {
					link(only)
				}
			}
			return true
		})
		// routes: mux.HandleFunc("GET /x", d.handleX)
		ast.Inspect(d.Body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) != 2 {
				return true
			}
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "HandleFunc" {
				lit, ok1 := c.Args[0].(*ast.BasicLit)
				h, ok2 := c.Args[1].(*ast.SelectorExpr)
				if ok1 && ok2 {
					route, _ := strconv.Unquote(lit.Value)
					if m := pk.meths[typeOf(h.X)][h.Sel.Name]; m != nil {
						if m.Route != "" {
							m.Route += ", "
						}
						m.Route += route
					}
				}
			}
			return true
		})
	}
	var cl [][2]string
	for k := range calls {
		cl = append(cl, k)
	}
	sort.Slice(cl, func(i, j int) bool { return cl[i][0]+cl[i][1] < cl[j][0]+cl[j][1] })
	modcalls := map[string][]string{}
	for f, m := range mod {
		for n := range m {
			modcalls[f] = append(modcalls[f], n)
		}
		sort.Strings(modcalls[f])
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.Encode(map[string]any{"files": fl, "symbols": syms, "calls": cl, "modcalls": modcalls})
}
