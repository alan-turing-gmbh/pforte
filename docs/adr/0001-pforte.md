# ADR 0001: The Pforte as a program of its own

Status: accepted, 19.12.2026

## Context

One machine with unified memory (AMD Strix Halo, 128 GB, of which the GPU may
take 96 GiB) serves one big model to several clients: an editor on a laptop,
an agent, and a benchmark that measures local models as coding agents. The
model server works on two requests at once. Until now the queue lived inside
the benchmark: priorities, slots per client, loading on demand, an idle stop,
leases and a memory guard, plus a door for the other clients.

That worked, but it tied every client to the benchmark: a new version of the
benchmark closed the door, its database held the keys, and the queue could
not be shared with others who have the same problem.

## Decision

The queue becomes a program of its own, `pforte`, in Go:

- **One binary.** `pforte serve` runs it; `pforte top` watches it like
  top; `pforte client …` manages the clients. Go for a single static
  binary, a good HTTP proxy in the standard library and two dependencies
  (TOML, terminal).
- **A configuration file and a state directory instead of a database.**
  `pforte.toml` holds the models and the memory settings; `clients.json`
  the clients with the SHA-256 of their keys; `loaded.json` what runs.
- **Generic model servers.** A model is a server the Pforte runs itself
  (`cmd`) or one it starts and stops with commands (`start`, `stop`,
  optionally `alive` and `logs`); the upstream is a URL on TCP or a Unix
  socket. A container without network is one such pair of commands
  (`examples/llama.sh`).
- **The same rules as before:** strict priority, then arrival; at most
  `max_parallel` slots per client; a switch of models only once the loaded
  one is drained; leases hold a model without a slot; the idle stop; the
  wait for free memory (VRAM plus GTT, bounded by the free RAM beyond a
  reserve); the guard that stops the model when the free RAM falls below
  `guard_gb`; a model still running after a restart is adopted and checked
  before its next use.
- **Admin API on a Unix socket** (mode 0600) for the status, the clients,
  leases (with a time to live, so a lease of a dead program ends) and the
  activity of the other clients. No admin access over the network; to watch
  from elsewhere: `ssh -t host pforte top`.
- **The door tells the queue time** (`X-Pforte-Queue-Ms`), so a client
  that measures (the benchmark) can take it out of its timings; a client
  may wait longer than the default with `X-Pforte-Max-Wait`.
- **Nothing of the content in logs or status:** client, model, path,
  status, times, token counts. The HTTP server's own error log has its
  addresses removed.

## Consequences

- The benchmark is a client like the others with a key of its own and a low
  priority; it takes leases before its runs and asks the activity endpoint
  whether others used the model during an attempt.
- A model server in a container needs no TCP port: a Unix socket is enough,
  and only the user of the Pforte can reach it.
- A restart of the Pforte cuts running requests, but keeps a model loaded
  that runs in the background (`start`, `stop`).
- Priorities are strict: a client with a high priority and a lot of work
  holds the others up. That is wanted (a person at the editor goes before a
  benchmark), but worth watching in `pforte top`.
