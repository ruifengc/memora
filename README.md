# Memora

Memora shares project knowledge and personal preferences across one user's agents. Each new conversation can inject a short startup context with links to topic directories. Agents follow a known topic to its distilled memories, search when the right route is unclear, and open originals when they need evidence.

## How memory works

Suppose one agent records “Use UTC for exports” in project `reports`. A second agent can find that decision as soon as the write commits. Later, the organizer may add it to a topic or include it in the next session's overview. Both agents use the same Memora instance and the same project ID.

### 1. What SQLite stores

A memory is the current distilled note, identified by project and key. An empty project holds personal memory. A topic groups notes within one scope. A relation can connect notes across projects.

```mermaid
flowchart TD
    O["Observations and optional originals"] -->|support| M["Current memory"]
    M -->|title and text| F["FTS5 search index"]
    M -->|previous content| H["Revision history"]
    M -->|directed relation| N["Another memory"]
    T["Topic directory"] -->|lists| M
    C["Startup snapshot"] -->|may cite| M
    S["Published topic synthesis"] -->|cites a version of| M
```

A note can also have a direct original. Originals, observation text and old revisions stay out of the search index. In developer mode a client can fetch them separately to check a decision or trace a correction. Deleting the note also deletes its linked observations and revisions.

### 2. How a write becomes searchable

Use `PUT` when the client knows the key and the complete replacement text. Use `POST /v1/remember` when the client wants the shared model to decide how an observation fits. The client decides what to submit.

```mermaid
flowchart TD
    A["POST /v1/remember"] --> B["Review candidates and topic links"]
    B -->|possible match| I["Read the full candidate"]
    I -->|update| W["Write current note"]
    I -->|distinct fact| W
    B -->|create| W
    B -->|skip| R["Save receipt and optional original"]
    I -->|keep| K["Attach source to existing note"]
    D["PUT by project and key"] --> W
    W -->|distilled content changes| X["Update search and queue refresh in one transaction"]
    X -->|shared model enabled| Y["Refresh topics and startup context as needed"]
```

For example, a correction from UTC to local time can update the same key. The previous text remains in history. Memora withholds a startup snapshot that explicitly cited the changed note until a replacement is published. Search already sees the correction while refresh is pending.

### 3. How a new session finds a decision

```mermaid
flowchart TD
    A["GET /v1/context?project=reports"] --> B["Inject returned Markdown"]
    B --> C{"Enough information?"}
    C -->|yes| Z["Use the decision"]
    C -->|no| D{"Relevant topic?"}
    D -->|yes| T["Open topic and read synthesis if available"]
    D -->|unclear| Q["POST /v1/query for excerpts"]
    T -->|follow key| M["Read current memory"]
    Q -->|follow hit| M
    M --> Z
    M -->|verify in dev mode| E["Open observations, originals or revisions"]
    M -->|explore in dev mode| L["Follow related memories one hop"]
```

