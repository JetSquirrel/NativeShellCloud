// Package model parses the restricted cloud.ts subset into an IR.
//
// The parser never executes project code. It accepts only imports from
// 'nsh-cloud', one `export default` expression, object literals, member
// access, calls and string/number/boolean literals. Anything else is an error
// that carries the source position.
package model

import (
	"fmt"
	"strings"
	"unicode"
)

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tString
	tNumber
	tPunct
)

type token struct {
	kind tokKind
	text string
	pos  Pos
}

// Pos is a 1-based line and column in cloud.ts.
type Pos struct{ Line, Col int }

func (p Pos) String() string { return fmt.Sprintf("%d:%d", p.Line, p.Col) }

// SyntaxError points at the offending source position.
type SyntaxError struct {
	File string
	Pos  Pos
	Msg  string
}

func (e *SyntaxError) Error() string { return fmt.Sprintf("%s:%s: %s", e.File, e.Pos, e.Msg) }

func lex(file, src string) ([]token, error) {
	var toks []token
	rs := []rune(src)
	line, col := 1, 1
	i := 0
	adv := func() rune {
		r := rs[i]
		i++
		if r == '\n' {
			line++
			col = 1
		} else {
			col++
		}
		return r
	}
	errAt := func(p Pos, f string, a ...any) error {
		return &SyntaxError{File: file, Pos: p, Msg: fmt.Sprintf(f, a...)}
	}
	for i < len(rs) {
		r := rs[i]
		p := Pos{line, col}
		switch {
		case unicode.IsSpace(r):
			adv()
		case r == '/' && i+1 < len(rs) && rs[i+1] == '/':
			for i < len(rs) && rs[i] != '\n' {
				adv()
			}
		case r == '/' && i+1 < len(rs) && rs[i+1] == '*':
			adv()
			adv()
			for {
				if i+1 >= len(rs) {
					return nil, errAt(p, "unterminated comment")
				}
				if rs[i] == '*' && rs[i+1] == '/' {
					adv()
					adv()
					break
				}
				adv()
			}
		case r == '_' || r == '$' || unicode.IsLetter(r):
			var b strings.Builder
			for i < len(rs) && (rs[i] == '_' || rs[i] == '$' || unicode.IsLetter(rs[i]) || unicode.IsDigit(rs[i])) {
				b.WriteRune(adv())
			}
			toks = append(toks, token{tIdent, b.String(), p})
		case unicode.IsDigit(r):
			var b strings.Builder
			for i < len(rs) && unicode.IsDigit(rs[i]) {
				b.WriteRune(adv())
			}
			if i < len(rs) && (rs[i] == '.' && i+1 < len(rs) && unicode.IsDigit(rs[i+1]) || rs[i] == 'e' || rs[i] == 'x' || rs[i] == 'n') {
				return nil, errAt(p, "only non-negative integer literals are allowed")
			}
			toks = append(toks, token{tNumber, b.String(), p})
		case r == '\'' || r == '"':
			q := adv()
			var b strings.Builder
			for {
				if i >= len(rs) || rs[i] == '\n' {
					return nil, errAt(p, "unterminated string")
				}
				c := adv()
				if c == q {
					break
				}
				if c == '\\' {
					if i >= len(rs) {
						return nil, errAt(p, "unterminated string")
					}
					e := adv()
					switch e {
					case '\\', '\'', '"':
						b.WriteRune(e)
					case 'n':
						b.WriteRune('\n')
					case 't':
						b.WriteRune('\t')
					default:
						return nil, errAt(Pos{line, col - 2}, "unsupported escape \\%c", e)
					}
					continue
				}
				b.WriteRune(c)
			}
			toks = append(toks, token{tString, b.String(), p})
		case strings.ContainsRune("{}()[].,:;", r):
			adv()
			toks = append(toks, token{tPunct, string(r), p})
		case r == '`':
			return nil, errAt(p, "template literals are not allowed in cloud.ts")
		default:
			return nil, errAt(p, "unsupported syntax %q: cloud.ts allows only declarations, not code", string(r))
		}
	}
	toks = append(toks, token{tEOF, "", Pos{line, col}})
	return toks, nil
}
