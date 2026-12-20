package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// The runtimes of the e2e suite, the values of E2E_RUNTIME.
const (
	runtimeNative    = "native"
	runtimeContainer = "container"
	runtimeBuild     = "build"
)

// runtimeOverrides holds the runtimes of the tests the index cannot tell
// from the code. Each takes its machine from image.machine or
// prebuilt.machine, and the method launches a machine of either runtime by
// the source it is called on, which is a value the index does not follow.
var runtimeOverrides = map[string][]string{
	"TestDeluge":       {runtimeContainer},
	"TestHostPodman":   {runtimeContainer},
	"TestTransmission": {runtimeNative},
}

// suiteTest is one top-level test of the e2e suite.
type suiteTest struct {
	Name string
	File string
	// Recipes is the list the test gives uses first thing. It is empty for
	// an engine test, which lists none, and for a catalog test.
	Recipes []string
	// Catalog marks a test that lists its recipes in a subtest per recipe of
	// the catalog, as TestRecipe does. With EachSource, the subtest of a
	// recipe is <test>/<source>/<recipe>, and it counts as the recipe's own
	// test on the runtime of the source.
	Catalog bool
	// EachSource marks a test that runs once per source, a subtest each:
	// prebuilt on the native runtime and image on the container runtime.
	EachSource bool
	Runtimes   []string
	// files are the files of the suite whose code the test reaches.
	files map[string]bool
}

// engine reports whether the test lists no recipe, so that only a run that
// is held to no recipe runs it.
func (t *suiteTest) engine() bool {
	return len(t.Recipes) == 0 && !t.Catalog
}

func (t *suiteTest) runsOn(runtime string) bool {
	return slices.Contains(t.Runtimes, runtime)
}

// suite indexes the e2e suite: what each test lists with uses, which
// runtimes it runs on, and which files of the suite its code reaches. It reads
// the code and runs nothing, so a test the index gets wrong is caught by its
// own unit test against the suite.
type suite struct {
	tests map[string]*suiteTest
}

// declaration is one package-level name of the suite: a function, a method,
// a variable, a constant or a type.
type declaration struct {
	file string
	node ast.Node
	// value is the expression a variable or a constant is set to.
	value ast.Expr
	refs  []string
	// runtimes are the runtimes the declaration hands to only.
	runtimes []string
}

type suiteIndexer struct {
	decls   map[string]*declaration
	methods map[string][]string
	imports map[string]map[string]bool
}

// indexSuite reads every _test.go file at the root of fsys.
func indexSuite(fsys fs.FS) (*suite, error) {
	ix := &suiteIndexer{
		decls:   map[string]*declaration{},
		methods: map[string][]string{},
		imports: map[string]map[string]bool{},
	}

	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, errors.Wrap(err, "could not list the e2e suite")
	}

	files := map[string]*ast.File{}
	fset := token.NewFileSet()

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}

		src, err := fs.ReadFile(fsys, entry.Name())
		if err != nil {
			return nil, errors.Wrap(err, "could not read e2e file: %s", entry.Name())
		}

		f, err := parser.ParseFile(fset, entry.Name(), src, parser.SkipObjectResolution)
		if err != nil {
			return nil, errors.Wrap(err, "could not parse e2e file: %s", entry.Name())
		}

		files[entry.Name()] = f
		ix.declare(entry.Name(), f)
	}

	for _, d := range ix.decls {
		d.refs = ix.references(d)
		d.runtimes = ix.onlyRuntimes(d)
	}

	s := &suite{tests: map[string]*suiteTest{}}

	for _, name := range slices.Sorted(maps.Keys(files)) {
		for _, decl := range files[name].Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !isTest(fn) {
				continue
			}

			t, err := ix.test(name, fn)
			if err != nil {
				return nil, err
			}

			s.tests[t.Name] = t
		}
	}

	return s, nil
}

func isTest(fn *ast.FuncDecl) bool {
	name := fn.Name.Name
	if !strings.HasPrefix(name, "Test") || name == "TestMain" || len(fn.Type.Params.List) != 1 {
		return false
	}

	star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}

	sel, ok := star.X.(*ast.SelectorExpr)

	return ok && sel.Sel.Name == "T"
}

