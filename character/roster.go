package character

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"

	"squad/store"
	"squad/tools"
)

// Roster is the live character list: the built-in agents, the marketplace
// agents that are installed, and the characters made in the app. The app
// changes it at runtime, so every read goes through the lock.
type Roster struct {
	mu      sync.RWMutex
	list    []Character
	reg     *tools.Registry
	custom  map[string]bool // made in the app: the only ones that can be edited or deleted
	retired map[string]bool // deleted ids, never handed out again
	catalog []Character     // agents/marketplace: in the list only while installed
	// Save persists a character before it joins the roster; nil keeps it in
	// memory only (startup loading and tests). Replace and Retire persist an
	// edit and a delete the same way.
	Save    func(context.Context, Character) error
	Replace func(context.Context, Character) error
	Retire  func(ctx context.Context, id string) error
	// SetInstalled persists a marketplace install (true) or uninstall (false);
	// nil keeps it in memory only.
	SetInstalled func(ctx context.Context, id string, installed bool) error
}

var (
	// ErrInvalid marks an add refused by validation, not by storage.
	ErrInvalid = errors.New("invalid character")
	// ErrUnknown is a character id that is not in the roster.
	ErrUnknown = errors.New("unknown character")
	// ErrBuiltIn refuses an edit or delete of an agent shipped in agents/.
	ErrBuiltIn = errors.New("shipped agents can only be changed in their file under agents/")
)

// NewRoster starts a roster with the built-in agents. catalog is the
// marketplace: agents that can be installed later (see Install).
func NewRoster(list []Character, reg *tools.Registry, catalog ...Character) *Roster {
	return &Roster{list: slices.Clone(list), reg: reg, custom: map[string]bool{}, retired: map[string]bool{}, catalog: catalog}
}

// Load builds the roster from the built-in agents, the marketplace agents the
// database says are installed, and the characters made in the app. A stored
// character or install that no longer validates is skipped with a log, not
// fatal.
func Load(ctx context.Context, builtin, catalog []Character, reg *tools.Registry, db *store.Store) (*Roster, error) {
	r := NewRoster(builtin, reg, catalog...)
	installed, err := db.InstalledAgents(ctx)
	if err != nil {
		return nil, fmt.Errorf("installed agents: %w", err)
	}
	for _, id := range installed {
		if err := r.Install(ctx, id); err != nil {
			log.Printf("agents: skipping installed %q: %v", id, err)
		}
	}
	specs, err := db.Characters(ctx)
	if err != nil {
		return nil, fmt.Errorf("characters table: %w", err)
	}
	for _, spec := range specs {
		var c Character
		if err := json.Unmarshal(spec, &c); err != nil {
			log.Printf("characters: skipping a stored character: %v", err)
			continue
		}
		// Strip before completing: the paragraph was built from the saved tools.
		para := oldMemoryParagraph(c.Tools)
		changed := para != "" && strings.HasSuffix(c.Persona, para)
		c.Persona = strings.TrimSuffix(c.Persona, para)
		changed = completeAbilities(&c) || changed
		if err := r.Add(ctx, c); err != nil {
			log.Printf("characters: skipping stored %q: %v", c.ID, err)
			continue
		}
		if changed {
			spec, err := json.Marshal(c)
			if err == nil {
				err = db.UpdateCharacter(ctx, c.ID, spec)
			}
			if err != nil {
				log.Printf("characters: re-save cleaned-up %q: %v", c.ID, err)
			}
		}
	}
	retired, err := db.RetiredCharacterIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("characters table: %w", err)
	}
	for _, id := range retired {
		r.retired[id] = true
	}
	r.Save = func(ctx context.Context, c Character) error {
		spec, err := json.Marshal(c)
		if err != nil {
			return err
		}
		return db.AddCharacter(ctx, c.ID, spec)
	}
	r.Replace = func(ctx context.Context, c Character) error {
		spec, err := json.Marshal(c)
		if err != nil {
			return err
		}
		return db.UpdateCharacter(ctx, c.ID, spec)
	}
	r.Retire = db.DeleteCharacter
	r.SetInstalled = db.SetAgentInstalled
	return r, nil
}

func (r *Roster) Get(id string) (Character, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, c := range r.list {
		if c.ID == id {
			return c, true
		}
	}
	return Character{}, false
}

func (r *Roster) All() []Character {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.list)
}

// Custom reports whether a character was made in the app (editable, deletable).
func (r *Roster) Custom(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.custom[id]
}

// Taken reports whether an id is in use, belonged to a deleted character, or
// belongs to a marketplace agent (installed or not: its memory may be stored).
func (r *Roster) Taken(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.retired[id] || slices.ContainsFunc(r.list, byID(id)) || slices.ContainsFunc(r.catalog, byID(id))
}

func byID(id string) func(Character) bool { return func(c Character) bool { return c.ID == id } }

// Daily returns the agent that keeps the user's day, if one is in the roster.
func (r *Roster) Daily() (Character, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if i := slices.IndexFunc(r.list, func(c Character) bool { return c.Daily }); i >= 0 {
		return r.list[i], true
	}
	return Character{}, false
}

