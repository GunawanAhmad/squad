package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"squad/store"
)

// maxRoomTurns caps one user message: a room is a conversation, not a runaway
// chain of agents talking to each other.
const maxRoomTurns = 4

// Member is one character in a room: its id, display name, turn config, and
// the rendered project block (a coder in a project with a folder; empty
// otherwise).
type Member struct {
	ID        string
	Name      string
	Character Character
	Project   string
}

// RoomRequest is one user message in a room. TaskProject is the project a
// coder's start_task works in; zero outside a project.
type RoomRequest struct {
	Room        store.Room
	Members     []Member
	Input       string
	TaskProject int64
	// BoardProject is the project's board, and Board is its rendered columns
	// and members. Both are zero/empty outside a project room.
	BoardProject int64
	Board        string
	// Folder is the project's folder, readable by every member. Empty outside
	// a project or when the project has none.
	Folder string
}

// Mentions lists the @mentioned members other than current, in order of first
// mention, without repeats. A mention is "@" followed by the member's whole id
// or name (spaces included, as the picker inserts "@Marguerite Okafor"),
// case-insensitive, longest match first; an email's local part is not a
// mention. A self-mention is skipped, so "thanks @Ria" from Ria hands nothing on.
func Mentions(text string, members []Member, current string) []string {
	var out []string
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 && isWordByte(text[i-1]) {
			continue // someone@example.com is not a mention
		}
		rest, best, bestLen := text[i+1:], "", 0
		for _, m := range members {
			for _, key := range []string{m.ID, m.Name} {
				n := len(key)
				if n <= bestLen || n > len(rest) || !strings.EqualFold(rest[:n], key) {
					continue
				}
				if n < len(rest) && isWordByte(rest[n]) {
					continue // @Ria does not match inside @Rianna
				}
				best, bestLen = m.ID, n
			}
		}
		if best != "" && best != current && !slices.Contains(out, best) {
			out = append(out, best)
		}
	}
	return out
}

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

func roomMember(members []Member, id string) (Member, bool) {
	for _, m := range members {
		if m.ID == id {
			return m, true
		}
	}
	return Member{}, false
}

// RoomTurn runs one user message through a room: it picks the first speaker,
// fans the input out to every member's copy, then lets the chain pass by
// @mention. Every character turn is a normal Turn on that character's own copy,
// so its memory, tools and isolation behave exactly as in a 1:1 chat (minus
// recall and plus the share gate).
func (r *Runner) RoomTurn(ctx context.Context, req RoomRequest, emit func(Event)) error {
	if emit == nil {
		emit = func(Event) {}
	}
	if req.Room.ID == "" {
		return errors.New("room: a room id is required")
	}
	minimum := 2 // a social room is a group
	if req.Room.Kind == store.RoomProject {
		minimum = 1
	}
	if len(req.Members) < minimum {
		return errors.New("room: not enough members")
	}
	if strings.TrimSpace(req.Input) == "" {
		return errors.New("room: empty input")
	}

	lock := r.lockFor("room:" + req.Room.ID)
	lock.Lock()
	defer lock.Unlock()

	userCopyID := req.Room.ConversationID(store.UserSpeaker)
	names := map[string]string{store.UserSpeaker: "the user"}
	for _, m := range req.Members {
		names[m.ID] = m.Name
	}

	// Everyone the user mentions speaks, in order; a reply's mentions join the
	// end of the queue. With no mention, the last character to speak answers.
	queue := Mentions(req.Input, req.Members, "")
	if len(queue) == 0 {
		if last := r.lastSpeaker(ctx, userCopyID, req.Members); last != "" {
			queue = []string{last}
		} else {
			queue = []string{req.Members[0].ID}
		}
	}
	first := queue[0]
	limit := max(maxRoomTurns, len(queue)) // the user's own mentions always get their turn

	// Everyone but the first speaker hears the user's message now; the first
	// speaker's copy gets it as the input of its Turn.
	for _, m := range req.Members {
		if m.ID == first {
			continue
		}
		if err := r.addRoomMessage(ctx, req.Room.ConversationID(m.ID), "user", req.Input, store.UserSpeaker); err != nil {
			return err
		}
	}
	if err := r.addRoomMessage(ctx, userCopyID, "user", req.Input, store.UserSpeaker); err != nil {
		return err
	}

	participants := make([]string, 0, len(req.Members))
	for _, m := range req.Members {
		participants = append(participants, m.ID)
	}

	speaker, heardFrom, text := first, store.UserSpeaker, req.Input
	queue = queue[1:]
	for turn := 0; turn < limit; turn++ {
		member, ok := roomMember(req.Members, speaker)
		if !ok {
			return fmt.Errorf("room: speaker %q is not a member", speaker)
		}
		var listeners []string
		for _, m := range req.Members {
			if m.ID != speaker {
				listeners = append(listeners, m.Name)
			}
		}

		emit(Event{Type: "speaker", Name: speaker})
		turnReq := TurnRequest{
			ConversationID: req.Room.ConversationID(speaker),
			Character:      member.Character,
			Input:          text,
			Speaker:        heardFrom,
			Names:          names,
			Listeners:      listeners,
			Participants:   participants,
			Kind:           "room",
			Board:          req.Board,
			BoardProject:   req.BoardProject,
			Folder:         req.Folder,
		}
		if member.Project != "" {
			turnReq.Project = member.Project
			turnReq.TaskProject = req.TaskProject
		}
		res, err := r.Turn(ctx, turnReq, emit)
		result := strings.TrimSpace(res.Text)
		if err != nil {
			// Everyone still hears the words that were said before the failure;
			// nobody speaks next.
			if result != "" {
				if fanOutErr := r.fanOutRoom(ctx, userCopyID, req.Room, req.Members, speaker, "", result); fanOutErr != nil {
					return fanOutErr
				}
			}
			return err
		}
		if result == "" {
			return nil
		}

		for _, id := range Mentions(result, req.Members, speaker) {
			if !slices.Contains(queue, id) {
				queue = append(queue, id)
			}
		}
		next := ""
		if len(queue) > 0 {
			next, queue = queue[0], queue[1:]
		}
		// Only the next speaker's Turn stores the text as its input. At the cap
		// nobody runs that Turn, so everyone must get the copy now.
		more := next != "" && turn < limit-1
		inputOwner := ""
		if more {
			inputOwner = next
		}
		if err := r.fanOutRoom(ctx, userCopyID, req.Room, req.Members, speaker, inputOwner, result); err != nil {
			return err
		}
		if !more {
			return nil
		}
		speaker, heardFrom, text = next, speaker, result
	}
	return nil
}

