package model

import (
	"fmt"
	"reflect"
	"strings"
)

// Change is one addition to a deployed model.
type Change struct {
	Collection string
	Field      string // "" when the whole collection is new
}

func (c Change) String() string {
	if c.Field == "" {
		return "+ collection " + c.Collection
	}
	return "+ field " + c.Collection + "." + c.Field
}

// HasDefault says whether a record may leave the field out: a boolean has a
// declared default, and a string that may be empty defaults to empty.
func (f *Field) HasDefault() bool { return f.Type == "boolean" || f.Min == 0 }

// Evolution lists what next adds to old, or says why next cannot replace old
// on a database that holds data. Only additions are possible: a new
// collection, or a new field that has a default, so that rows written before
// it, and app builds that do not know it, stay valid. Everything else
// (removing, renaming, retyping, changing a limit) would need the rows
// rewritten or would break an installed build, and is refused.
func Evolution(old, next *App) ([]Change, error) {
	var out []Change
	var bad []string
	if old.Auth != next.Auth {
		bad = append(bad, fmt.Sprintf("auth changed from %s to %s", old.Auth, next.Auth))
	}
	for i := range old.Collections {
		oc := &old.Collections[i]
		nc := next.Collection(oc.Name)
		if nc == nil {
			bad = append(bad, fmt.Sprintf("collection %s was removed", oc.Name))
			continue
		}
		if (oc.Storage == nil) != (nc.Storage == nil) {
			bad = append(bad, fmt.Sprintf("%s changed between a collection and a storage", oc.Name))
			continue
		}
		if oc.Access != nc.Access || oc.Enforce != nc.Enforce {
			bad = append(bad, fmt.Sprintf("collection %s changed its access rule", oc.Name))
		}
		lastIdx := -1
		for j := range oc.Fields {
			of := oc.Fields[j]
			nf := nc.Field(of.Name)
			if nf == nil {
				bad = append(bad, fmt.Sprintf("field %s.%s was removed", oc.Name, of.Name))
				continue
			}
			curIdx := -1
			for k := range nc.Fields {
				if nc.Fields[k].Name == of.Name {
					curIdx = k
					break
				}
			}
			if curIdx < lastIdx {
				bad = append(bad, fmt.Sprintf("collection %s reordered existing field %s; reordering changes request hashes", oc.Name, of.Name))
			}
			lastIdx = curIdx
			a, b := of, *nf
			a.Pos, b.Pos = Pos{}, Pos{}
			if !reflect.DeepEqual(a, b) {
				bad = append(bad, fmt.Sprintf("field %s.%s changed its definition", oc.Name, of.Name))
			}
		}
		for j := range nc.Fields {
			nf := &nc.Fields[j]
			if oc.Field(nf.Name) != nil {
				continue
			}
			if !nf.HasDefault() {
				bad = append(bad, fmt.Sprintf("new field %s.%s has no default: existing rows and installed builds would not have a value for it (a string needs .min(0), which is the default)", oc.Name, nf.Name))
				continue
			}
			out = append(out, Change{Collection: oc.Name, Field: nf.Name})
		}
	}
	for i := range next.Collections {
		if old.Collection(next.Collections[i].Name) == nil {
			out = append(out, Change{Collection: next.Collections[i].Name})
		}
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("the model can only grow on a deployed app:\n  - %s", strings.Join(bad, "\n  - "))
	}
	return out, nil
}
