# Contributing

## Commits and pull requests

- Conventional Commits: `feat(router): ...`, `fix(sse): ...`, `docs(adr): ...`, `chore(ci): ...`.
- One logical change per pull request.
- Do not commit secrets. `.env` is ignored; `.env.example` holds placeholders only.
- Line endings are LF (see `.gitattributes`).

### Pull request checklist

- [ ] `go build ./...`, `go vet ./...`, `go test -race ./...` pass
- [ ] `golangci-lint run` reports 0 issues
- [ ] No API key, prompt text or message content in logs, spans or metric labels
- [ ] Error branches have tests (each 4xx/5xx code, before-first-byte and mid-stream failures)
- [ ] OWNER-CORE paths below are changed only by the owner (or AI test files, as stated)
- [ ] An ADR exists for every decision that is hard to reverse

## Who writes what (OWNER-CORE)

Owner-core code is written by the owner. AI writes the ports, the tests first
and the review. Each owner-core task ends with an ADR in `docs/adr/`.

| Component            | Path                                                   | Owner writes | AI writes                      |
| -------------------- | ------------------------------------------------------ | ------------ | ------------------------------ |
| Router               | `src/contexts/llm_gateway/internal/router/`            | yes (M1)     | port, skipped tests, review    |
| Circuit breaker      | `src/contexts/llm_gateway/internal/breaker/`           | yes (M1)     | port, skipped tests, review    |
| Rate limiter (Lua)   | `src/contexts/llm_gateway/internal/limiter/`           | yes (M2)     | port, noop, tests              |
| Request lifecycle    | `src/contexts/llm_gateway/internal/lifecycle/`         | yes (M3)     | port, noop, tests              |
| Outbox relay         | `src/contexts/billing/internal/outbox/`                | yes (M3)     | tests                          |
| Ledger consumer      | `src/contexts/billing/internal/ledger/`                | yes (M3)     | tests                          |

## Architecture rules

- `ports/` is the public contract of a context; `internal/` is private.
  Go enforces this: code outside `src/contexts/<context>/` cannot import its `internal/`.
- `context.Context` is the first parameter. No package-level mutable state.
- Typed errors, wrapped with `%w`.
- Features that arrive later (limiter, start records, cache) are behind
  `*.impl` config keys and default to `noop`, so earlier milestones keep working.