// fanOutRoom writes one reply into the user's transcript (as the character)
// and into every member's copy except the speaker's (its Turn already stored
// it) and inputOwner (the member whose Turn will store it as its input).
func (r *Runner) fanOutRoom(ctx context.Context, userCopyID string, room store.Room, members []Member, speaker, inputOwner, text string) error {
	if err := r.addRoomMessage(ctx, userCopyID, "assistant", text, speaker); err != nil {
		return err
	}
	for _, m := range members {
		if m.ID == speaker || m.ID == inputOwner {
			continue
		}
		if err := r.addRoomMessage(ctx, room.ConversationID(m.ID), "user", text, speaker); err != nil {
			return err
		}
	}
	return nil
}

// lastSpeaker is the latest character that spoke in the user's copy, or "".
func (r *Runner) lastSpeaker(ctx context.Context, userCopyID string, members []Member) string {
	id, err := r.store.LastSpeaker(ctx, userCopyID)
	if err != nil {
		return ""
	}
	if _, ok := roomMember(members, id); ok {
		return id
	}
	return ""
}

func (r *Runner) addRoomMessage(ctx context.Context, conversationID, role, content, speaker string) error {
	_, err := r.store.AddMessage(ctx, store.Message{
		ConversationID: conversationID, Role: role, Content: content, Speaker: speaker,
	})
	return err
}

// PostToRoom writes one message into the room as speaker, the way a reply is
// fanned out: the user's transcript and the speaker's copy store it as the
// speaker's assistant message, and every other current member hears it as a
// user message from speaker. It starts no turns. It takes the room lock, so
// it must never be called while RoomTurn holds it.
func (r *Runner) PostToRoom(ctx context.Context, room store.Room, speaker, text string) error {
	if room.ID == "" {
		return errors.New("room: a room id is required")
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("room: empty message")
	}
	lock := r.lockFor("room:" + room.ID)
	lock.Lock()
	defer lock.Unlock()

	if err := r.addRoomMessage(ctx, room.ConversationID(store.UserSpeaker), "assistant", text, speaker); err != nil {
		return err
	}
	for _, id := range room.Members {
		role := "user"
		if id == speaker {
			role = "assistant"
		}
		if err := r.addRoomMessage(ctx, room.ConversationID(id), role, text, speaker); err != nil {
			return err
		}
	}
	return nil
}