When the project is unknown, start with `GET /v1/context` and follow a project link. Reading and searching work without an LLM. The optional [Dream preview](#dream-over-an-existing-topic) summarizes one topic on request and requires a separate publication step.

## Run

```sh
CGO_ENABLED=0 go build -o memora ./cmd/memora
./memora -db ./memora.db
```

Building requires Go 1.26 or newer. The executable includes SQLite. The default listen address is `127.0.0.1:8787`. With no `-db`, the database is stored in the user's configuration directory. Set `MEMORA_TOKEN` and send an `Authorization: Bearer ...` header when binding beyond loopback. Use a TLS reverse proxy when serving across an untrusted network.

## Default API

Clients can follow links returned by context, topics and search. Use a stable project ID across clients. In **URL paths**, `~` stands for personal memory, so a personal note lives at `/v1/projects/~/memories/{key}`. In JSON, personal scope remains the empty string.

| Method | Path | When to use it |
| --- | --- | --- |
| GET | `/v1/status` | Check service availability and model configuration. |
| GET | `/v1/context` | Inject `markdown`. Pass `?project=reports` for personal and project snapshots, each up to 2,400 UTF-8 bytes. Omit the project for the project directory and follow the returned `next` URL to continue. |
| POST | `/v1/query` | Search for excerpts or omit `query` to browse recent notes. Omit `project` to search all scopes. |
| POST | `/v1/remember` | Ask the shared model to integrate an observation. |
| GET | `/v1/projects/{project}/topics/{key}` | Browse a topic, its synthesis and member links. Pass `next` as `after` for another page. |
| GET | `/v1/projects/{project}/memories/{key}` | Read a distilled note and its ETag. |
| PUT | `/v1/projects/{project}/memories/{key}` | Create or replace a note directly, even without a model. |
| DELETE | `/v1/projects/{project}/memories/{key}` | Remove a note, its history, linked observations and topic memberships. |

### Read and write without a model

```sh
curl -sS -X PUT http://127.0.0.1:8787/v1/projects/memora/memories/fts \
  -H 'Content-Type: application/json' \
  -d '{"title":"SQLite search","text":"Verify FTS5 when changing the SQLite build.","source":"codex:run-12"}'

curl -sS -X POST http://127.0.0.1:8787/v1/query \
  -H 'Content-Type: application/json' \
  -d '{"project":"memora","query":"FTS5"}'

curl -sS http://127.0.0.1:8787/v1/projects/memora/memories/fts
```

Use `If-Match` with the quoted ETag for conditional edits and deletes. Use `If-None-Match: *` for creation only. A stale condition returns `412`. Direct writes replace the complete record, including its optional original. Linked observations survive direct edits.

Search indexes titles and distilled text. It accepts a keyword or a sentence up to 512 UTF-8 bytes. Sentence search ranks overlapping text and supports Chinese without spaces. It does not use vectors. Originals, observations and old revisions stay outside search and startup context. See [OpenAPI](openapi.yaml) for the JSON contract.

### Integrate a memory

```sh
curl -sS -X POST http://127.0.0.1:8787/v1/remember \
  -H 'Content-Type: application/json' \
  -d '{"id":"codex-session12-event3","agent":"codex","session":"session12","project":"memora","text":"The release build must include FTS5.","source":"codex:session12","original":"Optional source text"}'
```

`text` is the upstream's proposed observation. `project` is an optional write constraint. An explicit project limits creation, updates and observation attachment to that project. An empty string selects personal memory. Omit the field to let the model choose. Cross-project candidates and links remain available in all cases. `candidates` can name memories the calling agent already found. The model sees the project directory and bounded text-search candidates, can browse project and topic indexes, and reads a complete candidate before revising it. It chooses to create, update, keep, or skip; the response contains the action and any affected memory. Text search and model navigation are best-effort, so callers can supply candidates when they already know the relevant memories.

The optional `agent` and `session` help find prior observations from the same session; `occurred_at` accepts a date or RFC 3339 timestamp when the source supplies one. A caller-provided `id` makes retries idempotent while that observation exists: reuse it only for the same input. Omitting it generates an ID returned on success. Use a stable ID when retrying a timed-out request.

Observations linked to a memory are retained outside search. Developer mode allows reading and deleting them by ID. When the model skips an input, only its idempotency receipt and any explicitly supplied original are retained; the rejected observation text is discarded. Original source text is retained if supplied and is never sent to the model. In developer mode, read each linked original through `/v1/observations/{id}/original`; the memory's `/original` returns its direct original, or the latest observation original if none was written directly. When a memory is deleted, its observations and old versions are deleted too. Removing an observation also removes its retry ID.

The model works against a consistent candidate snapshot. Concurrent memory, source, relation or directory changes cause a fresh attempt or a `412` response; invalid model output and timeouts do not publish partial changes. `remember` needs a model and returns `503` when none is configured. Direct writes, browsing and text search remain available without one.

## Shared model

Set `MEMORA_LLM_BASE_URL` (for example, an OpenAI-compatible endpoint ending in `/v1`), `MEMORA_LLM_MODEL`, and `MEMORA_LLM_API_KEY` when the endpoint requires authentication. To enable Aether's Tencent session routing, set `MEMORA_LLM_PROVIDER=tencent`.

One instance uses the same model for all clients, Remember, automatic refresh and Dream. Agent and session names identify observation sources. With no model configured, direct writes, search and reads remain available.

### First launch from a client

Call `GET /v1/status` with the service token if required. The response looks like `{"service":"memora","llm_configured":true}`. This reports startup configuration without contacting the model or exposing credentials.

- Reuse a configured instance. Changes to the client's chat model do not alter Memora.
- When provisioning a local instance, check the executable and saved service settings separately. Install the executable if missing. If no model settings exist, initialize the service environment once from the client's current compatible model, endpoint and credentials. Keep secrets in the host's protected configuration. Preserve partial settings and report missing fields.
- If a running instance reports false, apply missing settings and restart only an instance managed by the client. Leave independently managed services under their owner's control. Recheck status after startup.
- A failed connection, an authentication error or an unsupported status endpoint cannot establish that Memora is absent. Avoid starting a second service on that basis.

## Optional AI refresh

The embedded Aether Go organizer processes actual additions, corrections and removals from a durable queue. Batches include the current snapshot, a short list of existing topic descriptions, and relevant notes previously cited by the snapshot or linked to the affected topics. The organizer can route a note into a topic and keep the startup snapshot. Routine notes and raw-only edits need no change to what the next conversation sees.

Memora validates evidence keys and checks versions before publishing. Topic edits and a proposed snapshot commit together. Publishing a snapshot explicitly preserves its text for the queued changes while leaving those changes available for topic organization. Model errors leave pending work in SQLite for retry. Original records stay outside model input. Opening a database from the previous version preserves its snapshots and schedules existing memories for topic classification.

At session start, inject the `markdown` returned by `context`. If the project is unknown, use the project routes in the default context and load a matching project when it becomes relevant. When a topic matches the task, follow its path and fetch the memory keys it lists. Use `query` if the right topic is unclear. Integrations choose when to capture and distill their sessions.

## Developer mode

Start with `./memora -dev -db ./memora.db` to enable the [full API](openapi.dev.yaml). This flag applies to the entire instance. All authenticated clients gain the additional access, including original records and manual publication. Use a trusted local environment. The flag leaves authentication, background refresh and the database format unchanged.

- **Inspect a note.** Append `?include=related,sources,history` to its GET path. Each requested page holds up to 20 entries from one read snapshot. Continue one page at a time with `?include=history&after=123` using its numeric `next`. Follow a revision's `path` or use `?version=...` alone. Only plain reads return the note ETag.
- **Check evidence.** Append `/original` to a note or observation path for plain text. Read or delete individual observations at `/v1/observations/{id}`.
- **Maintain links.** GET or PUT the note's `/relations` to read or replace outgoing edges using their own ETag. Expanded reads show both directions.
- **Manage directories.** Under `/v1/projects/{project}`, PUT `topics/{key}` or PUT `context`. The startup response includes the current snapshot version for conditional publication.

### Migrating existing clients

This change removes old routes in both modes. Replace `/healthz` with `GET /v1/status` (200 JSON). Replace `/v1/projects` with the paged `projects` in `GET /v1/context`. Prefix personal memory and topic paths with `/v1/projects/~/` in place of `/v1/`. Read snapshots from startup context. Move manual snapshot writes and inspection to developer mode using the paths above. Replace the former `/related`, `/observations` and `/revisions` note subpaths with the corresponding `include` fields.

### Review shared memory with Dream

Back up the SQLite database before upgrading. Schema 5 migrates on first open and older builds cannot open it. A configured service model is required to start a review. Topic listing, synthesis preview and guarded synthesis publication are also available on the default server.

1. Send JSON `{}` to `POST /v1/dream` for incremental review across personal and project memory, including uncategorized notes. Use `{"project":""}` for personal only or `{"project":"reports","key":"deploy","mode":"deep"}` for a complete topic pass. Omit key to review a project.
2. Read `GET /v1/dream/{id}` until ready. Inspect changes, including before, reason, replacement text and any cited evidence. Only one job can run. Restart resumes at the last completed batch. POST `{}` to its `/cancel` endpoint to discard pending work. An in-flight model call may finish. GET `/v1/dream` lists the last 30 jobs.
3. After confirmation POST `{"approved":[0,2]}` to `/v1/dream/{id}/publish` to accept changes at those zero-based positions. Use [] to record unchanged notes only. Unselected proposals remain eligible. On 412 rerun against fresh evidence. No candidates means immediate completion.
4. Archive and supersede hide notes from normal reads and recall. Browse `GET /v1/archives?offset=0` in pages of 30. POST project, key and archived version as JSON to `/v1/restore` to return a note to active memory and queue reindexing. Archived keys remain reserved. Explicit deletion remains permanent.

### Dream over an existing topic

With a model configured, `POST /v1/projects/{project}/topics/{key}/dream` previews a short topic synthesis from up to 20 distilled notes. For personal topics use `POST /v1/projects/~/topics/{key}/dream`. The response carries the base ETag and an optional `proposal`. If the model chooses to keep the current synthesis, the proposal is omitted.

To publish, send the proposal object as JSON to `PUT /v1/projects/{project}/topics/{key}/synthesis` or the global equivalent. Set `If-Match` to the preview ETag. Replies return `412` if the topic or cited evidence changed. Published syntheses appear on topic reads and are withheld when a cited note changes or is deleted. Explicit publication accepts a hand-written synthesis with evidence versions from exact memory reads, including when no model is configured.

The [memory maintenance design](docs/memory-maintenance.md) describes the current manual pass and possible scheduling and maintenance extensions.
