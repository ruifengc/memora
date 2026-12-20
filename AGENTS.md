# Working on Memora

Memora is a single user's shared memory service for multiple clients. Keep integrations thin. Host-specific hooks, prompts and session capture belong in the client repository. Keep the service runnable with SQLite alone.

- Start with README.md and openapi.yaml. Keep the default API small. Inspection and maintenance are opt-in with -dev and documented in openapi.dev.yaml. Keep HTTP changes and executable examples in sync. docs/memory-maintenance.md also describes future work.
- Keep startup context small. Follow topic links before searching and preserve access to evidence. Keep originals out of model inputs, search results and startup context.
- Treat model output as a proposal. Validate scope, candidate membership, versions and references in Go. Never hold a database transaction open during inference. Preserve idempotent replay and atomic publication.
- Explicit project scope constrains Remember writes. Personal scope is the empty string. Omitted scope allows automatic routing. Cross-project links are supported.
- Use one optional model per instance for all clients and tasks. Client installers can seed missing service settings once. Keep credentials out of the HTTP API and preserve existing configuration.
- Preserve the model-free API, legacy environment configuration and existing databases. Test migrations with temporary databases. Avoid modifying a user's running service or data during tests.
- Run gofmt on edited Go files, go test -count=1 ./..., go test -race ./..., go vet ./... and CGO_ENABLED=0 go build -o /tmp/memora-check ./cmd/memora. Use local fixture providers for model tests. Live model tests are opt-in.
