# squad

A small crew of AI characters you can talk to, each with its own personality,
model, tools and memory. You pick a character, chat with it, and it remembers
what you told it, but only what you told *it*. As with real people, telling one
of them something doesn't mean the others know.

It runs on your own machine: a Go server, a Vue frontend, and a Postgres
database that keeps every conversation.

## The squad

Shipped agents live in `agents/`, one JSON file each, embedded in the binary:

- `agents/builtin/` are in the squad from the first run.
- `agents/starters/` are saved once, on a fresh install, as ordinary
  characters: Assistant and Dev. Edit or delete them like any other.

A character has a persona (who it is), a job (what it is for) and abilities
(web, memory, coding, day). Ability instructions and the job are added to the
prompt at turn time, never saved into the persona. One character at a time
keeps the day.

You can also make characters from the home screen: describe one, pick its
job and abilities, review the draft, and save it to the
`characters` table. A character made in the app can be edited or deleted from
its profile (the ⓘ button in its chat); shipped agents change only in their
file. Deleting hides the character but keeps its id taken, so a new character
never inherits the old one's memory, and it is refused while the character is
in a room. Three ship today:

| Character | Where | What it does | Default model |
|---|---|---|---|
| **Socrates** | built in | Answers questions with questions until you find out what you actually believe. | `deepseek-v4.1-flash` |
| **Ria** | built in | Researcher: searches the web, reads the pages, cites every source. | Claude Code over ACP (`opus`) |
| **Assistant** | starter | Keeps your day: morning and evening check-ins, plans, what you actually did, reminders. Answers anything else too. | `claude-haiku-5-5` |

