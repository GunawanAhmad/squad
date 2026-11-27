package character

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"

	"squad/store"
	"squad/tools"
)

// Roster is the live character list. characters.json and the characters table
// fill it at startup; the app adds to it at runtime, so every read goes
// through the lock.
type Roster struct {
	mu      sync.RWMutex
	list    []Character
	reg     *tools.Registry
	custom  map[string]bool // made in the app: the only ones that can be edited or deleted
	retired map[string]bool // deleted ids, never handed out again
	// Save persists a character before it joins the roster; nil keeps it in
	// memory only (startup loading and tests). Replace and Retire persist an
	// edit and a delete the same way.
	Save    func(context.Context, Character) error
	Replace func(context.Context, Character) error
	Retire  func(ctx context.Context, id string) error
}

var (
	// ErrInvalid marks an add refused by validation, not by storage.
	ErrInvalid = errors.New("invalid character")
	// ErrUnknown is a character id that is not in the roster.
	ErrUnknown = errors.New("unknown character")
	// ErrBuiltIn refuses an edit or delete of a characters.json character.
	ErrBuiltIn = errors.New("characters from characters.json can only be changed in that file")
)

func NewRoster(list []Character, reg *tools.Registry) *Roster {
	return &Roster{list: slices.Clone(list), reg: reg, custom: map[string]bool{}, retired: map[string]bool{}}
}

// Load merges the characters made in the app into the ones from
// characters.json. A stored character that no longer validates (say, its id
// is now taken in characters.json) is skipped with a log, not fatal.
func Load(ctx context.Context, list []Character, reg *tools.Registry, db *store.Store) (*Roster, error) {
	r := NewRoster(list, reg)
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
		if err := r.Add(ctx, c); err != nil {
			log.Printf("characters: skipping stored %q: %v", c.ID, err)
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

// Taken reports whether an id is in use or belonged to a deleted character.
func (r *Roster) Taken(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.retired[id] || slices.ContainsFunc(r.list, func(c Character) bool { return c.ID == id })
}

// Add validates c against everyone already here, saves it, then lists it.
// Characters added at runtime or loaded from the table count as custom;
// characters.json ones come in through NewRoster.
func (r *Roster) Add(ctx context.Context, c Character) error {
	r.mu.Lock()
	defer r.mu.Unlock()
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

// AssistantModel is the model id the room share gate runs with: the assistant's
// model from characters.json, unless settings.jobs_model overrides it.
func (r *Roster) AssistantModel() string {
	if c, ok := r.Get(AssistantID); ok {
		return c.Model
	}
	return ""
}

// MemoryEnabled reports whether a character has its memory stack on. A
// character set to context "none" is skipped by the day-close job too; an
// unknown id (removed from characters.json) is not given new facts.
func (r *Roster) MemoryEnabled(charID string) bool {
	c, ok := r.Get(charID)
	return ok && c.Context != "none"
}
