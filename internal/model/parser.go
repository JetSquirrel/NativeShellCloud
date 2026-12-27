package model

import (
	"fmt"
	"strconv"
)

type nodeKind int

const (
	nIdent nodeKind = iota
	nString
	nNumber
	nBool
	nObject
	nArray // items are in args
	nMember
	nCall
)

type prop struct {
	key string
	pos Pos
	val *node
}

type node struct {
	kind   nodeKind
	pos    Pos
	name   string // ident name or member property
	str    string
	num    int
	b      bool
	props  []prop
	target *node   // member/call target
	args   []*node // call args
}

type parser struct {
	file    string
	toks    []token
	i       int
	imports map[string]bool
}

func (p *parser) peek() token { return p.toks[p.i] }
func (p *parser) next() token { t := p.toks[p.i]; p.i++; return t }

func (p *parser) errf(pos Pos, f string, a ...any) error {
	return &SyntaxError{File: p.file, Pos: pos, Msg: fmt.Sprintf(f, a...)}
}

func (p *parser) expectPunct(s string) (token, error) {
	t := p.next()
	if t.kind != tPunct || t.text != s {
		return t, p.errf(t.pos, "expected %q, found %q", s, t.text)
	}
	return t, nil
}

func (p *parser) isPunct(s string) bool {
	t := p.peek()
	return t.kind == tPunct && t.text == s
}

func (p *parser) skipSemi() {
	if p.isPunct(";") {
		p.next()
	}
}

// parseFile returns the `export default` expression.
func (p *parser) parseFile() (*node, error) {
	p.imports = map[string]bool{}
	for {
		t := p.peek()
		if t.kind == tIdent && t.text == "import" {
			if err := p.parseImport(); err != nil {
				return nil, err
			}
			continue
		}
		break
	}
	t := p.next()
	if t.kind != tIdent || t.text != "export" {
		return nil, p.errf(t.pos, "expected `export default app({...})`")
	}
	t = p.next()
	if t.kind != tIdent || t.text != "default" {
		return nil, p.errf(t.pos, "only `export default` is allowed")
	}
	e, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	p.skipSemi()
	if t := p.peek(); t.kind != tEOF {
		return nil, p.errf(t.pos, "unexpected %q after export default; cloud.ts holds a single declaration", t.text)
	}
	return e, nil
}

func (p *parser) parseImport() error {
	p.next() // import
	if _, err := p.expectPunct("{"); err != nil {
		return err
	}
	var names []token
	for !p.isPunct("}") {
		t := p.next()
		if t.kind != tIdent {
			return p.errf(t.pos, "expected imported name")
		}
		names = append(names, t)
		if p.isPunct(",") {
			p.next()
		}
	}
	p.next() // }
	t := p.next()
	if t.kind != tIdent || t.text != "from" {
		return p.errf(t.pos, "expected `from`")
	}
	src := p.next()
	if src.kind != tString || src.text != "nsh-cloud" {
		return p.errf(src.pos, "cloud.ts may import only from 'nsh-cloud'")
	}
	for _, n := range names {
		p.imports[n.text] = true
	}
	p.skipSemi()
	return nil
}

func (p *parser) parseExpr() (*node, error) {
	e, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch {
		case p.isPunct("."):
			p.next()
			t := p.next()
			if t.kind != tIdent {
				return nil, p.errf(t.pos, "expected property name")
			}
			e = &node{kind: nMember, pos: t.pos, name: t.text, target: e}
		case p.isPunct("("):
			open := p.next()
			var args []*node
			for !p.isPunct(")") {
				a, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				args = append(args, a)
				if p.isPunct(",") {
					p.next()
				} else if !p.isPunct(")") {
					return nil, p.errf(p.peek().pos, "expected `,` or `)`")
				}
			}
			p.next()
			e = &node{kind: nCall, pos: open.pos, target: e, args: args}
		default:
			return e, nil
		}
	}
}

func (p *parser) parsePrimary() (*node, error) {
	t := p.next()
	switch t.kind {
	case tString:
		return &node{kind: nString, pos: t.pos, str: t.text}, nil
	case tNumber:
		n, err := strconv.Atoi(t.text)
		if err != nil {
			return nil, p.errf(t.pos, "number out of range")
		}
		return &node{kind: nNumber, pos: t.pos, num: n}, nil
	case tIdent:
		switch t.text {
		case "true", "false":
			return &node{kind: nBool, pos: t.pos, b: t.text == "true"}, nil
		}
		if !p.imports[t.text] {
			return nil, p.errf(t.pos, "unknown identifier %q: only names imported from 'nsh-cloud' are allowed", t.text)
		}
		return &node{kind: nIdent, pos: t.pos, name: t.text}, nil
	case tPunct:
		if t.text == "{" {
			return p.parseObject(t.pos)
		}
		if t.text == "[" {
			arr := &node{kind: nArray, pos: t.pos}
			for !p.isPunct("]") {
				v, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				arr.args = append(arr.args, v)
				if p.isPunct(",") {
					p.next()
				} else if !p.isPunct("]") {
					return nil, p.errf(p.peek().pos, "expected `,` or `]`")
				}
			}
			p.next()
			return arr, nil
		}
	}
	return nil, p.errf(t.pos, "unexpected %q", t.text)
}

func (p *parser) parseObject(pos Pos) (*node, error) {
	obj := &node{kind: nObject, pos: pos}
	seen := map[string]bool{}
	for !p.isPunct("}") {
		k := p.next()
		if k.kind != tIdent && k.kind != tString {
			return nil, p.errf(k.pos, "expected property key")
		}
		if seen[k.text] {
			return nil, p.errf(k.pos, "duplicate key %q", k.text)
		}
		seen[k.text] = true
		if _, err := p.expectPunct(":"); err != nil {
			return nil, err
		}
		v, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		obj.props = append(obj.props, prop{key: k.text, pos: k.pos, val: v})
		if p.isPunct(",") {
			p.next()
		} else if !p.isPunct("}") {
			return nil, p.errf(p.peek().pos, "expected `,` or `}`")
		}
	}
	p.next()
	return obj, nil
}

// step is one link of a chain such as field.string().max(200).
// A call directly on the root ident (collection({...})) has an empty name.
type step struct {
	name string
	pos  Pos
	args []*node
	call bool
}

// flatten turns a.b(x).c(y) into root ident a and steps [b(x), c(y)].
// ok is false for anything that is not a chain on an imported ident.
func flatten(n *node) (root *node, steps []step, ok bool) {
	switch n.kind {
	case nIdent:
		return n, nil, true
	case nMember:
		r, s, ok := flatten(n.target)
		if !ok {
			return nil, nil, false
		}
		return r, append(s, step{name: n.name, pos: n.pos}), true
	case nCall:
		r, s, ok := flatten(n.target)
		if !ok {
			return nil, nil, false
		}
		if len(s) == 0 {
			return r, []step{{pos: n.pos, args: n.args, call: true}}, true
		}
		last := &s[len(s)-1]
		if last.call {
			return nil, nil, false
		}
		last.call = true
		last.args = n.args
		return r, s, true
	}
	return nil, nil, false
}