Socrates and Ria are conversation partners. The Assistant starts with the day (see
[The Assistant's day](#the-assistants-day)): its file sets `"daily": true`, and
only one character at a time may.

Background work does not depend on the Assistant: the share gate, the day
close (facts for every character), the rolling summary and character drafts
run over ACP too, on the jobs model: the `jobs_model` setting when it is set
and available, else the default model. With nothing detected they fail with a
message that says to sign an agent in on the Models screen.

## How it works

### A turn

When you send a message, the server:

1. Builds the character's prompt from its persona, plus its memory (see below).
2. Sends the conversation to the character's model and streams the reply back
   to the browser.
3. If the model calls a tool (`web_search`, `remember`, `plan_tasks`, …), it runs
   the tool, feeds back the result, and loops until the model answers in text.
4. Saves both messages to Postgres.

### One route to a chat: ACP

Every character turn runs through a real agent over
[ACP](https://agentclientprotocol.com), the Agent Client Protocol:

- `"provider": "claude"` runs Claude Code through `claude-agent-acp`.
- `"provider": ""` (OpenCode) runs `opencode acp --pure`.

The agent reaches the app's tools (`web_search`, `fetch_url`, `remember`,
`forget`, `recall`, and the daily tools) through a localhost MCP server, with
the character's allowlist and the room rules applied exactly as before. One
session per turn: the app builds the context from Postgres and sends it as
text, so forget, rooms, the share gate, the rolling summary, the model picker
and the tool chips all keep working, and nothing the agent stores outlives the
turn. Agents run with `HOME=agent-home/<kind>`, so your own `~/.claude`, your
OpenCode config and your skills are invisible to them. Claude's own shell, file
and web tools are switched off, so every web read still goes through the app's
guarded `fetch_url`, and the D3 rule (no memory writes in a turn that read the
web) still holds.

Background work runs over ACP too. The share gate, the day close, the rolling
summary and character drafts open a session with no tools, on the jobs model:
the `jobs_model` setting when it is set and available, else the default model.
The share gate always uses it and fails closed (nothing private is shared) when
no model is available.

Models come from what the agents are signed into. On startup, and whenever you
press Refresh on the **Models** screen, the app opens one throwaway session per
agent and reads the models it offers; no prompt is sent, so detection costs no
tokens. The chat header, the new-character form and the Models screen offer
exactly that list, with the character's own model marked (default). If a
character's own model is not available (signed out, or gone from the catalog),
it runs on the default model and the header says so instead of failing. One
conversation can switch between the two agents from one turn to the next,
because every turn starts from the stored history.

### Tools

| Tools | Who has them | What they do |
|---|---|---|
| `web_search`, `fetch_url` | everyone | Search through a local SearXNG and read pages. |
| `remember`, `forget`, `recall` | everyone | Write, delete and search the character's *own* facts about you. |
| `plan_tasks`, `update_task`, `complete_task`, `list_tasks` | Assistant | Today's plan. |
| `log_activity`, `query_activities` | Assistant | What you actually did. |
| `remind_me`, `list_reminders`, `cancel_reminder` | Assistant | Reminders that pop up in its chat. |
| `skip_checkin`, `undo`, `get_overview`, `get_summary` | Assistant | Skip a check-in, undo its last write, look back over days. |

The server refuses to start if a character lists an unknown tool, or if a
character other than the Assistant lists a daily-routine tool.

One safety rule applies to every character: once it has read a web page or
search result in a turn, it can't `remember` or `forget` until your next
message. A page can't plant a "fact" about you.

### Memory

Every character has its own memory, made of four parts:

- **`memory/profile.md`**: a file *you* write, about yourself, also editable on
  the **About me** screen. Every character with memory reads it. Nobody else
  writes to it.
- **Facts**: short notes about you ("works night shifts", "moving to Jakarta in
  March"). A character saves them with `remember`, and the nightly close job
  adds them too (see the next section). Facts marked *core* go into every
  prompt, up to about 2,000 characters. The rest are found by search. Each fact
  also records who it is *about* (`me` or a character id) and who said it
  (`told_by`, taken from the source message's speaker, never from the model).
- **Pre-retrieval**: before each turn, the server searches the character's own
  past messages and facts using your message, and puts a few quoted hits in front
  of the model (at most 4 messages and 3 facts).
- **Search**: keyword search by default. Set `EMBEDDINGS_URL` to add vector
  search (Ollama `bge-m3` in Compose); results from both are merged.

Isolation is enforced in the store, not in the prompt: every fact and message
query takes a character id, and there is no "all characters" query. The only
place that crosses characters is the **Memory screen**. There, you pick a
character to see, search, edit, or forget its facts, or to forget a whole day of
its chats. "What X knows" in a character's profile opens it on that character.

A character's 1:1 threads (never its room copies) are listed in its profile, so
an old chat stays reachable after **New chat**; the Assistant lists its past
days there, read-only.

Set `"context": "none"` on a character to turn its memory off entirely: no
profile, no facts, no retrieval, and no extraction from its chats.

### The nightly close

After each day ends (the day starts at 04:00 by default), a background job
"closes" it one character at a time. For each character that chatted that day,
it reads only that character's messages and current facts, and asks a model what
is worth keeping. New facts are added, outdated ones are superseded, and every
change points back to the message it came from. The server checks all of this in
Go: a character can only change its own facts, quoting its own messages. If one
character's close fails, it retries alone on a later pass, up to 3 times.

### Rooms

A room is a group conversation: you and at least two characters. Everyone in it
hears your messages and the other characters' final replies, never their tool
calls or web reads. Each member keeps its own copy of the room in the store, so
per-character search, forget and "what does this character know" keep working
unchanged; your copy (`me`) is the transcript the UI shows. A project's chat is
a room too (`"kind": "project"`): it belongs to the project, needs only one
character, and is managed from the project screen. The Rooms list shows social
rooms only.

- **Who answers.** Every member you @mention, by id or name, case-insensitive,
  in the order you mention them. With no mention, the last character who spoke
  in the room answers; in a new room, the first member. Members a reply
  @mentions join the end of the queue; when the queue is empty the chain ends.
  At most 4 character turns per message you send, or one for each member you
  mentioned if that's more.
- **Discretion.** Every character has a `discretion` from 0 to 10 (default 5).
  Before each room turn a separate **share gate** decides which of that
  character's facts it is willing to bring up in front of these members.
  0–3 shares freely unless something is obviously private; 4–7 keeps health,
  money, relationships and confidences; 8–10 does not repeat what you told it
  and points the asker to you. Only approved facts enter the prompt, and if the
  gate fails nothing is shared. `profile.md` is not gated: you wrote it for
  everyone. Rooms do not load the Assistant's day records, and they take away
  the tools that would read them (`recall`, `get_overview`, `get_summary`,
  `query_activities`, `list_tasks`, `list_reminders`): both would bypass the
  gate. `remember` and `forget` still work; `remember` can file a fact about
  you or about another member (`about`), limited to the people present.
- **Membership.** Invite a character and remove one at any time. A newcomer
  joins with an empty copy and hears only what is said from then on, like a new
  hire; a removed member keeps what it heard. A social room needs at least two
  characters, so the last two cannot be removed.
- **Sessions.** **New session** starts an empty transcript and empty copies
  for every member. Old sessions stay stored, so the characters still remember
  them, as with an old 1:1 chat, and the room's profile lists them to reread.
  Deleting a room hides it; every member keeps its copies. A project's room is
  deleted with the project.
- **API.** `POST /api/rooms` with `{name, members}`, `GET /api/rooms`,
  `GET /api/rooms/{id}/messages` (the current session's transcript, each row
  with a `speaker`), `POST /api/rooms/{id}/messages` with `{content}`, which
  streams NDJSON `speaker`/`text`/`tool`/`error` events and then `done`,
  `POST /api/rooms/{id}/members` with `{characterId}`,
  `DELETE /api/rooms/{id}/members/{cid}`, `POST /api/rooms/{id}/sessions` to
  start a new session, `GET /api/rooms/{id}/messages?session=N` for an older
  one, `PATCH /api/rooms/{id}` with `{name}` and `DELETE /api/rooms/{id}`. The
  member routes are for social rooms; a project's members are managed under
  `/api/projects`.

### The Assistant's day

The Assistant has one conversation per day instead of separate chats.

- **Check-ins:** at 08:00 it asks what you want to get done today. At 21:00 it
  asks how the day went and lists what it noted. Times and time zone are
  settings (`/api/assistant/settings`, default `TZ` is `Asia/Makassar`).
- **Records:** plans, activities and reminders are stored as records, not just
  chat text, so it can answer "what did I do last Tuesday?" from data.
- **No unasked advice:** it asks and records; it gives advice only when you ask.

Nothing runs on a timer. An open browser tab polls `/api/assistant/due` every
60 s, whichever screen it shows and whether or not a character keeps the day
(without it, the poll only closes past days) (unread Assistant messages get a badge); the
server decides what is due (a check-in, a reminder, a day to close)
and records that decision, so a missed poll, a restart, or two open tabs can't
send a check-in twice. If no tab is open, nothing fires until one is.

### Projects

Work happens in a **project** the app knows: a name, the characters you invite
(one or more), an optional folder, and a **board**. A project owns a **project
chat**, which is a room with those members and the room rules above (@mention
hands the turn on, the share gate, each member's own copy as memory).

- **Create one** on the **Projects** screen: a name, members, and optionally a
  folder through the folder browser. The folder is set at creation; one folder
  belongs to one live project. A project with no folder is a place to talk.
- **Invite and remove at any time** from the project's side panel. A newcomer
  joins with an empty copy and hears only what is said from then on; a removed
  member keeps what it heard. A project needs at least one character. Removing
  a coder closes its open task in the project.
- **The board is the workflow.** It starts with **To do**, **Doing**,
  **Sign off** and **Done**. The first column is intake; the last is Done.
  Both never start work. A gate column (Sign off by default) waits for you.
  The board works for a folderless project too.
- **A card is one task.** Every card has an assignee. You can add, edit, move
  and delete cards by hand, and your edits win: a new assignee or column stops
  a running worker, and the new one starts. Characters can file cards
  (`create_card`) when you ask in the project chat, and a worker can file a
  follow-up, which lands in To do. Characters cannot delete cards or change
  columns.
- **Start right away.** A card that reaches a work column starts its assignee.
  A column can have a **default owner**: a card entering it is reassigned to
  that character. A gate column stops cards until you move them on.
- **The card is the hand-off.** Each step writes its result on the card, oldest
  first; the next worker reads all earlier results. A worker can send a card
  one column back with a note. The board shows each card's assignee, state
  (working, queued, waiting with a reason, needs approval) and latest result.
- **Coding happens only in a project.** Ask in the project chat ("@Dev add a
  README line"): Dev puts a card on the board, assigned to itself in a work
  column. The card opens a coding task in the project's folder, and the chat
  gets "Started task #N". A 1:1 chat with a coder is conversation only: asking
  for work there gets a pointer to the project chat.
- **A card keeps every task and run it had.** A send-back runs a new task or
  run the next time the card reaches a worker. The card links to each task
  thread and run; it does not replace them.
- **Each task has its own thread** (`/tasks/N`, conversation `task:<id>`): the
  coder's messages, the task card with every edit and command, approvals, each
  turn's diff and undo. Talk about the task there; the project chat links
  "task #N" to it.
- **The summary comes back.** When the task ends (`finish_task`, **Close
  task**, or deleting the project), the chat gets "Finished task #N:
  <summary>", so every member hears the outcome.
- **One open task per coder per project**, and one direct task per folder. A
  card that reaches a busy folder waits in a queue, in order, and starts when
  the folder frees. The card's task is created already started, so two chat
  turns cannot pick it up twice.
- **"Needs you" counts** gate cards, stalled cards, and cards waiting on a
  coding approval. The board header shows it for the project; the Projects
  item in the navigation shows it across projects. A card that cannot be
  worked stays in its column with the reason on it (for example "this project
  has no folder") and counts until you move it, reassign it, or press Retry.
  Reordering can't change which column is first or last while either edge has
  cards; empty edges can move.
- **Non-coding workers.** Any character without coding tools (a researcher, a
  reviewer, an assistant) works a card as a **card run**: a background turn in
  its own conversation (`card_run:<id>`), not a coding task and not a room
  turn. It never takes the room lock, so the project chat stays responsive. It
  sees the card's description and every earlier result, has `web_search` and
  `fetch_url`, and ends with `finish_card(result)` or `send_back(note)`. A
  finish writes the result and moves the card; a send-back moves it one column
  left. A run that ends without either stalls the card with the reason and
  waits for you. The run opens from the card; it is read-only.
- **Reviewers read, never write.** In a project with a folder, a card run may
  use `list_files` and `read_file` inside the project folder only (symlinks
  resolved, no writes, no shell), and its input includes the diff of the
  card's newest finished coding task.
- **The upgrade retry.** Cards stalled as "can't work cards yet" in an earlier
  build start automatically on the next reconcile. A failed run is not retried
  automatically; you move it, reassign it, or press Retry.
- **API.** `GET/POST /api/projects`, `GET/PATCH/DELETE /api/projects/{id}`,
  `POST /api/projects/{id}/members` with `{characterId}`,
  `DELETE /api/projects/{id}/members/{cid}`,
  `GET /api/projects/{id}/tasks`, `GET /api/projects/{id}/board`,
  `POST /api/projects/{id}/cards`, `GET/PATCH/DELETE /api/cards/{id}`,
  `POST /api/projects/{id}/columns`, `PATCH/DELETE /api/board/columns/{id}`,
  `POST /api/projects/{id}/columns/order`, `GET /api/board/needs`, and
  `GET /api/projects/dirs` for the folder browser. The project chat uses the
  room routes above.

The board is recorded in Postgres: `board_columns`, `cards` and the
append-only `card_events`. Every move and who made it, every assignee change,
send-backs with their note, stalls, results and every run (linked to its card
and task) is there, so time in a column is a query later. Deleting a card
soft-deletes it and keeps its events and tasks.

How a coder works in the folder:

- **Direct mode** (the only mode for now): Dev edits the project's folder
  itself. Before and after each turn the app snapshots the folder into a hidden
  repo of its own (`agent-home/shadow/<project>.git`, never your own `.git`),
  so each turn has a diff and an **Undo this turn**. Undo shows the files
  first, never overwrites a file you changed after the agent, and goes newest
  turn first. A folder doesn't need to be a git repo. Isolated mode (a worktree
  on its own branch) comes next.
- **The agent:** Dev's model picks it. An OpenCode model runs tasks on
  `opencode acp`, a Claude model on Claude Code (`claude-agent-acp`, with its
  own coding prompt, edits accepted, and no web tools or subagents).
  Switching the model while a task is open starts the other agent fresh, with
  a summary of the task so far.
- **No sandbox:** each open task gets its own agent process, run like your own
  terminal: your home, your environment, your Claude Code or OpenCode login and
  setup (CLAUDE.md, settings, hooks, plugins, AGENTS.md). It can read and change
  anything you can, and commit.
- **Approvals:** edits inside the folder run; every shell command waits on the
  card for **Approve**, **Allow for this task** (that exact command, this task
  only) or **Reject**, unless your own or the project's Claude settings already
  allow it. The app never answers "always", so no rule outlives the
  task (Claude Code also runs read-only commands such as `ls`, and simple
  file commands such as `touch`, without asking). Stop cancels the turn and
  any waiting request. **Auto-approve commands** (on the project screen) turns
  this off for a project: its tasks run commands without asking, and each turn
  can still be undone.
- **Lifecycle:** the agent stops after 15 minutes idle and resumes its session
  on your next message (or starts a fresh one seeded with what happened). Dev
  ends the task with `finish_task`, or you close it. Snapshots are kept 30 days
  after a project's last task.


Setup: `make acp` (installs the Claude Code ACP adapter), then sign in as you
normally would: `claude auth login`, or `opencode auth login` and pick
OpenCode Go. The Models screen shows whether each is ready.

## Run it

Requirements: Go, Node 22 or later (for the Claude adapter), Docker with
Compose, and at least one agent. Install whichever you have an account for:
Claude Code (the pinned adapter) or OpenCode (`opencode` 1.19.4 or later on
your `PATH`). The app holds no provider key; each chat agent keeps its own
sign-in under `agent-home/`, and coders use your own login.

```sh
cp .env.example .env

# Claude Code (optional)
make acp                                       # pinned claude-agent-acp into agent-home/npm
HOME=$PWD/agent-home/claude claude auth login   # once

# OpenCode (optional): sign in to OpenCode Go, OpenRouter, or any provider it supports
HOME=$PWD/agent-home/opencode opencode auth login   # once

make dev   # compose services + hot reload on 127.0.0.1:8080
```

`make acp` pins the adapter's version and installs it under `agent-home/`
(gitignored); nothing downloads it at runtime. The chat agents' sign-ins write
only inside `agent-home/`; coders use your own login and setup, like your
terminal. Then
open the app, open **Models**, press Refresh, and pick a default model.

A missing or signed-out agent stops only its own characters: Socrates keeps
working without Claude, and Ria's turns say what to run. The app starts with no
provider key at all.

Already used OpenCode Go with an older version? Sign OpenCode in once with that
key (choose OpenCode Go at the prompt). The app no longer reads
`OPENCODE_API_KEY`; if it is still in `.env` at startup, the log prints the
command to run.

Open http://127.0.0.1:8080. The Go server proxies every non-`/api` request to
Vite, so that URL is always the live UI: saved `.vue`/`.ts`/`.css` files
hot-update, and a change to Go code, `store/migrations`, `agents/*.json` or
`.env` rebuilds and restarts the server in place. A failed build leaves the
previous server running and prints the compiler error. Ctrl+C stops the app and
Vite; Postgres, SearXNG and Ollama stay up.

`make ui` runs Vite alone on :5175, `make web` builds the UI into `web/`, and
`make build` compiles `./squad`, which embeds that build and needs no Vite.

### Configuration (`.env`)

| Variable | Default | Purpose |
|---|---|---|
| `DATABASE_URL` | local Compose Postgres | Where conversations and memory live. |
| `SEARXNG_URL` | `http://127.0.0.1:8888` | Search backend for `web_search`. |
| `ADDR` | `127.0.0.1:8080` | Listen address. |
| `TZ` | `Asia/Makassar` | Time zone for days and check-ins. |
| `EMBEDDINGS_URL`, `EMBEDDINGS_MODEL` | unset, `bge-m3` | Turn on vector search. |

Provider keys are not app settings: each chat agent keeps its own sign-in
under `agent-home/` and gets only `PATH` and `HOME` from the app. Coders use
your own login and run with your whole environment. Every Compose service
binds to `127.0.0.1` only. Published Docker ports bypass the host firewall,
so don't change them to `0.0.0.0`.

### Smoke test

With `make dev` running, one Claude character and one OpenCode character (Ria
and Socrates ship that way):

1. Ria, 1:1: send "hi". The text streams.
2. Ria: "remember that I like green tea". A fact appears in Ria's memory panel
   and the chip shows Undo; Undo removes it.
3. Ria: "what tools can you call?" names only app tools (`web_search`,
   `fetch_url`, `remember`, `forget`, `recall`), never Bash, Read, Write,
   WebFetch or WebSearch.
4. Socrates: the same three checks.
5. Reload the page: the same tool chips are there (they come from stored
   `toolCalls`).
6. A room with Ria and Socrates: an `@mention` hands the turn over, and
   `recall` is not offered in the room.
7. Stop mid-reply: the run row is `cancelled`.
8. Nothing piles up: `touch /tmp/marker && find agent-home/claude/.claude/projects
   agent-home/opencode -newer /tmp/marker -type f` lists nothing new except
   OpenCode's own log and database under `agent-home/opencode/.local/share/opencode/`.
   The Claude transcript and the OpenCode session row are deleted after every
   turn.

## Add a character

A character has a persona (its personality: the system prompt), a job (a title
and a description of what it is for) and abilities. The four abilities are
`web` (`web_search`, `fetch_url`), `memory` (`remember`, `recall`, `forget`),
`coding` (`start_task`, `finish_task`) and `day` (the daily routine's tools,
see `daily/`). An ability is all or nothing: list every tool of it or none. The
job and each ability's instructions are added to the prompt at turn time, so
keep them out of the persona. One character at a time keeps the day; a change of keeper takes effect from the next day (today's thread stays with the old keeper, and its reminders still fire there). When you
draft a character from a description, the model writes its job too and
picks the abilities that suit it; you review both before saving.

Assistant and Dev (`agents/starters/`) are added once, on start, as ordinary
characters you can edit or delete. To ship another one, add a file to
`agents/starters/` (added on a fresh install only; an existing database does
not get it) or `agents/builtin/` (always in the squad, cannot be edited in the
app, and cannot keep the day), named after the id:

```jsonc
{
  "id": "chef",                  // stable: memory and chats are keyed by it
  "name": "Chef",
  "persona": "You are …",        // personality only
  "job": { "title": "Cook", "description": "Plans meals and explains recipes." },
  "model": "deepseek-v4.1-flash", // its own model; a picker value such as "claude/sonnet" also works
  "provider": "",                // "" for OpenCode, "claude" for Claude Code, both over ACP
  "tools": ["web_search", "fetch_url", "remember", "recall", "forget"], // web + memory, whole abilities
  "context": "memory",           // or "none"
  "discretion": 5,                // 0-10: how much it shares about you in rooms
  "ui": { "tagline": "…", "description": "…", "accentColor": "#e8734a",
          "selectLine": "…", "stats": [...],
          "avatar": { "hair": "variant12", ... } } // optional Notionists face; derived from the id when left out
}
```

`"daily": true` goes with the `day` tools and `"coding": true` with the coding
tools; each is set exactly when the tools are there. A running `make dev`
picks up the new file when anything in `agents/` changes. Don't rename an `id`
later: its chats and facts stay under the old one.

## Code map

| Path | What's there |
|---|---|
| `main.go` | Composition root: reads env and the shipped agents, wires the packages below, serves the UI. |
| `agents/` | The shipped agent files (data only): `builtin/` always on, `starters/` saved once on a fresh install. |
| `coding/` | What a coder gets: a task's engine (turns, approvals, resume, idle stop), the agent start, shadow snapshots with diff and undo, `start_task`/`finish_task`, and the `/api/coding/` task routes. |
| `projects/` | Projects: the project and its room, members and tasks, the folder browser, and the `/api/projects/` routes. |
| `daily/` | The daily routine a `"daily": true` agent gets, all in one place: its tools (tasks, activities, reminders, overview, summary, skip, undo), the `<today>` records in its prompt, check-ins and reminder firing, the rolling summary of today's thread, and the Today panel's API. |
| `server/` | HTTP API handlers (characters, conversations, rooms, settings, the poll, memory screen). |
| `character/` | The `Character` config, validation, the live roster, the one-time starter import, and each character's memory prompt. |
| `backup/` | Daily `pg_dump` backup with pruning. |
| `runner/` | What every agent shares: the turn loop, prompt building, pre-retrieval, the room share gate, the nightly day close (facts for every character), the embedding worker. |
| `httpx/` | JSON-over-HTTP helpers shared by `server/` and `daily/`. |
| `llm/` | Model adapters: ACP agents (`llm/acp`, with the MCP tool server, the detected-model catalog and the generated agent homes), embeddings, and a fake model for tests. |
| `tools/` | The tool registry and the tools every agent may use: web and its own memory, plus the undo log. A capability adds its own (`daily.Register`). |
| `store/` | Postgres access and numbered migrations (`store/migrations/`). |
| `eval/` | Model evals for tool use, memory, grounding and the room share gate. These spend real API credit. |
| `frontend/` | Vue app: a sidebar of characters and rooms, chat and room screens with profile sheets, Memory, Models, and About me. It builds into `web/`, which the binary embeds. |

## Tests and evals

`make test` runs `go vet` and `go test`, then builds and lints the frontend.
Tests use a fake model, so they cost nothing. Store tests create a throwaway
schema in the Compose Postgres; when Postgres isn't reachable they skip with a
message instead of failing. Don't run `go test ./...`: `frontend/node_modules`
contains stray Go packages, so the Makefile filters them out.

`make eval models=claude/haiku runs=3` scores the signed-in agents on tool use,
memory recall, grounding and the share gate (`sets=gate`), and spends API
credit. `-models` and `-judge` take the same picker ids as the app
(`claude/haiku`, `opencode-go/deepseek-v4.1-flash`, `openrouter/…`), and every
call runs over ACP through the app's own adapters and agent homes. The first
ACP run is the new baseline: earlier scores measured the bare OpenCode API and
are not comparable. `go run ./eval -dry-run -models=…` prints the call estimate
first and starts no agent.

## Backups

Once per local day, on the first turn, the server writes
`backups/YYYY-MM-DD.dump` with `pg_dump -Fc` through `docker compose exec`, and
keeps the newest 14 files. An existing day's file is never overwritten; a failed
dump leaves no file and is retried on the next turn. `backups/` is not tracked
by git, so copy it off the machine yourself. `memory/profile.md` isn't in the
dump either; back it up too.

The Postgres user and database are still named `characters`, from before the
rename.

### Restore into a scratch database

```sh
# 1. Create an empty database.
docker compose exec -T postgres createdb -U characters characters_scratch

# 2. Restore the custom-format dump into it.
docker compose exec -T postgres pg_restore -U characters -d characters_scratch \
  --no-owner --no-privileges < backups/2026-12-01.dump

# 3. Start the app against it. Migrations only apply versions newer than the
#    restored schema_version. Then check a conversation.
DATABASE_URL='postgres://characters:characters@127.0.0.1:5432/characters_scratch?sslmode=disable' \
  ADDR=127.0.0.1:8099 ./squad
#    curl -s 'http://127.0.0.1:8099/api/conversations?characterId=assistant'

# 4. Clean up.
docker compose exec -T postgres dropdb -U characters characters_scratch
```

### Restore over the live database

Stop the app first, then:

```sh
docker compose exec -T postgres pg_restore -U characters -d characters \
  --clean --if-exists --no-owner --no-privileges < backups/2026-12-01.dump
```

`docker compose down -v` deletes the database volume. Use `make down` (plain
`down`) unless you mean to start empty.