// declare records the package-level names of a file.
func (ix *suiteIndexer) declare(file string, f *ast.File) {
	imports := map[string]bool{}

	for _, spec := range f.Imports {
		name := path.Base(strings.Trim(spec.Path.Value, `"`))
		if spec.Name != nil {
			name = spec.Name.Name
		}

		// encoding/json/v2 is imported as json.
		if _, err := strconv.Atoi(strings.TrimPrefix(name, "v")); err == nil && spec.Name == nil {
			name = path.Base(path.Dir(strings.Trim(spec.Path.Value, `"`)))
		}

		imports[name] = true
	}

	ix.imports[file] = imports

	for _, decl := range f.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			key := "func " + decl.Name.Name
			if decl.Recv != nil {
				key = "method " + receiverName(decl) + "." + decl.Name.Name
				ix.methods[decl.Name.Name] = append(ix.methods[decl.Name.Name], key)
			}

			ix.decls[key] = &declaration{file: file, node: decl}
		case *ast.GenDecl:
			ix.declareGen(file, decl)
		}
	}
}

func (ix *suiteIndexer) declareGen(file string, decl *ast.GenDecl) {
	for _, spec := range decl.Specs {
		switch spec := spec.(type) {
		case *ast.TypeSpec:
			ix.decls["name "+spec.Name.Name] = &declaration{file: file, node: spec}
		case *ast.ValueSpec:
			for i, name := range spec.Names {
				d := &declaration{file: file, node: spec}
				if i < len(spec.Values) {
					d.value = spec.Values[i]
				}

				ix.decls["name "+name.Name] = d
			}
		}
	}
}

func receiverName(fn *ast.FuncDecl) string {
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}

	if ident, ok := recv.(*ast.Ident); ok {
		return ident.Name
	}

	return "?"
}

// lookup returns the key of the declaration an identifier names, if it
// names one of the package's.
func (ix *suiteIndexer) lookup(name string) (string, bool) {
	for _, key := range []string{"func " + name, "name " + name} {
		if _, ok := ix.decls[key]; ok {
			return key, true
		}
	}

	return "", false
}

// references returns the declarations d names: every function, variable,
// constant and type of the package, and every method whose name a selector
// calls, since the index does not know the type of the value it is called
// on. A local name that shadows a package-level one counts too, which only
// widens what a test reaches.
func (ix *suiteIndexer) references(d *declaration) []string {
	var refs []string

	imports := ix.imports[d.file]

	var visit func(n ast.Node) bool

	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok && imports[x.Name] {
				return false
			}

			refs = append(refs, ix.methods[n.Sel.Name]...)
			ast.Inspect(n.X, visit)

			return false
		case *ast.Ident:
			if key, ok := ix.lookup(n.Name); ok {
				refs = append(refs, key)
			}
		}

		return true
	}

	switch node := d.node.(type) {
	case *ast.FuncDecl:
		if node.Body != nil {
			ast.Inspect(node.Body, visit)
		}
	default:
		ast.Inspect(node, visit)
	}

	return refs
}

// onlyRuntimes returns the runtimes a function hands to only, which skips a
// test of another runtime: launch, launchNesting and buildMachine each call
// it with theirs.
func (ix *suiteIndexer) onlyRuntimes(d *declaration) []string {
	fn, ok := d.node.(*ast.FuncDecl)
	if !ok || fn.Body == nil {
		return nil
	}

	var runtimes []string

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isCallTo(call, "only") || len(call.Args) != 2 {
			return true
		}

		if values, ok := ix.strings(call.Args[1]); ok {
			runtimes = append(runtimes, values...)
		}

		return true
	})

	return runtimes
}

func isCallTo(call *ast.CallExpr, name string) bool {
	ident, ok := call.Fun.(*ast.Ident)

	return ok && ident.Name == name
}