// Catalog is the marketplace: every agent that can be installed.
func (r *Roster) Catalog() []Character {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.catalog)
}

// Marketplace reports whether an id is a marketplace agent (installable).
func (r *Roster) Marketplace(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.ContainsFunc(r.catalog, byID(id))
}

// Install puts a marketplace agent into the roster. Installing one that is
// already in is a no-op.
func (r *Roster) Install(ctx context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.catalog, byID(id))
	if i < 0 {
		return ErrUnknown
	}
	if slices.ContainsFunc(r.list, byID(id)) {
		return nil
	}
	next := append(slices.Clone(r.list), r.catalog[i])
	if err := Validate(next, r.reg); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if r.SetInstalled != nil {
		if err := r.SetInstalled(ctx, id, true); err != nil {
			return err
		}
	}
	r.list = next
	return nil
}

// Uninstall takes a marketplace agent out of the roster. Its chats, records
// and memory stay stored, so installing it again brings them back.
func (r *Roster) Uninstall(ctx context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.ContainsFunc(r.catalog, byID(id)) {
		return ErrUnknown
	}
	i := slices.IndexFunc(r.list, byID(id))
	if i < 0 {
		return nil
	}
	if r.SetInstalled != nil {
		if err := r.SetInstalled(ctx, id, false); err != nil {
			return err
		}
	}
	r.list = slices.Delete(slices.Clone(r.list), i, i+1)
	return nil
}

// Add validates c against everyone already here, saves it, then lists it.
// Characters added at runtime or loaded from the table count as custom;
// shipped agents come in through NewRoster and Install.
func (r *Roster) Add(ctx context.Context, c Character) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.Daily {
		return fmt.Errorf("%w: only agents shipped in agents/ can keep the day", ErrInvalid)
	}
	if r.retired[c.ID] {
		return fmt.Errorf("%w: id %q belonged to a deleted character", ErrInvalid, c.ID)
	}
	if err := Validate(append(slices.Clone(r.list), c), r.reg); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if r.Save != nil {
		if err := r.Save(ctx, c); err != nil {
			return err
		}
	}
	r.list = append(r.list, c)
	r.custom[c.ID] = true
	return nil
}

// Update replaces a custom character with c (same id), validated like an add.
func (r *Roster) Update(ctx context.Context, c Character) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.list, func(x Character) bool { return x.ID == c.ID })
	if i < 0 {
		return ErrUnknown
	}
	if !r.custom[c.ID] {
		return ErrBuiltIn
	}
	if c.Daily {
		return fmt.Errorf("%w: only agents shipped in agents/ can keep the day", ErrInvalid)
	}
	next := slices.Clone(r.list)
	next[i] = c
	if err := Validate(next, r.reg); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if r.Replace != nil {
		if err := r.Replace(ctx, c); err != nil {
			return err
		}
	}
	r.list = next
	return nil
}

// Remove deletes a custom character. Its id stays taken (see Taken).
func (r *Roster) Remove(ctx context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.list, func(x Character) bool { return x.ID == id })
	if i < 0 {
		return ErrUnknown
	}
	if !r.custom[id] {
		return ErrBuiltIn
	}
	if r.Retire != nil {
		if err := r.Retire(ctx, id); err != nil {
			return err
		}
	}
	r.list = slices.Delete(slices.Clone(r.list), i, i+1)
	delete(r.custom, id)
	r.retired[id] = true
	return nil
}

// MemoryEnabled reports whether a character has its memory stack on. A
// character set to context "none" is skipped by the day-close job too; an
// unknown id (deleted, uninstalled, or removed from agents/) is not given new facts.
func (r *Roster) MemoryEnabled(charID string) bool {
	c, ok := r.Get(charID)
	return ok && c.Context != "none"
}

// oldMemoryParagraph is the memory paragraph characters made in the app used
// to save at the end of their persona, built the way it was. The memory
// ability's instructions replace it at turn time.
func oldMemoryParagraph(list []string) string {
	var parts []string
	if slices.Contains(list, "remember") {
		parts = append(parts, "use remember for durable things they tell you about themselves")
	}
	if slices.Contains(list, "recall") {
		parts = append(parts, "use recall before saying you do not know a past detail")
	}
	if slices.Contains(list, "forget") {
		parts = append(parts, "use forget only after they confirm")
	}
	if len(parts) == 0 {
		return ""
	}
	return "\n\nYou have your own memory of this user from your own conversations: " + strings.Join(parts, ", ") + "."
}

// completeAbilities gives an older character, which could pick single tools,
// the rest of any web or memory ability it has part of. Characters made in
// the app never had the coding or day tools.
func completeAbilities(c *Character) bool {
	changed := false
	for _, a := range Abilities {
		if (a.ID != "web" && a.ID != "memory") || c.has(a) ||
			!slices.ContainsFunc(a.Tools, func(t string) bool { return slices.Contains(c.Tools, t) }) {
			continue
		}
		for _, t := range a.Tools {
			if !slices.Contains(c.Tools, t) {
				c.Tools = append(c.Tools, t)
			}
		}
		changed = true
	}
	return changed
}
