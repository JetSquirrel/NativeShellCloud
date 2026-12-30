package model

import (
	"fmt"
	"sort"
)

// Capability names: what a model needs and what a kind of target offers.
const (
	CapEmailOTP = "auth.email_otp"
	CapSignup   = "auth.signup"         // an address in no members file may join by signing in
	CapOwnerApp = "data.owner.app"      // isolation enforced by a trusted API layer
	CapOwnerRLS = "data.owner.database" // isolation enforced by the database (RLS)
	CapStorage  = "storage.files"       // files of an owner, beside the records
	CapSite     = "hosting.static"      // the entry serves a directory of files outside /api
	CapString   = "field.string"
	CapBoolean  = "field.boolean"
)

// CapSet is what one kind of target can do: the capabilities its adapter has
// passed contract tests for, and, for some it lacks, the reason. The model
// knows no target kinds; adapters supply their sets (internal/provider).
type CapSet struct {
	Caps []string
	Why  map[string]string // capability it lacks -> why
	// Native names, for each of Services, the product that is behind it on
	// this kind of target.
	Native map[string]string
}

// Blocker is one missing capability, with the cloud.ts location needing it.
type Blocker struct {
	Target string
	Cap    string
	Where  string
	Why    string
}

func (b Blocker) String() string {
	return fmt.Sprintf("%s: missing %s (%s) — %s", b.Target, b.Cap, b.Where, b.Why)
}

// Required returns capabilities the app needs, with where each comes from.
func (a *App) Required() map[string]string {
	req := map[string]string{}
	if a.Auth == "email_otp" {
		req[CapEmailOTP] = "auth"
	}
	if a.OpenSignup() {
		req[CapSignup] = "auth.emailOTP({ signup: 'open' })"
	}
	if a.Site != nil {
		req[CapSite] = fmt.Sprintf("site.static('%s')", a.Site.Dir)
	}
	for _, c := range a.Collections {
		if c.Storage != nil {
			// Its records use what every collection uses.
			req[CapStorage] = fmt.Sprintf("%s: storage() at cloud.ts:%s", c.Name, c.Pos)
			continue
		}
		if c.Enforce == "database" {
			req[CapOwnerRLS] = fmt.Sprintf("%s.owner({ enforce: 'database' }) at cloud.ts:%s", c.Name, c.Pos)
		} else if _, ok := req[CapOwnerApp]; !ok {
			req[CapOwnerApp] = c.Name + ".owner()"
		}
		for _, f := range c.Fields {
			req["field."+f.Type] = c.Name + "." + f.Name
		}
	}
	return req
}

// Check returns blockers for each target kind, sorted. capsOf says what a
// kind can do, and false for a kind it does not know.
func (a *App) Check(targets []string, capsOf func(kind string) (CapSet, bool)) ([]Blocker, error) {
	var out []Blocker
	req := a.Required()
	for _, t := range targets {
		set, ok := capsOf(t)
		if !ok {
			return nil, fmt.Errorf("unknown target %q", t)
		}
		have := map[string]bool{}
		for _, c := range set.Caps {
			have[c] = true
		}
		for cap, where := range req {
			if !have[cap] {
				why := set.Why[cap]
				if why == "" {
					why = "adapter has not passed the contract test"
				}
				out = append(out, Blocker{Target: t, Cap: cap, Where: where, Why: why})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Target != out[j].Target {
			return out[i].Target < out[j].Target
		}
		return out[i].Cap < out[j].Cap
	})
	return out, nil
}
