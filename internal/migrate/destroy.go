package migrate

import (
	"context"
	"fmt"
	"strings"

	"nshc/internal/backend"
	"nshc/internal/provider"
)

// Destroy deletes a target that is not the write end: its database and what
// the adapter deployed for it. The target's record stays, marked destroyed,
// so its name is never given to another.
func (e *Env) Destroy(ctx context.Context, name string) error {
	unlock, err := e.lock("destroy")
	if err != nil {
		return err
	}
	defer unlock()
	t := e.S.Target(name)
	switch {
	case t == nil:
		return fmt.Errorf("no target named %s; run `nshc status`", name)
	case t.Status == "destroyed":
		return fmt.Errorf("%s was already destroyed", name)
	case t.Name == e.S.Active || t.Status == "active":
		return fmt.Errorf("%s is the write end; migrate away from it first", name)
	}
	if m := e.S.OpenMigration(); m != nil && (m.From == name || m.To == name) {
		return fmt.Errorf("%s is part of unfinished migration %s; run `nshc migrate --abort` first", name, m.ID)
	}
	prov, err := provider.Get(t.Kind)
	if err != nil {
		return err
	}
	// What the databases say outranks the file: an end that accepts writes is
	// never deleted here, whatever its record claims.
	records := "unknown number of"
	if b, err := e.Open(ctx, t); err == nil {
		state, _, serr := b.State(ctx)
		if snap, xerr := b.Export(ctx); xerr == nil {
			records = fmt.Sprint(snap.Count())
		}
		b.Close()
		if serr != nil {
			e.printf("! could not check live write state of %s: %v\n", name, serr)
		} else if state == backend.StateOpen {
			return fmt.Errorf("%s accepts writes (write state open); it was left alone", name)
		}
	} else {
		e.printf("! could not open %s to check live write state: %v\n", name, err)
	}
	res, err := prov.Resources(ctx, e.site(), t)
	if err != nil {
		return err
	}
	e.row("Destroy", "%s  %s  · %s · %s records", t.Name, e.label(t.Kind), t.Status, records)
	for _, r := range res {
		if kept, ok := strings.CutPrefix(r, "kept: "); ok {
			e.row("Kept", "%s", kept)
		} else {
			e.row("Delete", "%s", r)
		}
	}
	for i := len(e.S.Migrations) - 1; i >= 0; i-- {
		if m := e.S.Migrations[i]; m.Phase == "done" {
			if m.From == name {
				e.printf("! %s is the end the app was last migrated from. Without it there is no copy of the data as it was before that migration.\n", name)
			}
			break
		}
	}
	if !e.confirm("Delete " + name + "? This cannot be undone.") {
		return fmt.Errorf("cancelled; nothing was deleted")
	}
	if err := prov.Destroy(ctx, e.site(), t); err != nil {
		return fmt.Errorf("%s was not destroyed, or only in part: %w", name, err)
	}
	t.Status = "destroyed"
	if err := e.save(); err != nil {
		return err
	}
	e.printf("✓ %s destroyed\n", name)
	return nil
}
