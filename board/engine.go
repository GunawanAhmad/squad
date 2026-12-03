// Package board moves cards through a project's workflow: it starts the
// assignee when a card reaches a work column, queues behind a busy folder,
// stalls what cannot be worked, and records every step through the store.
package board

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"

	"squad/character"
	"squad/store"
)

// RunTask runs one already-created coding task for a card. The engine starts
// it in its own goroutine; the callback must not block the board forever.
type RunTask func(ctx context.Context, card store.Card, task store.CodeTask, c character.Character, input string)

// RunCard runs one non-coding worker's card run. The engine starts it in its
// own goroutine; a returned error stalls the card unless the tool already
// moved it.
type RunCard func(ctx context.Context, card store.Card, run store.CardRun, c character.Character, input string) error

// Engine is the board's workflow. It owns no HTTP and no agent process: the
// server supplies RunTask and RunCard.
type Engine struct {
	Store *store.Store
	// Roster answers who a character is (name, Coding, provider).
	Roster *character.Roster
	// RunTask starts a coding task's turn. Nil in a test that only inspects
	// state; production always sets it.
	RunTask RunTask
	// RunCard starts a non-coding worker's run. Nil for a coder-only test.
	RunCard RunCard

	mu   sync.Mutex
	runs map[int64]context.CancelFunc // card run id -> its cancellable turn
}

