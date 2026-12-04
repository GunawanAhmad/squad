package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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

func TestImportStartersDropsTheInstallTableOnce(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	if err := db.AddCharacter(ctx, "dev", json.RawMessage(`{"id":"dev","name":"Mine"}`)); err != nil {
		t.Fatal(err)
	}
	starters := []store.StarterSpec{
		{ID: "assistant", Spec: json.RawMessage(`{"id":"assistant"}`)},
		{ID: "dev", Spec: json.RawMessage(`{"id":"dev","name":"Starter"}`)},
	}
	if err := db.ImportStarters(ctx, starters); err != nil {
		t.Fatal(err)
	}
	specs, err := db.Characters(ctx)
	if err != nil || len(specs) != 2 || !strings.Contains(string(specs[0]), "Mine") {
		t.Fatalf("after import: %s %v", specs, err)
	}
	// The table is gone: a second import adds nothing, even for a new id.
	if err := db.ImportStarters(ctx, []store.StarterSpec{{ID: "pip", Spec: json.RawMessage(`{"id":"pip"}`)}}); err != nil {
		t.Fatal(err)
	}
	if specs, err = db.Characters(ctx); err != nil || len(specs) != 2 {
		t.Fatalf("after second import: %s %v", specs, err)
	}
}

// The upgrade path: the table holds the assistant, who has chats.
func TestImportStartersFromInstalledAssistant(t *testing.T) {
	db := storetest.New(t)
	ctx := context.Background()
	if _, err := db.Pool().Exec(ctx, `INSERT INTO installed_agents (id) VALUES ('assistant')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateConversation(ctx, store.Conversation{ID: "c1", CharacterID: "assistant"}); err != nil {
		t.Fatal(err)
	}
	starters := []store.StarterSpec{{ID: "assistant", Spec: json.RawMessage(`{"id":"assistant"}`)}}
	if err := db.ImportStarters(ctx, starters); err != nil {
		t.Fatal(err)
	}
	specs, err := db.Characters(ctx)
	if err != nil || len(specs) != 1 || !strings.Contains(string(specs[0]), "assistant") {
		t.Fatalf("characters: %s %v", specs, err)
	}
	if convs, err := db.ListConversations(ctx, "assistant", 10); err != nil || len(convs) != 1 {
		t.Fatalf("conversations: %v %v", convs, err)
	}
	var gone bool
	if err := db.Pool().QueryRow(ctx, `SELECT to_regclass(current_schema() || '.installed_agents') IS NULL`).Scan(&gone); err != nil || !gone {
		t.Fatalf("installed_agents still there: %v %v", gone, err)
	}
}
