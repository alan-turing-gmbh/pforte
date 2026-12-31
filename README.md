# Pforte

A gate in front of local language models. Every client (an editor, an
agent, a bot, a benchmark) gets a key and a priority; the Pforte keeps one
queue for all of them, loads a model when it is asked for, stops it when
nobody needs it, and can stop it before the machine runs out of memory.
`pforte top` shows what is going on.

Try the queue in your browser, by the real rules and without installing
anything: [pforte.turing.technology](https://pforte.turing.technology)

*Pforte* is German for the gate of a monastery or a factory, with someone
in the lodge who decides who comes in and when. It has nothing to do with
[progwise/pforte](https://github.com/progwise/pforte), an identity service of
the same name.

```
 pforte 0.1.0 · 0.0.0.0:7810 · up 3h00m                                              18:42:07
 Model   ● my-model  ready for 2h00m
 Memory  RAM  ███████████████░░░░░ 91.0/121.0 GiB used · 30.0 free
         GTT  ██████████████████░░ 85.0/96.0 GiB used
         VRAM █████░░░░░░░░░░░░░░░ 0.5/2.0 GiB used
 Queue   2/2 slots busy · 1 waiting · 1 lease · 1,234 requests · 5 errors · ~45 tok/s

 RUNNING
 CLIENT         PRIO MODEL                  PATH               PHASE         TIME      IN     OUT  TOK/S
 editor           20 my-model               chat/completions   generating   12.0s       –    ~450   45.0
 bench            10 my-model               messages           prefill       3.0s       –       –      –

 WAITING  in the order they will be served
 CLIENT         PRIO KIND     MODEL                   WAITED REASON
 agent            20 request  my-model                  4.0s All 2 slots are busy (Benchmark, Editor).
```

## Why

A machine with a lot of memory holds one big model, but many programs want
it: the editor of a person, a coding agent, a chat bot, a benchmark that
measures the model. Model servers work on a few requests at once and take
the rest in order of arrival, so the editor waits behind the benchmark.

With five requests of a benchmark in line, an editor waited 22.1 seconds for
a short answer from llama-server alone, and 4.2 seconds with the Pforte in
front ([how that was measured](docs/user-journey.md#7-the-second-program-and-who-goes-first)).

What it does:

- **One queue with priorities.** Higher priority goes first, then arrival.
  A client holds at most its number of slots, so one busy client leaves
  room for the others. Requests wait instead of failing.
- **Models on demand.** The first request for a model loads it. When the
  first in line wants another model, the loaded one gets no new requests
  and is stopped once it is done with the running ones. After `idle_stop`
  without requests the model is stopped, so the memory is free for others.
  With `linger` a model stays for the client that just used it, so a chat
  does not load it anew for every message.
- **Leases.** A program can hold a model loaded (a benchmark between its
  runs, say) without taking a slot.
- **Memory.** Say with `needs_gb` how much a model takes, and the Pforte
  checks the free memory before loading: the RAM, and on AMD cards VRAM plus
  GTT, which comes out of the RAM. If the model does not fit, the requests
  wait and say why. With `guard_gb` a guard watches the free RAM and stops
  the model at once when it runs short: memory the GPU holds can neither be
  swapped nor be seen by the OOM killer, so the machine would hang. A
  request that was running then ends with a cut connection, so nobody takes
  half an answer for a whole one.
- **Shared timings.** For each client it remembers who else used the
  model when, so a benchmark can tell whether its timings were shared.
- **Privacy.** The log holds client, model, path, status, times and token
  counts: no prompts, no answers, no IP addresses, no user agents. Keys
  are stored as SHA-256 only.

The Pforte speaks the OpenAI API (`/v1/chat/completions`,
`/v1/completions`, `/v1/embeddings`, `/v1/responses`, `/v1/models`) and
the Anthropic API (`/v1/messages`, `/v1/messages/count_tokens`), and passes
both on to whatever the model server understands, streaming chunk by
chunk.

## Is it for you?

It runs on Linux. The memory check knows AMD cards and the RAM; with an
NVIDIA card the queue works, the check does not. macOS builds but nobody has
tried it, Windows does not build. [ADR 0005](docs/adr/0005-supported-machines.md)
has the table.

It keeps one model in memory at a time. If you want several at once, need no
priorities or use another system, one of the [alternatives](#alternatives)
suits you better.

## Getting started

Install it (Go 1.26.12 or newer; Go from 1.21 on fetches that by itself):

    go install github.com/alan-turing-gmbh/pforte/cmd/pforte@latest

Write `~/.config/pforte/pforte.toml`. This is enough for a model llama.cpp
serves; `pforte example` prints every setting with its meaning:

```toml
[[models]]
id = "my-model"
upstream = "http://127.0.0.1:8081"
cmd = ["llama-server", "-m", "~/models/my-model.gguf",
  "--alias", "my-model", "--port", "8081", "--jinja"]
```

Start it, and give every program a key in a second terminal:

    pforte serve
    pforte client add editor -label "Editor on my laptop" -priority 20
    pforte client add bench -priority 10 -slots 2 -key-file ~/.config/bench.key
    pforte top

`client add` shows the key once (or writes it into a file with mode 0600).
Give it to the client as its API key; the base URL is
`http://host:7810/v1` for OpenAI clients and `http://host:7810` for
Anthropic clients (`ANTHROPIC_BASE_URL`). Models are asked for by their id
or an alias.

The [user journey](docs/user-journey.md) goes the whole way: the first
answer, a second model, short memory, a crash, a start with the machine.

## Commands

| Command | |
|---|---|
| `pforte serve [-config FILE]` | run the Pforte |
| `pforte top [-interval 1s] [-once]` | watch it live; `q` quits, `p` pauses |
| `pforte status [-json]` | what runs right now |
| `pforte client list` | the clients |
| `pforte client add NAME [-label] [-priority] [-slots] [-key-file]` | add a client |
| `pforte client set NAME [-label] [-priority] [-slots] [-lock\|-unlock]` | change a client |
| `pforte client key NAME [-key-file]` | a new key; the old one stops working |
| `pforte client rm NAME` | remove a client |
| `pforte load MODEL -client NAME [-hold 1h]` | load a model and hold it |
| `pforte unload` | stop the model unless someone uses it |
| `pforte example` | print an example configuration |
| `pforte version` | the version |

`top`, `status`, `client`, `load` and `unload` talk to the admin socket of a
running Pforte. To watch it from another machine: `ssh -t host pforte top`.

## Configuration

`pforte example` (the file [`examples/pforte.toml`](examples/pforte.toml))
explains every setting. The file is read at the start; after a change start
the Pforte again. A model is either a server the Pforte runs itself (`cmd`,
its process ends with the Pforte) or one started in the background (`start`
and `stop`, a container say; it keeps running across a restart of the Pforte,
which adopts it). [`examples/llama.sh`](examples/llama.sh) runs llama.cpp that
way, without network. `upstream` is the base URL of the server, on TCP or as
`unix:///path/server.sock`. `slots` is how many requests it works on at once,
`needs_gb` how much memory it takes when loaded: measure it once.

[`examples/pforte.service`](examples/pforte.service) is a systemd user unit.

The Pforte speaks plain HTTP. Across a network you do not trust, put a VPN or
a proxy with HTTPS in front; [SECURITY.md](SECURITY.md) says what it promises
and what not.

## The queue

1. Requests are served by priority (higher first), then by arrival.
2. A client holds at most its `slots` (max parallel requests) at once.
3. A request waits at most `queue_timeout` (10 minutes); a client may ask
   for longer with `X-Pforte-Max-Wait: <seconds>`, up to
   `max_queue_timeout`. Then it gets a 503.
4. When the first in line wants a model that is not loaded, nobody gets a
   new slot until the running requests are done; then the model is
   switched. Leases of the loaded model do not hold up the switch.
5. A model with `linger = "3m"` waits three minutes after a request for the
   next one of the same client before it makes room for another model. That
   client overtakes meanwhile, nobody else does. A client with a higher
   priority does not wait for it, the others at most half of
   `queue_timeout`, counted from their arrival, and for the answer that is
   running then.
6. While a model loads or waits for memory, everyone waits; `pforte top`
   shows why, and a 503 after the wait names the missing memory.
7. A model server that dies while it starts gets one more try. When a model
   cannot be loaded, every request waiting for it gets a 503 that says why
   in one line; what the server wrote last is in the log.

Answers carry `X-Pforte-Queue-Ms` (time waited for the slot) and
`X-Pforte-Model` (the model id). Token counts come from the answers: from the
`usage` a client asks for, or from the timings llama.cpp adds by itself.

## Admin API

On the Unix socket `$XDG_RUNTIME_DIR/pforte/admin.sock` (mode 0600, only
for the user of the Pforte), JSON:

| | |
|---|---|
| `GET /v1/status` | model, memory, running, waiting, leases, clients, latest requests |
| `GET /v1/models` | the configured models with their commands and config hashes |
| `GET /v1/clients`, `POST /v1/clients`, `PATCH /v1/clients/{name}`, `POST /v1/clients/{name}/key`, `DELETE /v1/clients/{name}` | the clients |
| `POST /v1/leases` `{"client","model","ttl_seconds"}`, `GET /v1/leases/{id}`, `DELETE /v1/leases/{id}` | hold a model loaded; a lease ends when nobody asks for it within its time to live (2 minutes) |
| `GET /v1/activity?since=<RFC 3339>&exclude=<client>` | requests of the other clients since then |
| `POST /v1/unload` | stop the model unless it is busy (409) |

## Alternatives

Good programs solve parts of this problem, and some do what the Pforte cannot.
The Pforte is one of the small ones: one program for one machine, which loads
one model at a time and serves its clients in a strict order. What follows
comes from their own documentation, read on 31 December 2026.

- **More slots.** The simplest way needs no other program: with
  `--parallel 4`,
  [llama.cpp](https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md#using-multiple-models)
  works on four requests at once. They share the speed of the machine, and
  whoever comes fifth waits in order of arrival. *Enough if your machine is
  fast and nobody minds a short wait.*
- **[Ollama](https://docs.ollama.com/faq),
  [LM Studio](https://lmstudio.ai/docs/developer/core/ttl-and-auto-evict),
  [Lemonade](https://lemonade-server.ai/docs/guide/configuration/multi-model/).**
  They download models, load them on demand and make room when you ask for
  another. There is no easier start. Requests wait in line, and their
  documentation names no way to let one program go first. *Take one if you are
  alone with your model, or if all your programs matter the same.*
- **[LocalAI](https://localai.io/docs/).** A whole platform for a team: chat,
  images and speech, users with roles and quotas. A request can name one of
  three classes, interactive, normal or batch, and the higher goes first. When
  memory runs short it can unload idle models; one that is answering stays.
  *Take it if you want more than a gate.*
- **[llama-swap](https://github.com/mostlygeek/llama-swap).** Starts and stops
  any model server, keeps several models in memory if you allow it, has a web
  interface and runs on macOS and Windows, too. Its priorities belong to
  models, not to clients. Beyond a limit for each model it turns requests away
  instead of letting them wait. *Take it if you switch between many models.*
- **[AttoRouter](https://github.com/PhantomPhoton/AttoRouter),
  [slotpin](https://github.com/headbouyJB/slotpin),
  [gpu-queue](https://github.com/amih/gpu-queue).** The closest relatives,
  small gates with priorities. AttoRouter goes by the key of the client, as
  the Pforte does, spreads requests over several machines and has a web page;
  it never loads a model itself. slotpin goes by patterns in the text of a
  request and works with llama.cpp and Gufo. gpu-queue shares one NVIDIA card
  between Ollama, ComfyUI and other programs. *Take one if something else
  loads your models, or if you make pictures on the same card.*
- **[ollamaMQ](https://github.com/Chleba/ollamaMQ),
  [ProxyLM.GO](https://github.com/MaxWD/ProxyLM.GO).** Queues in front of
  servers that already run, on several machines if you like. ollamaMQ gives
  every user a fair share and lets one you pick go first; it knows them by the
  name their program sends. ProxyLM.GO finishes everything for the loaded
  model before it switches. *Take one if you have several machines, or want
  fair shares instead of priorities.*
- **[LiteLLM](https://docs.litellm.ai/docs/scheduler).** One address for more
  than a hundred providers, with keys, budgets and a dashboard. Its queue with
  priorities is a beta, and each request sets its own priority. For keys there
  are [reserved shares](https://docs.litellm.ai/docs/proxy/dynamic_rate_limit)
  of a rate limit, in the paid edition. It does not start model servers. *Take
  it if you also pay for models in the cloud.*
- **[vLLM](https://docs.vllm.ai/en/latest/serving/online_serving/openai_compatible_server/),
  [SGLang](https://docs.sglang.io/docs/advanced_features/server_arguments).**
  Engines for many users on strong graphics cards. Both can sort requests by a
  priority that the request brings along. SGLang can even interrupt a running
  answer for a more urgent one, which the Pforte does not. One server holds
  one model. *Take one if a single model serves a whole company. For clusters
  with Kubernetes there is [llm-d](https://llm-d.ai/), with priorities and
  fair shares.*
- **[HAProxy](https://docs.haproxy.org/3.2/configuration.html).** The classic
  proxy limits how many requests reach a server at once and can sort the
  waiting ones by class. That is a queue with priorities, but it knows nothing
  about models: which one is loaded and which one fits into memory. *Enough if
  one model stays loaded for good and you know HAProxy.*

| | Who goes first | When all are busy | Loads models | When memory is short | Keys |
|---|---|---|---|---|---|
| **Pforte** | the client with the higher priority | requests wait, ten minutes unless you change it | on demand, one at a time | loading waits; a guard can stop the model | one for each client, with its priority |
| llama.cpp | first come, first served, as we measured | requests wait | on demand in router mode, up to four | unloads idle models, if you set a margin; loads in any case | several |
| Ollama | first come, first served | requests wait, up to 512 of them | on demand, several if they fit | requests wait until idle models are unloaded | none for the local API |
| LM Studio | not described | requests wait | on demand, one at a time unless you change it | guardrails decide whether a model loads | several, with rights |
| Lemonade | not described | requests wait | on demand, one of each kind unless you change it | unloads idle models, if you switch that on | one for all |
| LocalAI | the request of the higher class | requests wait, or error 429 beyond a limit you set | on demand, several | unloads idle models, if you switch that on | for each user, with quotas |
| llama-swap | the model with the higher priority | requests wait while a model loads; beyond a limit: error 429 | on demand, several if you allow it | you declare the sizes, nothing is measured | several, with rights |
| AttoRouter | the client with the higher priority | requests wait, up to 200 of them | leaves that to the servers | leaves that to the servers | one for each client, with its priority |
| slotpin | the request your rules put first, if you switch that on; who waits moves up | requests wait, ten minutes unless you change it | leaves that to the server | leaves that to the server | none |
| gpu-queue | the program with the higher priority; who waits moves up | requests wait | leaves that to Ollama and ComfyUI | has the last program free the card first | none, a name in the address instead |
| ollamaMQ | a user you pick, then whoever used it least lately | requests wait, up to 100 for each user | leaves that to the servers | leaves that to the servers | one for all |
| ProxyLM.GO | requests for the loaded model | requests wait | leaves that to the servers | leaves that to the servers | one for each client |
| LiteLLM | the request with the higher priority (beta) | requests wait | leaves that to the servers | leaves that to the servers | for each user, with budgets |
| vLLM | the request with the higher priority, if you switch that on | requests wait | one, from start to end | takes what is free when it starts | several |

## Development

    go vet ./...
    go test -race ./...

The tests need no GPU and no model: they use fake model servers and shell
scripts. [CONTRIBUTING.md](CONTRIBUTING.md) has the rest, [`docs/adr/`](docs/adr)
the decisions with their reasons, [CHANGELOG.md](CHANGELOG.md) what changed,
and `site/` the website.

## License

[MIT](LICENSE). The fonts of the website are under the SIL Open Font License,
see [`site/fonts/`](site/fonts).