// Reconcile starts every eligible card in every live project.
func (e *Engine) Reconcile(ctx context.Context) error {
	projects, err := e.Store.Projects(ctx)
	if err != nil {
		return err
	}
	for _, p := range projects {
		if err := e.ReconcileProject(ctx, p.ID); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileProject starts idle and queued cards in work columns, queued first.
// A stalled card is left for the user, as the board design requires.
func (e *Engine) ReconcileProject(ctx context.Context, projectID int64) error {
	if _, err := e.Store.GetProject(ctx, projectID); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	cols, err := e.Store.BoardColumns(ctx, projectID)
	if err != nil || len(cols) == 0 {
		return err
	}
	cards, err := e.Store.ProjectCards(ctx, projectID)
	if err != nil {
		return err
	}
	var eligible []store.Card
	for _, c := range cards {
		col, ok := columnByID(cols, c.ColumnID)
		if !ok || !workColumn(cols, col) {
			continue
		}
		if c.State == "idle" || c.State == "queued" {
			eligible = append(eligible, c)
		}
		// Piece 2 stalled every non-coder with cannot_work. Those cards become
		// workable now; every other stall still waits for the user.
		if c.State == "stalled" && c.StallCode == "cannot_work" {
			eligible = append(eligible, c)
		}
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		aq, bq := a.QueuedAt != nil, b.QueuedAt != nil
		if aq != bq {
			return aq
		}
		if aq && !a.QueuedAt.Equal(*b.QueuedAt) {
			return a.QueuedAt.Before(*b.QueuedAt)
		}
		return a.ID < b.ID
	})
	for _, card := range eligible {
		if err := e.StartCard(ctx, card.ID); err != nil {
			return fmt.Errorf("card %d: %w", card.ID, err)
		}
	}
	return nil
}

// StartCard evaluates one card and starts, queues or stalls it. It does
// nothing for a card outside a work column, a working card, or a stalled card.
func (e *Engine) StartCard(ctx context.Context, cardID int64) error {
	card, err := e.Store.GetCard(ctx, cardID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if card.State == "working" {
		return nil
	}
	// A tool (finish_card/send_back) moves the card while its run is still
	// returning. A reconcile in that window must leave the card to the run's
	// wrapper, which ends the run and reconciles again.
	if _, err := e.Store.OpenCardRun(ctx, card.ID); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	retry := false
	if card.State == "stalled" {
		c, ok := e.Roster.Get(card.Assignee)
		if !ok || c.Coding || card.StallCode != "cannot_work" {
			return nil
		}
		retry = true
	}
	cols, err := e.Store.BoardColumns(ctx, card.ProjectID)
	if err != nil {
		return err
	}
	col, ok := columnByID(cols, card.ColumnID)
	if !ok || !workColumn(cols, col) {
		return nil
	}
	from := []string{"idle", "queued"}
	if retry {
		from = append(from, "stalled")
	}
	claimed, ok, err := e.Store.ClaimCard(ctx, card.ID, from)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	card = claimed

	project, err := e.Store.GetProject(ctx, card.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	room, err := e.Store.GetRoom(ctx, project.RoomID)
	if err != nil {
		_, _, err := e.Store.StallCard(ctx, card.ID, "this project is no longer open", "not_member", "system")
		return err
	}
	if !contains(room.Members, card.Assignee) {
		name := card.Assignee
		if c, ok := e.Roster.Get(card.Assignee); ok {
			name = c.Name
		}
		_, _, err := e.Store.StallCard(ctx, card.ID, fmt.Sprintf("%s isn't in this project", name), "not_member", "system")
		return err
	}
	c, ok := e.Roster.Get(card.Assignee)
	if !ok {
		_, _, err := e.Store.StallCard(ctx, card.ID, fmt.Sprintf("%s isn't in this project", card.Assignee), "not_member", "system")
		return err
	}

	if !c.Coding {
		if e.RunCard == nil {
			_, _, err := e.Store.StallCard(ctx, card.ID, "no worker is configured for this card", "run_failed", "system")
			return err
		}
		run, err := e.Store.CreateCardRun(ctx, card.ID, card.Assignee)
		if errors.Is(err, store.ErrBusy) {
			_, _, serr := e.Store.StallCard(ctx, card.ID, "a run is already working this card", "run_failed", "system")
			return serr
		}
		if err != nil {
			_, _, serr := e.Store.StallCard(ctx, card.ID, "couldn't start a run: "+err.Error(), "start_failed", "system")
			if serr != nil {
				return errors.Join(err, serr)
			}
			return err
		}
		if _, err := e.Store.AddCardEvent(ctx, store.CardEvent{
			CardID: card.ID, Kind: "run_started", Actor: card.Assignee, CharacterID: card.Assignee,
			FromColumnID: &card.ColumnID, ToColumnID: &card.ColumnID, RunID: &run.ID, Note: card.Title,
		}); err != nil {
			return err
		}
		input, err := e.CardContext(ctx, card.ID)
		if err != nil {
			return err
		}
		runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		e.mu.Lock()
		if e.runs == nil {
			e.runs = map[int64]context.CancelFunc{}
		}
		e.runs[run.ID] = cancel
		e.mu.Unlock()
		go func() {
			rerr := e.RunCard(runCtx, card, run, c, input)
			e.mu.Lock()
			delete(e.runs, run.ID)
			e.mu.Unlock()
			e.finishCardRun(context.WithoutCancel(runCtx), run, rerr)
		}()
		return nil
	}
	if strings.TrimSpace(project.Path) == "" {
		_, _, err := e.Store.StallCard(ctx, card.ID, "this project has no folder", "folder_missing", "system")
		return err
	}
	task, err := e.Store.CreateStartedCodeTask(ctx, store.CodeTask{
		CharacterID: card.Assignee, ProjectID: project.ID, CardID: card.ID,
		Mode: project.DefaultMode, Goal: card.Title, Cwd: project.Path,
	})
	if errors.Is(err, store.ErrBusy) {
		reason := "waiting for the folder"
		if open, oerr := e.Store.OpenProjectTask(ctx, project.ID, card.Assignee); oerr == nil {
			reason = fmt.Sprintf("waiting for task #%d", open.ID)
		} else if open, oerr := e.Store.OpenDirectTask(ctx, project.ID); oerr == nil {
			reason = fmt.Sprintf("waiting for task #%d to free the folder", open.ID)
		}
		_, _, err := e.Store.QueueCard(ctx, card.ID, reason, "system")
		return err
	}
	if err != nil {
		_, _, serr := e.Store.StallCard(ctx, card.ID, "couldn't start a task: "+err.Error(), "start_failed", "system")
		if serr != nil {
			return errors.Join(err, serr)
		}
		return err
	}
	if _, err := e.Store.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_started", Actor: card.Assignee, CharacterID: card.Assignee,
		FromColumnID: &card.ColumnID, ToColumnID: &card.ColumnID, TaskID: &task.ID, Note: card.Title,
	}); err != nil {
		return err
	}
	input, err := e.CardContext(ctx, card.ID)
	if err != nil {
		return err
	}
	if e.RunTask != nil {
		go e.RunTask(context.WithoutCancel(ctx), card, task, c, input)
	}
	return nil
}

// TaskEnded is called whenever a coding task ends. A task not linked to a card
// only frees the folder; a card task records its result and moves, or stalls.
// It is idempotent: the run_started event and the card's current column decide.
func (e *Engine) TaskEnded(ctx context.Context, taskID int64) (err error) {
	task, err := e.Store.GetCodeTask(ctx, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() {
		if rerr := e.ReconcileProject(ctx, task.ProjectID); rerr != nil && err == nil {
			err = rerr
		}
	}()
	if task.CardID == 0 {
		return nil
	}
	started, err := e.Store.LatestCardEventForTask(ctx, task.ID, "run_started")
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if started.ToColumnID == nil {
		return nil
	}
	latest, lerr := e.Store.LatestCardRunStarted(ctx, task.CardID)
	if lerr == nil && (latest.TaskID == nil || *latest.TaskID != task.ID) {
		return nil // a newer task or card run has the card
	}
	card, err := e.Store.GetCard(ctx, task.CardID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if card.ColumnID != *started.ToColumnID || card.State != "working" {
		return nil // the user moved the card, or another path already handled it
	}
	if task.Status == "open" {
		return nil
	}
	if task.Status == "done" {
		summary := strings.TrimSpace(task.Summary)
		if summary == "" {
			summary = fmt.Sprintf("Task #%d finished.", task.ID)
		}
		_, err = e.Store.FinishCard(ctx, card.ID, task.CharacterID, task.CharacterID, summary, &task.ID)
		return err
	}
	reason := fmt.Sprintf("task #%d was %s", task.ID, task.Status)
	if s := strings.TrimSpace(task.Summary); s != "" {
		reason += ": " + s
	}
	if _, err := e.Store.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_finished", Actor: task.CharacterID, CharacterID: task.CharacterID,
		FromColumnID: &card.ColumnID, ToColumnID: &card.ColumnID, TaskID: &task.ID, Note: task.Status,
	}); err != nil {
		return err
	}
	_, _, err = e.Store.StallCard(ctx, card.ID, reason, "task_"+task.Status, "system")
	return err
}

// StopProject stops every card in a project and returns the coding tasks the
// caller must close. A project is soft-deleted first, so no reconcile can
// start a new run while the old ones are draining.
func (e *Engine) StopProject(ctx context.Context, projectID int64, actor, reason string) ([]store.CodeTask, error) {
	cards, err := e.Store.ProjectCards(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var tasks []store.CodeTask
	for _, card := range cards {
		task, ok, err := e.StopCard(ctx, card.ID, actor, reason)
		if err != nil {
			return tasks, err
		}
		if ok {
			tasks = append(tasks, task)
		}
	}
	return tasks, nil
}

// StopMember stops the cards assigned to one character and returns their open
// coding tasks. The character should already be out of the project room, so no
// reconcile can start them again.
func (e *Engine) StopMember(ctx context.Context, projectID int64, characterID, actor, reason string) ([]store.CodeTask, error) {
	cards, err := e.Store.ProjectCards(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var tasks []store.CodeTask
	for _, card := range cards {
		if card.Assignee != characterID {
			continue
		}
		task, ok, err := e.StopCard(ctx, card.ID, actor, reason)
		if err != nil {
			return tasks, err
		}
		if ok {
			tasks = append(tasks, task)
		}
	}
	return tasks, nil
}

// RetryCard clears a stalled card and asks the board to evaluate it again. It
// is the user's "try this step once more" without moving the card out and back.
func (e *Engine) RetryCard(ctx context.Context, cardID int64, actor string) (store.Card, error) {
	card, err := e.Store.GetCard(ctx, cardID)
	if err != nil {
		return store.Card{}, err
	}
	if card.State != "stalled" {
		return card, fmt.Errorf("card #%d is not stalled", card.ID)
	}
	card, ok, err := e.Store.RetryStalledCard(ctx, card.ID)
	if err != nil {
		return store.Card{}, err
	}
	if !ok {
		// A concurrent retry (or a finish) already moved it on.
		return e.Store.GetCard(ctx, cardID)
	}
	if _, err := e.Store.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "retried", Actor: actor, Note: "retried the card",
	}); err != nil {
		return store.Card{}, err
	}
	if err := e.ReconcileProject(ctx, card.ProjectID); err != nil {
		return store.Card{}, err
	}
	return e.Store.GetCard(ctx, card.ID)
}

// SendBack is a worker's one-column return with a note.
func (e *Engine) SendBack(ctx context.Context, cardID int64, characterID, note string) error {
	card, err := e.Store.GetCard(ctx, cardID)
	if err != nil {
		return err
	}
	if card.State != "working" {
		return fmt.Errorf("card #%d is not working", cardID)
	}
	if _, err := e.Store.SendBackCard(ctx, cardID, characterID, note); err != nil {
		return err
	}
	return e.ReconcileProject(ctx, card.ProjectID)
}

// FinishCard is a non-coding worker's finish. Coding tasks finish through
// TaskEnded with their task id.
func (e *Engine) FinishCard(ctx context.Context, cardID int64, characterID, result string) error {
	card, err := e.Store.GetCard(ctx, cardID)
	if err != nil {
		return err
	}
	if card.State != "working" {
		return fmt.Errorf("card #%d is not working", cardID)
	}
	if _, err := e.Store.FinishCard(ctx, cardID, characterID, characterID, result, nil); err != nil {
		return err
	}
	return e.ReconcileProject(ctx, card.ProjectID)
}

// StopCard clears a card's working/queued state for a user edit and returns its
// open coding task, if any, so the caller closes it with the coding engine.
func (e *Engine) StopCard(ctx context.Context, cardID int64, actor, reason string) (store.CodeTask, bool, error) {
	// End a card run before its context and card state go away, so its wrapper
	// sees "stopped" and cannot stall the card the user just moved.
	cardRun := false
	if run, err := e.Store.OpenCardRun(ctx, cardID); err == nil {
		cardRun = true
		if _, err := e.Store.EndCardRun(ctx, run.ID, "stopped", "stopped: "+reason); err != nil && !errors.Is(err, store.ErrNotFound) {
			return store.CodeTask{}, false, err
		}
		if started, err := e.Store.LatestCardEventForRun(ctx, run.ID, "run_started"); err == nil {
			if _, err := e.Store.AddCardEvent(ctx, store.CardEvent{
				CardID: cardID, Kind: "run_finished", Actor: actor, CharacterID: run.CharacterID,
				FromColumnID: started.ToColumnID, ToColumnID: started.ToColumnID, RunID: &run.ID,
				Note: "stopped: " + reason, Payload: []byte(`{"status":"stopped"}`),
			}); err != nil {
				return store.CodeTask{}, false, err
			}
		}
		e.mu.Lock()
		cancel := e.runs[run.ID]
		delete(e.runs, run.ID)
		e.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.CodeTask{}, false, err
	}
	if _, ok, err := e.Store.CancelCardRun(ctx, cardID, actor, reason); err != nil {
		return store.CodeTask{}, false, err
	} else if !ok {
		return store.CodeTask{}, false, nil
	}
	task, err := e.Store.OpenCardTask(ctx, cardID)
	if errors.Is(err, store.ErrNotFound) {
		return store.CodeTask{}, false, nil
	}
	if err != nil {
		return store.CodeTask{}, false, err
	}
	if !cardRun {
		// A card run records its stop above; a coding task's stop is recorded
		// here because its own end will see the card already idle.
		var from *int64
		if started, err := e.Store.LatestCardEventForTask(ctx, task.ID, "run_started"); err == nil {
			from = started.ToColumnID
		}
		if _, err := e.Store.AddCardEvent(ctx, store.CardEvent{
			CardID: cardID, Kind: "run_finished", Actor: actor, CharacterID: task.CharacterID,
			FromColumnID: from, ToColumnID: from, TaskID: &task.ID,
			Note: "stopped: " + reason, Payload: []byte(`{"status":"stopped"}`),
		}); err != nil {
			return store.CodeTask{}, false, err
		}
	}
	return task, true, nil
}

// finishCardRun records a card run's outcome. A tool (finish_card/send_back)
// moves the card; this wrapper only observes. A run that returns without a
// move is a failed step the user has to see.
func (e *Engine) finishCardRun(ctx context.Context, run store.CardRun, runErr error) {
	current, err := e.Store.GetCardRun(ctx, run.ID)
	if err != nil || current.Status != "running" {
		return
	}
	card, err := e.Store.GetCard(ctx, current.CardID)
	if errors.Is(err, store.ErrNotFound) {
		_, _ = e.Store.EndCardRun(ctx, current.ID, "stopped", "the card was deleted")
		return
	}
	if err != nil {
		log.Printf("board: card run %d: %v", current.ID, err)
		return
	}
	started, err := e.Store.LatestCardEventForRun(ctx, current.ID, "run_started")
	if err != nil {
		_, _ = e.Store.EndCardRun(ctx, current.ID, "failed", "the run had no start record")
		return
	}
	latest, lerr := e.Store.LatestCardRunStarted(ctx, card.ID)
	if lerr == nil && (latest.RunID == nil || *latest.RunID != current.ID) {
		_, _ = e.Store.EndCardRun(ctx, current.ID, "stopped", "another run has the card")
		return
	}
	moved := started.ToColumnID == nil || card.ColumnID != *started.ToColumnID || card.State != "working"
	status, summary := "done", ""
	if runErr != nil {
		status, summary = "failed", runErr.Error()
	}
	if !moved {
		status = "failed"
		if runErr == nil {
			summary = "the run ended without finishing the card"
		}
	} else if status == "done" {
		if results, err := e.Store.CardResults(ctx, card.ID); err == nil && len(results) > 0 {
			summary = results[len(results)-1].Text
		}
	}
	if _, err := e.Store.EndCardRun(ctx, current.ID, status, summary); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return
		}
		log.Printf("board: card run %d: %v", current.ID, err)
		return
	}
	if _, err := e.Store.AddCardEvent(ctx, store.CardEvent{
		CardID: card.ID, Kind: "run_finished", Actor: current.CharacterID, CharacterID: current.CharacterID,
		FromColumnID: started.ToColumnID, ToColumnID: started.ToColumnID, RunID: &current.ID,
		Note: summary, Payload: []byte(`{"status":"` + status + `"}`),
	}); err != nil {
		log.Printf("board: card run %d: recording its end: %v", current.ID, err)
	}
	if !moved {
		reason := summary
		if runErr != nil {
			reason = "the run failed: " + runErr.Error()
		}
		if _, _, err := e.Store.StallCard(ctx, card.ID, reason, "run_failed", "system"); err != nil {
			log.Printf("board: card %d: stalling the failed run: %v", card.ID, err)
		}
	}
	if err := e.ReconcileProject(ctx, card.ProjectID); err != nil {
		log.Printf("board: card run %d: reconciling: %v", current.ID, err)
	}
}

