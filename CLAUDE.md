# Pforte

A gate in front of local language models: one queue with priorities for
every client, models loaded on demand, a memory guard, `pforte top`. Read
the README and `docs/adr/` first.

**This repository is public,** and so is every commit in it. No names of
machines, clients, projects or people, no keys, no links to chats. What
concerns one machine belongs into `deploy/`, which is not part of it (ADR
0003).

- **Language:** English everywhere, commit messages included.
- **Go:** standard library first; the only dependencies are BurntSushi/toml
  and golang.org/x/term. Check with `gofmt -l cmd internal examples`,
  `go vet ./...`, `go test -race ./...`. Tests need no GPU and no model.
- **Privacy:** never log or show prompts, answers, IP addresses or user
  agents. Keys only as SHA-256; a new key is shown once; key files have mode
  0600. No model server runs with an option that writes requests down.
- **Ports:** 7810 for the door; the admin API is a Unix socket only.
- **Others build on it:** keep the door, `internal/api` and the settings in
  `pforte.toml` compatible. ADR 0005 says what a version may change.
- **Website:** `site/`, without a build and without anything from others.
  `site/queue.js` follows `internal/sched`; a test compares them. Numbers on
  the page and in `docs/user-journey.md` come from real runs.
- **Decisions** others would ask about get a record in `docs/adr/`.

Rules for our own machines, where they are checked out: @deploy/CLAUDE.md
