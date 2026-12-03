package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"squad/character"
	"squad/store"
)

func TestMarketplaceInstallAndUninstall(t *testing.T) {
	s, _ := characterServer(t)
	daily := character.Character{ID: "helper", Name: "Helper", Model: "fast", Daily: true, Tools: []string{"plan_tasks"}}
	s.roster = character.NewRoster([]character.Character{{ID: "pip", Name: "Pip", Model: "fast"}}, allTools(), daily)
	h := s.handler()

	list := func() (out []struct {
		ID        string `json:"id"`
		Installed bool   `json:"installed"`
	}) {
		w := doJSON(t, h, "GET", "/api/marketplace", "")
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out) != 1 || out[0].ID != "helper" {
			t.Fatalf("marketplace: %d %s", w.Code, w.Body)
		}
		return out
	}
	if list()[0].Installed {
		t.Fatal("installed before install")
	}
	if w := doJSON(t, h, "POST", "/api/conversations", `{"characterId":"helper"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("chat with an uninstalled agent: %d", w.Code)
	}

	if w := doJSON(t, h, "POST", "/api/marketplace/helper", ""); w.Code != http.StatusOK {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	if !list()[0].Installed {
		t.Fatal("not installed after install")
	}
	// The installed daily agent gets today's thread, not a fresh chat.
	w := doJSON(t, h, "POST", "/api/conversations", `{"characterId":"helper"}`)
	var conv struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &conv); err != nil || len(conv.ID) < 6 || conv.ID[:6] != "daily:" {
		t.Fatalf("daily thread: %d %s", w.Code, w.Body)
	}
	if w := doJSON(t, h, "DELETE", "/api/characters/helper", ""); w.Code != http.StatusForbidden {
		t.Fatalf("delete an installed agent: %d (uninstall instead)", w.Code)
	}

	if _, err := s.db.CreateRoom(context.Background(), "desk", store.RoomSocial, []string{"helper", "pip"}); err != nil {
		t.Fatal(err)
	}
	if w := doJSON(t, h, "DELETE", "/api/marketplace/helper", ""); w.Code != http.StatusConflict {
		t.Fatalf("uninstall while in a room: %d", w.Code)
	}
	room, _ := s.db.ListRooms(context.Background(), "")
	if err := s.db.DeleteRoom(context.Background(), room[0].ID); err != nil {
		t.Fatal(err)
	}
	if w := doJSON(t, h, "DELETE", "/api/marketplace/helper", ""); w.Code != http.StatusNoContent {
		t.Fatalf("uninstall: %d %s", w.Code, w.Body)
	}
	if list()[0].Installed {
		t.Fatal("still installed after uninstall")
	}
	for _, path := range []string{"/api/marketplace/pip", "/api/marketplace/nope"} {
		if w := doJSON(t, h, "POST", path, ""); w.Code != http.StatusNotFound {
			t.Fatalf("install %s: %d", path, w.Code)
		}
	}
}
