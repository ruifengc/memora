# Memora

Memora shares project knowledge and personal preferences across one user's agents. Each new conversation can inject a short startup context with links to topic directories. Agents follow a known topic to its distilled memories, search when the right route is unclear, and open originals when they need evidence.

## Run

```sh
CGO_ENABLED=0 go build -o memora ./cmd/memora
./memora -db ./memora.db
```

Building requires Go 1.26 or newer. The executable includes SQLite. The default listen address is `127.0.0.1:8787`. With no `-db`, the database is stored in the user's configuration directory. Set `MEMORA_TOKEN` and send an `Authorization: Bearer ...` header when binding beyond loopback. Use a TLS reverse proxy when serving across an untrusted network.

## Read and write

```sh
curl -sS -X PUT http://127.0.0.1:8787/v1/projects/memora/memories/fts \
  -H 'Content-Type: application/json' \
  -d '{"title":"SQLite search","text":"Verify FTS5 when changing the SQLite build.","source":"codex:run-12","original":"Optional detailed record"}'

curl -sS -X POST http://127.0.0.1:8787/v1/query \
  -H 'Content-Type: application/json' \
  -d '{"project":"memora","query":"FTS5"}'

curl -sS -X PUT http://127.0.0.1:8787/v1/context/projects/memora \
  -H 'Content-Type: application/json' \
  -d '{"text":"Check FTS5 when changing the SQLite build.","references":[{"project":"memora","key":"fts"}]}'

curl -sS 'http://127.0.0.1:8787/v1/context?project=memora'
```

| API | Behavior |
| --- | --- |
| `GET /v1/context?project={project}` | Read global and project snapshots, topic links, and ready-to-inject `markdown`. Each snapshot holds up to 2,400 UTF-8 bytes. Absent snapshots are omitted. |
| `GET /v1/context/global`, `GET /v1/context/projects/{project}` | Read an individual snapshot and its ETag. |
| `PUT /v1/context/global`, `PUT /v1/context/projects/{project}` | Replace a snapshot with `text` and optional same-scope `references`. |
| `GET /v1/topics`, `GET /v1/projects/{project}/topics` | Browse nonempty topic directories and get their paths. |
| `GET /v1/topics/{key}`, `GET /v1/projects/{project}/topics/{key}` | Read one topic directory and its memory keys, without searching. Pass the returned `next` value as `after` to continue. |
| `PUT /v1/topics/{key}`, `PUT /v1/projects/{project}/topics/{key}` | Publish a topic with a short `title`, a `description` explaining when to open it, and same-scope memory `keys`. An empty list clears the directory. |
| `PUT /v1/memories/{key}`, `PUT /v1/projects/{project}/memories/{key}` | Create or fully replace a global or project memory. The latest value becomes searchable on commit. |
| `GET /v1/memories/{key}`, `GET /v1/projects/{project}/memories/{key}` | Read the distilled text and metadata. Append `/original` for the optional original as plain text. |
| `DELETE /v1/memories/{key}`, `DELETE /v1/projects/{project}/memories/{key}` | Delete a memory and remove it from search. Remove topic links to it immediately. Startup snapshots explicitly citing revised or deleted memories are withheld until republished. |
| `POST /v1/query` | Return bounded excerpts. Set `project` to search one project or to `""` for global entries. Omit it to search everything. Omit `query` to browse recent items. |

The key and project are stable identifiers chosen by the integration. Use the same project ID in each agent. Write operations accept the returned ETag as `If-Match`, or `If-None-Match: *` to create only. A stale condition returns `412`. Memory writes replace the whole record, including the optional original.

Search indexes titles and distilled text. It accepts a keyword or a sentence up to 512 UTF-8 bytes. Sentence search ranks overlapping text and supports Chinese without spaces. Originals stay outside search and startup context. See [OpenAPI](openapi.yaml) for the JSON contract.

## Optional AI refresh

Set `MEMORA_LLM_BASE_URL` (for example, an OpenAI-compatible endpoint ending in `/v1`), `MEMORA_LLM_MODEL`, and `MEMORA_LLM_API_KEY` when the endpoint requires authentication. To enable Aether's Tencent session routing, set `MEMORA_LLM_PROVIDER=tencent`.

The embedded Aether Go organizer processes actual additions, corrections and removals from a durable queue. Batches include the current snapshot, a short list of existing topic descriptions, and relevant notes previously cited by the snapshot or linked to the affected topics. The organizer can route a note into a topic and keep the startup snapshot. Routine notes and raw-only edits need no change to what the next conversation sees.

Memora validates evidence keys and checks versions before publishing. Topic edits and a proposed snapshot commit together. Publishing a snapshot explicitly preserves its text for the queued changes while leaving those changes available for topic organization. Model errors leave pending work in SQLite for retry. Original records stay outside model input. Opening a database from the previous version preserves its snapshots and schedules existing memories for topic classification.

At session start, inject the `markdown` returned by `context`. When a topic matches the task, follow its path and fetch the memory keys it lists. Use `query` if the right topic is unclear. Integrations choose when to capture and distill their sessions.

## Dream over an existing topic

With a model configured, `POST /v1/projects/{project}/topics/{key}/dream` previews a short topic synthesis from up to 20 distilled notes. For global topics use `POST /v1/topics/{key}/dream`. The response carries the base ETag and an optional `proposal`. If the model chooses to keep the current synthesis, the proposal is omitted.

To publish, send the proposal object as JSON to `PUT /v1/projects/{project}/topics/{key}/synthesis` or the global equivalent. Set `If-Match` to the preview ETag. Replies return `412` if the topic or cited evidence changed. Published syntheses appear on topic reads and are withheld when a cited note changes or is deleted. Explicit publication accepts a hand-written synthesis with evidence versions from exact memory reads, including when no model is configured.

The [memory maintenance design](docs/memory-maintenance.md) describes the current manual pass and possible scheduling and maintenance extensions.
