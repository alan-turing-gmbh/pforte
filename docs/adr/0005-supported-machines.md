# ADR 0005: Which machines are supported, and what version 0 promises

Status: accepted, 31.12.2026

## Context

The Pforte runs every day on one kind of machine: Linux with an AMD APU and
unified memory. Go builds it for many more, and the README sounded as if it
were at home there too. Whoever loses an evening on a machine nobody ever
tried does not come back.

## Decision

Three words, and each means the same everywhere:

- **supported:** it runs there for us, and a fault there is a bug,
- **should work:** it builds, nothing we know speaks against it, nobody has
  tried it; reports are welcome,
- **does not work.**

| Machine | | Memory check and guard |
|---|---|---|
| Linux, AMD card or APU (amdgpu) | supported | VRAM, GTT and RAM |
| Linux, model on the CPU | supported | RAM |
| Linux, NVIDIA or Intel card | should work | RAM only, not the card: leave `needs_gb` out |
| Linux on ARM with unified memory | should work | RAM |
| macOS, FreeBSD | should work with `probe = "none"` | none |
| Windows | does not work: signals and process groups are missing | |

Model servers: llama.cpp and Gufo are in use. Any other works that speaks the
OpenAI or the Anthropic API over HTTP and answers a path with 200 once it is
ready.

Until version 1.0:

- The keys in `pforte.toml`, the headers `X-Pforte-*`, the commands and the
  admin API stay as they are if possible. When one has to change, the version
  in the middle goes up, and `CHANGELOG.md` says what to do.
- Only the latest version gets fixes, security fixes too.
- It comes as source, through `go install`. Binaries follow when somebody
  needs them.

## Consequences

- Most people with a graphics card have one from NVIDIA. For them the queue
  works, but not the check of the memory. Reading it through `nvidia-smi` is
  the most useful thing to add next.
- A machine moves up in the table when somebody runs it there and says so.