// test indexes one top-level test.
func (ix *suiteIndexer) test(file string, fn *ast.FuncDecl) (*suiteTest, error) {
	t := &suiteTest{Name: fn.Name.Name, File: file, files: map[string]bool{}}

	reached := ix.reach("func " + t.Name)

	runtimes := map[string]bool{}

	for key := range reached {
		d := ix.decls[key]
		t.files[d.file] = true

		for _, runtime := range d.runtimes {
			runtimes[runtime] = true
		}
	}

	if listed, ok := firstUses(fn); ok {
		recipes, resolved := ix.list(listed)
		if !resolved {
			return nil, errors.New("could not read the recipes %s lists with uses in %s", t.Name, file)
		}

		t.Recipes = recipes
	} else if reached["func uses"] || reached["func usesAbout"] {
		t.Catalog = true
	}

	t.EachSource = callsDirectly(fn, "eachSource")
	if t.EachSource {
		runtimes[runtimeNative] = true
		runtimes[runtimeContainer] = true
	}

	t.Runtimes = slices.Sorted(maps.Keys(runtimes))
	if override, ok := runtimeOverrides[t.Name]; ok {
		t.Runtimes = override
	}

	return t, nil
}

// reach returns every declaration the one of key reaches, itself included.
func (ix *suiteIndexer) reach(key string) map[string]bool {
	seen := map[string]bool{}
	queue := []string{key}

	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]

		if seen[next] {
			continue
		}

		d, ok := ix.decls[next]
		if !ok {
			continue
		}

		seen[next] = true

		queue = append(queue, d.refs...)
	}

	return seen
}

// firstUses returns the arguments after t of the uses a test calls as a
// statement of its own body.
func firstUses(fn *ast.FuncDecl) ([]ast.Expr, bool) {
	for _, stmt := range fn.Body.List {
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}

		call, ok := expr.X.(*ast.CallExpr)
		if ok && isCallTo(call, "uses") && len(call.Args) > 1 {
			return call.Args[1:], true
		}
	}

	return nil, false
}

func callsDirectly(fn *ast.FuncDecl, name string) bool {
	for _, stmt := range fn.Body.List {
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}

		if call, ok := expr.X.(*ast.CallExpr); ok && isCallTo(call, name) {
			return true
		}
	}

	return false
}

// list resolves the arguments of a uses call.
func (ix *suiteIndexer) list(args []ast.Expr) ([]string, bool) {
	var recipes []string

	for _, arg := range args {
		values, ok := ix.strings(arg)
		if !ok {
			return nil, false
		}

		recipes = append(recipes, values...)
	}

	return recipes, true
}

// strings resolves an expression to the strings it holds: a string literal,
// a constant or variable set to one, a []string literal, or an append of
// those.
func (ix *suiteIndexer) strings(expr ast.Expr) ([]string, bool) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		value, err := strconv.Unquote(expr.Value)

		return []string{value}, err == nil
	case *ast.Ident:
		d, ok := ix.decls["name "+expr.Name]
		if !ok || d.value == nil {
			return nil, false
		}

		return ix.strings(d.value)
	case *ast.CompositeLit:
		return ix.list(expr.Elts)
	case *ast.CallExpr:
		if !isCallTo(expr, "append") {
			return nil, false
		}

		return ix.list(expr.Args)
	default:
		return nil, false
	}
}

// reaching returns the tests whose code reaches a file of the suite, sorted
// by name.
func (s *suite) reaching(file string) []*suiteTest {
	var tests []*suiteTest

	for _, name := range slices.Sorted(maps.Keys(s.tests)) {
		if t := s.tests[name]; t.files[file] {
			tests = append(tests, t)
		}
	}

	return tests
}

// test returns a test by its name.
func (s *suite) test(name string) (*suiteTest, bool) {
	t, ok := s.tests[name]

	return t, ok
}

// sorted returns every test, sorted by name.
func (s *suite) sorted() []*suiteTest {
	tests := make([]*suiteTest, 0, len(s.tests))
	for _, name := range slices.Sorted(maps.Keys(s.tests)) {
		tests = append(tests, s.tests[name])
	}

	return tests
}

// ownTest returns the name of a recipe's own test of a kind: Test<Recipe>,
// or Test<Recipe>Build, such as TestQbittorrent and TestQbittorrentBuild.
func ownTest(recipe, suffix string) string {
	var b strings.Builder

	b.WriteString("Test")

	upper := true

	for _, r := range recipe {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			upper = true

			continue
		}

		if upper {
			r = []rune(strings.ToUpper(string(r)))[0]
			upper = false
		}

		b.WriteRune(r)
	}

	b.WriteString(suffix)

	return b.String()
}