// RecoverRuns closes the card runs a restart interrupted. No goroutine owns
// them any more, so they would otherwise leave a card Working forever and
// block its next run. A run that had already moved its card is only ended; a
// card still marked working is stalled for the user.
func (e *Engine) RecoverRuns(ctx context.Context) error {
	runs, err := e.Store.RunningCardRuns(ctx)
	if err != nil {
		return err
	}
	for _, run := range runs {
		const summary = "the app restarted before the run finished"
		if _, err := e.Store.EndCardRun(ctx, run.ID, "failed", summary); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue // another path ended it first
			}
			return err
		}
		started, serr := e.Store.LatestCardEventForRun(ctx, run.ID, "run_started")
		if serr != nil && !errors.Is(serr, store.ErrNotFound) {
			log.Printf("board: recovering card run %d: %v", run.ID, serr)
		}
		var from, to *int64
		if serr == nil {
			from, to = started.FromColumnID, started.ToColumnID
		}
		if _, err := e.Store.AddCardEvent(ctx, store.CardEvent{
			CardID: run.CardID, Kind: "run_finished", Actor: "system", CharacterID: run.CharacterID,
			FromColumnID: from, ToColumnID: to, RunID: &run.ID,
			Note: summary, Payload: []byte(`{"status":"failed"}`),
		}); err != nil {
			log.Printf("board: recovering card run %d: recording its end: %v", run.ID, err)
		}
		card, err := e.Store.GetCard(ctx, run.CardID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if card.State != "working" {
			continue
		}
		if _, _, err := e.Store.StallCard(ctx, card.ID, summary, "run_failed", "system"); err != nil {
			return err
		}
	}
	return nil
}

