package provider

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"nshc/internal/model"
)

// A kind is a platform ("cf"), or a platform and the database its
// collections are on ("aws/dynamodb"). Records made before aws had a second
// database say "aws" and mean PostgreSQL; people write and read that kind as
// "aws/postgres" (Spelling), and a bare "aws" as "aws, whichever database".
const (
	kindPostgres  = "aws"
	spellPostgres = "aws/postgres"
)

// Platform is the cloud a kind of target is on.
func Platform(kind string) string {
	p, _, _ := strings.Cut(kind, "/")
	return p
}

// Platforms lists the platforms, in order of preference.
func Platforms() []string {
	var out []string
	for _, k := range Order() {
		if p := Platform(k); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// Spelling is what a person writes after --target to get exactly kind.
func Spelling(kind string) string {
	if kind == kindPostgres {
		return spellPostgres
	}
	return kind
}

// Written lists everything --target takes: the platforms, and the kinds of
// those that have several.
func Written() []string {
	out := Platforms()
	for _, p := range Platforms() {
		if kinds := on(p); len(kinds) > 1 {
			for _, k := range kinds {
				out = append(out, Spelling(k))
			}
		}
	}
	return out
}

// on lists the kinds of a platform, in order of preference.
func on(platform string) []string {
	var out []string
	for _, k := range Order() {
		if Platform(k) == platform {
			out = append(out, k)
		}
	}
	return out
}

// Resolve turns what a person wrote after --target into a kind. A platform
// with one kind is that kind. On a platform with several, a kind written out
// is taken as it is; otherwise it is current, the kind of the target being
// updated, when that is on the platform; the operator's PostgreSQL server
// when NSHC_PG_URL names one; and else the cheapest that can run app (nil:
// any app). An unknown name is returned as it is, for Get to refuse.
func Resolve(written, current string, app *model.App, c Credentials) string {
	if written == spellPostgres {
		return kindPostgres
	}
	kinds := on(written)
	if len(kinds) < 2 {
		return written
	}
	if Platform(current) == written {
		return current
	}
	if written == Platform(kindPostgres) && c.Lookup("", KeyPGURL) != "" {
		return kindPostgres
	}
	for _, k := range kinds {
		if app == nil {
			return k
		}
		if bl, err := Check(app, []string{k}); err == nil && len(bl) == 0 {
			return k
		}
	}
	return kinds[0]
}

// ServiceOn is what one service is on one platform.
type ServiceOn struct {
	Platform string `json:"platform"`
	// Native names the cloud products it is built on, one per kind of the
	// platform where they differ, the default first.
	Native []string `json:"native"`
}

// ServiceRow is one service and what it is on each platform.
type ServiceRow struct {
	model.Service
	On []ServiceOn `json:"on"`
	// Only lists, for a way of declaring it that not every kind can run,
	// the kinds that can.
	Only map[string][]string `json:"only,omitempty"`
}

// Services is what cloud.ts declares, and what holds it up on each platform.
// It is read from the capability sets deploy decides by.
func Services() []ServiceRow {
	var out []ServiceRow
	for _, svc := range model.Services {
		row := ServiceRow{Service: svc}
		for _, p := range Platforms() {
			so := ServiceOn{Platform: p}
			for _, k := range on(p) {
				if n := registry[k].Caps().Native[svc.Name]; n != "" && !slices.Contains(so.Native, n) {
					so.Native = append(so.Native, n)
				}
			}
			row.On = append(row.On, so)
		}
		for _, o := range svc.Options {
			var can []string
			for _, k := range Order() {
				if slices.Contains(registry[k].Caps().Caps, o.Cap) {
					can = append(can, Spelling(k))
				}
			}
			if len(can) < len(registry) {
				if row.Only == nil {
					row.Only = map[string][]string{}
				}
				row.Only[o.Declared] = can
			}
		}
		out = append(out, row)
	}
	return out
}

// databases says how the database behind a collection is taken on a platform
// that has two.
func databases(code func(string) string) []string {
	var out []string
	for _, p := range Platforms() {
		kinds := on(p)
		if len(kinds) != 2 {
			continue
		}
		first, second := registry[kinds[0]].Caps().Native["collection"], registry[kinds[1]].Caps().Native["collection"]
		out = append(out, fmt.Sprintf("On %s a new target takes %s, or %s when cloud.ts needs what %s cannot do or %s names a server.\nTo choose: %s or %s.",
			code(p), first, second, first, code(KeyPGURL), code("--target "+Spelling(kinds[0])), code("--target "+Spelling(kinds[1]))))
	}
	return out
}

// ServicesJSON is Services as the website's services.json (`nshc services --json`),
// from which the site's docs take the product behind each feature.
func ServicesJSON() (string, error) {
	b, err := json.MarshalIndent(Services(), "", "  ")
	return string(b) + "\n", err
}

// ServicesText is Services as a table for a terminal.
func ServicesText() string {
	rows := Services()
	table := [][]string{append([]string{""}, Platforms()...)}
	for _, r := range rows {
		line := []string{r.Name}
		for _, o := range r.On {
			line = append(line, strings.Join(o.Native, " / "))
		}
		table = append(table, line)
	}
	width := make([]int, len(table[0]))
	for _, line := range table {
		for i, cell := range line {
			width[i] = max(width[i], len(cell))
		}
	}
	var b strings.Builder
	for _, line := range table {
		var s strings.Builder
		for i, cell := range line {
			fmt.Fprintf(&s, "%-*s  ", width[i], cell)
		}
		b.WriteString(strings.TrimRight(s.String(), " ") + "\n")
	}
	b.WriteString("\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "%-*s  %s: %s\n", width[0], r.Name, r.Declared, r.What)
		for _, o := range r.Options {
			if can, ok := r.Only[o.Declared]; ok {
				fmt.Fprintf(&b, "%-*s  %s: only on %s\n", width[0], "", o.Declared, strings.Join(can, ", "))
			}
		}
	}
	for _, c := range databases(func(s string) string { return s }) {
		b.WriteString("\n" + c + "\n")
	}
	return b.String()
}

// ServicesMarkdown is Services as the document docs/services.md.
func ServicesMarkdown() string {
	code := func(s string) string { return "`" + s + "`" }
	rows := Services()
	var b strings.Builder
	b.WriteString("# Services\n\n" +
		"`cloud.ts` declares what an app needs, never the cloud product behind it. Each platform builds it from its own.\n\n" +
		"Written by `make services` from the capability sets deploy decides by. Do not edit it: a test fails when it differs.\n\n|")
	for _, p := range Platforms() {
		b.WriteString(" | " + code(p))
	}
	b.WriteString(" |\n|---" + strings.Repeat("|---", len(Platforms())) + "|\n")
	for _, r := range rows {
		b.WriteString("| **" + r.Name + "**")
		for _, o := range r.On {
			b.WriteString(" | " + strings.Join(o.Native, " / "))
		}
		b.WriteString(" |\n")
	}
	for _, r := range rows {
		fmt.Fprintf(&b, "\n## %s\n\n%s.", r.Name, r.What)
		if len(r.Caps) > 0 { // the rest is generated, not declared
			b.WriteString(" In `cloud.ts`: " + code(r.Declared) + ".")
		}
		b.WriteString("\n")
		for _, o := range r.Options {
			if can, ok := r.Only[o.Declared]; ok {
				fmt.Fprintf(&b, "\n%s runs only on `%s`. Elsewhere it is refused before anything is made.\n", code(o.Declared), strings.Join(can, "`, `"))
			}
		}
		if r.Name == "collection" {
			for _, c := range databases(code) {
				b.WriteString("\n" + c + "\n")
			}
		}
	}
	return b.String()
}
