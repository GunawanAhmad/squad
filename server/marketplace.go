package server

import (
	"errors"
	"net/http"

	"squad/character"
)

// handleMarketplace lists the agents shipped in agents/marketplace and which
// of them are installed.
func (s *Server) handleMarketplace(w http.ResponseWriter, r *http.Request) {
	catalog := s.roster.Catalog()
	available, defaultModel := s.characterDefaults(r.Context())
	out := make([]map[string]any, 0, len(catalog))
	for _, c := range catalog {
		p := s.publicCharacter(c, available, defaultModel)
		_, p["installed"] = s.roster.Get(c.ID)
		out = append(out, p)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleInstallAgent puts a marketplace agent into the roster. Its old chats
// and memory, if it was installed before, are still there.
func (s *Server) handleInstallAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	switch err := s.roster.Install(r.Context(), id); {
	case errors.Is(err, character.ErrUnknown):
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	case errors.Is(err, character.ErrInvalid):
		http.Error(w, err.Error(), http.StatusConflict) // e.g. another agent already keeps the day
		return
	case err != nil:
		serverError(w, "install agent", err)
		return
	}
	c, _ := s.roster.Get(id)
	available, defaultModel := s.characterDefaults(r.Context())
	writeJSON(w, http.StatusOK, s.publicCharacter(c, available, defaultModel))
}

// handleUninstallAgent takes a marketplace agent out of the roster and keeps
// everything it stored.
func (s *Server) handleUninstallAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.roster.Marketplace(id) {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	if c, ok := s.roster.Get(id); ok && !s.notInRooms(w, r, c, "delete those rooms first") {
		return
	}
	if err := s.roster.Uninstall(r.Context(), id); err != nil {
		serverError(w, "uninstall agent", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
