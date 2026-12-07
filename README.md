# Memora

Memora shares project knowledge and personal preferences across one user's agents. Each new conversation can read a short startup context. Later, an agent can search distilled memories and open linked originals when it needs evidence.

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
| `GET /v1/context?project={project}` | Read the published global and selected project snapshots in one request. Each snapshot holds up to 2,400 UTF-8 bytes of Markdown. Absent snapshots are omitted. |
| `GET /v1/context/global`, `GET /v1/context/projects/{project}` | Read an individual snapshot and its ETag. |
| `PUT /v1/context/global`, `PUT /v1/context/projects/{project}` | Replace a snapshot with `text` and optional same-scope `references`. |
| `PUT /v1/memories/{key}`, `PUT /v1/projects/{project}/memories/{key}` | Create or fully replace a global or project memory. The latest value becomes searchable on commit. |
| `GET /v1/memories/{key}`, `GET /v1/projects/{project}/memories/{key}` | Read the distilled text and metadata. Append `/original` for the optional original as plain text. |
| `DELETE /v1/memories/{key}`, `DELETE /v1/projects/{project}/memories/{key}` | Delete a memory and remove it from search. Snapshots explicitly citing it are withheld until republished. |
| `POST /v1/query` | Return bounded excerpts. Set `project` to search one project or to `""` for global entries. Omit it to search everything. Omit `query` to browse recent items. |

The key and project are stable identifiers chosen by the integration. Use the same project ID in each agent. Write operations accept the returned ETag as `If-Match`, or `If-None-Match: *` to create only. A stale condition returns `412`. Memory writes replace the whole record, including the optional original.

Search indexes titles and distilled text. It accepts a keyword or a sentence up to 512 UTF-8 bytes. Sentence search ranks overlapping text and supports Chinese without spaces. Originals stay outside search and startup context. See [OpenAPI](openapi.yaml) for the JSON contract.

## Optional AI refresh

Set `MEMORA_LLM_BASE_URL` (for example, an OpenAI-compatible endpoint ending in `/v1`), `MEMORA_LLM_MODEL`, and `MEMORA_LLM_API_KEY` when the endpoint requires authentication. To enable Aether's Tencent session routing, set `MEMORA_LLM_PROVIDER=tencent`.

The embedded Aether Go worker batches nearby changes and reviews the current snapshot and up to 24 recent distilled memories for that scope. It can keep the current snapshot or propose a replacement. Memora checks the byte budget, evidence keys and versions before publishing. A manual context publication supersedes work queued for that scope at the time it commits. Model errors leave pending work in SQLite for retry. Model credentials are read at startup, and original records never enter this worker's model input.

Integrations call `context` when a conversation starts, then use `query` and exact reads as needed. They choose how to capture and distill their sessions.
