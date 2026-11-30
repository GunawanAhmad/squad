package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"squad/store"
	"squad/store/storetest"
)

func TestAddCharacterRoundTripAndDuplicate(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()

	if err := db.AddCharacter(ctx, "pip", json.RawMessage(`{"id":"pip","name":"Pip"}`)); err != nil {
		t.Fatal(err)
	}
	if err := db.AddCharacter(ctx, "pip", json.RawMessage(`{"id":"pip","name":"Other"}`)); !errors.Is(err, store.ErrCharacterExists) {
		t.Fatalf("duplicate id: err = %v, want ErrCharacterExists", err)
	}
	specs, err := db.Characters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 1 {
		t.Fatalf("got %d specs, want 1", len(specs))
	}
	var c struct{ Name string }
	if err := json.Unmarshal(specs[0], &c); err != nil || c.Name != "Pip" {
		t.Fatalf("spec = %s (%v)", specs[0], err)
	}
}

func TestUpdateAndDeleteCharacter(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	if err := db.AddCharacter(ctx, "pip", json.RawMessage(`{"id":"pip","name":"Pip"}`)); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateCharacter(ctx, "pip", json.RawMessage(`{"id":"pip","name":"Pippa"}`)); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateCharacter(ctx, "nobody", json.RawMessage(`{}`)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("update unknown: %v", err)
	}
	if err := db.DeleteCharacter(ctx, "pip"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteCharacter(ctx, "pip"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	specs, _ := db.Characters(ctx)
	retired, err := db.RetiredCharacterIDs(ctx)
	if err != nil || len(specs) != 0 || len(retired) != 1 || retired[0] != "pip" {
		t.Fatalf("after delete: specs %s, retired %v (%v)", specs, retired, err)
	}
	// The id stays taken, so a new character can never inherit pip's memory.
	if err := db.AddCharacter(ctx, "pip", json.RawMessage(`{"id":"pip"}`)); !errors.Is(err, store.ErrCharacterExists) {
		t.Fatalf("reusing a deleted id: %v", err)
	}
	if err := db.UpdateCharacter(ctx, "pip", json.RawMessage(`{}`)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("update deleted: %v", err)
	}
}

func TestSetAgentInstalledRoundTrip(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	for _, on := range []bool{true, true, false, false, true} { // both directions are idempotent
		if err := db.SetAgentInstalled(ctx, "assistant", on); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := db.InstalledAgents(ctx)
	if err != nil || len(ids) != 1 || ids[0] != "assistant" {
		t.Fatalf("installed = %v (%v)", ids, err)
	}
}