// RecoverWorking fixes cards a crash left "working" with nothing running them.
// A card with an open card run or an open coding task is still owned by that
// step (the task may be waiting for the user), so it is left alone. A card
// whose latest run ended but whose state never followed is stalled.
func (e *Engine) RecoverWorking(ctx context.Context) error {
	projects, err := e.Store.Projects(ctx)
	if err != nil {
		return err
	}
	for _, project := range projects {
		cards, err := e.Store.ProjectCards(ctx, project.ID)
		if err != nil {
			return err
		}
		for _, card := range cards {
			if card.State != "working" {
				continue
			}
			if _, err := e.Store.OpenCardRun(ctx, card.ID); err == nil {
				continue
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if _, err := e.Store.OpenCardTask(ctx, card.ID); err == nil {
				continue
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			started, err := e.Store.LatestCardRunStarted(ctx, card.ID)
			if err == nil && started.TaskID != nil && started.ToColumnID != nil && *started.ToColumnID == card.ColumnID {
				// Only the task whose run started in this column, and whose end
				// the board has not recorded, can resolve this card.
				if _, ferr := e.Store.LatestCardEventForTask(ctx, *started.TaskID, "run_finished"); errors.Is(ferr, store.ErrNotFound) {
					if err := e.TaskEnded(ctx, *started.TaskID); err != nil {
						return err
					}
					continue
				} else if ferr != nil && !errors.Is(ferr, store.ErrNotFound) {
					return ferr
				}
			}
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if _, _, err := e.Store.StallCard(ctx, card.ID, "the card was left working with nothing running", "run_failed", "system"); err != nil {
				return err
			}
		}
	}
	return nil
}

// NeedsYou is the board's count for the navigation.
func (e *Engine) NeedsYou(ctx context.Context, projectID int64) (int, error) {
	return e.Store.NeedsYou(ctx, projectID)
}

func columnByID(cols []store.BoardColumn, id int64) (store.BoardColumn, bool) {
	for _, c := range cols {
		if c.ID == id {
			return c, true
		}
	}
	return store.BoardColumn{}, false
}

// workColumn is the builder's-call rule: the first column is intake, the last
// is Done, and a gate is a gate. Everything between is work.
func workColumn(cols []store.BoardColumn, c store.BoardColumn) bool {
	return c.Position > 0 && c.Position < len(cols)-1 && !c.Gate
}

func contains(list []string, want string) bool {
	for _, got := range list {
		if got == want {
			return true
		}
	}
	return false
}
