package schema

import (
	"bufio"
	"bytes"
	"go/ast"
	"go/doc/comment"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"reflect"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"
)

// SourceDocs reads doc comments from the Go source of the module in a
// directory, a package at a time as the schema reaches its types.
type SourceDocs struct {
	fsys     fs.FS
	module   string
	packages map[string]*packageDocs
}

// packageDocs are the doc comments of one package, by type name and by
// "<type>.<field>".
type packageDocs struct {
	types  map[string]string
	fields map[string]string
}

// NewSourceDocs reads the doc comments of the module whose go.mod is at the
// root of fsys.
func NewSourceDocs(fsys fs.FS) (*SourceDocs, error) {
	data, err := fs.ReadFile(fsys, "go.mod")
	if err != nil {
		return nil, errors.Wrap(err, "could not read go.mod")
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		if module, ok := strings.CutPrefix(scanner.Text(), "module "); ok {
			return &SourceDocs{fsys: fsys, module: strings.TrimSpace(module), packages: map[string]*packageDocs{}}, nil
		}
	}

	return nil, errors.New("go.mod names no module")
}

// Type returns the doc comment of a named type.
func (d *SourceDocs) Type(t reflect.Type) (string, error) {
	p, err := d.load(t.PkgPath())
	if err != nil {
		return "", err
	}

	return p.types[t.Name()], nil
}

// Field returns the doc comment of a field of a struct.
func (d *SourceDocs) Field(t reflect.Type, field string) (string, error) {
	p, err := d.load(t.PkgPath())
	if err != nil {
		return "", err
	}

	return p.fields[t.Name()+"."+field], nil
}

func (d *SourceDocs) load(pkgPath string) (*packageDocs, error) {
	if p, ok := d.packages[pkgPath]; ok {
		return p, nil
	}

	dir, ok := strings.CutPrefix(pkgPath, d.module+"/")
	if !ok {
		return nil, errors.New("package %s is not of module %s", pkgPath, d.module)
	}

	entries, err := fs.ReadDir(d.fsys, dir)
	if err != nil {
		return nil, errors.Wrap(err, "could not read package %s", pkgPath)
	}

	p := &packageDocs{types: map[string]string{}, fields: map[string]string{}}
	fset := token.NewFileSet()

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}

		src, err := fs.ReadFile(d.fsys, path.Join(dir, name))
		if err != nil {
			return nil, errors.Wrap(err, "could not read %s", name)
		}

		file, err := parser.ParseFile(fset, path.Join(dir, name), src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, errors.Wrap(err, "could not parse %s", name)
		}

		p.add(file)
	}

	d.packages[pkgPath] = p

	return p, nil
}

// add takes the doc comments of the types a file declares and of their
// fields.
func (p *packageDocs) add(file *ast.File) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}

		for _, spec := range gen.Specs {
			if ts, ok := spec.(*ast.TypeSpec); ok {
				p.addType(gen, ts)
			}
		}
	}
}

// addType takes the doc comment of one type, and of its fields when it is
// a struct. A type declared alone has its comment above the type keyword.
func (p *packageDocs) addType(gen *ast.GenDecl, ts *ast.TypeSpec) {
	doc := ts.Doc
	if doc == nil && len(gen.Specs) == 1 {
		doc = gen.Doc
	}

	p.types[ts.Name.Name] = text(doc)

	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return
	}

	for _, field := range st.Fields.List {
		doc := field.Doc
		if doc == nil {
			doc = field.Comment
		}

		for _, name := range field.Names {
			p.fields[ts.Name.Name+"."+name.Name] = text(doc)
		}
	}
}

// text renders a doc comment as plain text: each paragraph on one line, as
// an editor wraps a description itself, and a blank line between two.
func text(doc *ast.CommentGroup) string {
	if doc == nil {
		return ""
	}

	var p comment.Parser

	printer := comment.Printer{TextWidth: -1}

	return strings.TrimSpace(string(printer.Text(p.Parse(doc.Text()))))
}
