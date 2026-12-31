# User journey: from the first look to every day

The way of someone who has never seen the Pforte: what they want to know at
each station, what they do, what they see, and why it is like that. The last
part lists where it still pinches.

You have one machine with one good model. Your editor asks it, a chat in the
browser asks it, and at night a benchmark sends it a few hundred questions.
Until now the editor waits behind the benchmark, and when somebody starts a
second model, the machine freezes.

Everything here was walked through on 31.12.2026 in empty containers, after
the installation without network: llama.cpp b13119 on four CPU cores,
`my-model` is Qwen3 0.6B (Q4_0), `small-model` SmolLM2 135M (Q8_0). The
outputs are real; only the keys are left out. Your models are bigger, so
loading and answering takes longer.

## 1. Is it for me?

**You ask:** does this solve my problem, or do I have it at all?

**You do:** read the top of the README. You need the Pforte when more than
one program uses the same local model and some of them matter more. One person
with one chat does not need it.

**You should know before you start:** it runs on Linux, keeps one model in
memory at a time, and measures the free memory of AMD cards and the RAM, not
of NVIDIA cards. [ADR 0005](adr/0005-supported-machines.md) says what works
where.

## 2. Install it

**You do:**

    go install github.com/alan-turing-gmbh/pforte/cmd/pforte@latest

A quarter of a minute later `~/go/bin/pforte` is there: one file, no service,
no database. An older Go first fetches the version it needs, which takes longer.
If the shell does not find `pforte`, `~/go/bin` is missing in your `PATH`.

## 3. The first start

**You do:** `pforte serve`, to see what happens.

    pforte: no configuration at /home/you/.config/pforte/pforte.toml; `pforte example` prints one to start from

**Why:** there is no sensible default for a model it does not know. The
example comes out of the program itself, so it fits the version you have, and
explains every setting.

## 4. Name your model

**You ask:** what does it need to know about my model?

**You do:** write `~/.config/pforte/pforte.toml`. The shortest one that works
holds the command that starts your model today:

```toml
[[models]]
id = "my-model"
name = "My Model"
upstream = "http://127.0.0.1:8081"
cmd = ["llama-server", "-m", "~/models/my-model.gguf",
  "--alias", "my-model", "--port", "8081", "--jinja"]
```

Then stop your own server, and `pforte serve`:

    level=INFO msg="pforte started" version=0.1.0 listen=127.0.0.1:7810 admin=/home/you/.local/share/pforte/admin.sock models=1

**What can go wrong:**

- A setting is misspelt: `unknown settings: idel_stop`, and it does not start.
  It never ignores a line you wrote.
- Your own server still runs on the port. The first question then gets
  `My Model did not start: another server already answers at
  http://127.0.0.1:8081; stop that one or give the model another address`.

## 5. A key for every program

**You ask:** why keys, when everything runs at home?

**You do:** in a second terminal

    $ pforte client add editor -label "Editor on my laptop" -priority 20
    Key of editor (shown only now):
    pf_…

**Why:** the key is how the Pforte tells who is asking. The priority hangs on
it, and the name appears in `pforte top`. It is shown once, since only its
hash is stored; `pforte client key editor` makes a new one, and the old one
stops working. With `-key-file` the key goes into a file nobody else can read
and never appears on the screen.

## 6. The first question

**You do:** enter the key in the editor, with `http://127.0.0.1:7810/v1` as
the address (programs with the Anthropic API: `http://127.0.0.1:7810`). Or
try it by hand:

    KEY=$(pforte client add me)
    curl -i http://127.0.0.1:7810/v1/chat/completions \
      -H "Authorization: Bearer $KEY" \
      -d '{"model": "my-model", "messages": [{"role": "user", "content": "Say hello."}]}'

**You see:** the answer of your model, after 1.6 seconds here. One of them was
the loading, and the answer says so: `X-Pforte-Queue-Ms: 1002`. The next
answer comes at once.

**What can go wrong:**

- A big model loads for a minute, and the program gives up before. The Pforte
  goes on loading, so the second try is answered. A program that lets you set
  its timeout wants more than the model needs to load.
- `Unknown model "gpt-4" (Pforte); available: my-model, small-model.`: the
  name in the program is not one of yours. Correct it there, or add
  `aliases = ["gpt-4"]` to the model.
- `Missing or unknown key (Pforte).`: a typing error, or the client is locked.

## 7. The second program, and who goes first

**You ask:** does it do what I came for?

**You do:** give the benchmark a key with a lower priority, let it run, and ask
something in the editor.

    pforte client add bench -label "Nightly benchmark" -priority 10

**You see:** the editor goes in after the request that is running, ahead of
everything the benchmark still has in line. With five requests in line, the
editor had its answer after 4.2 seconds; with llama-server alone it was 22.1.
The six answers took 22 to 23 seconds in total either way. (One slot, 200
tokens for each answer to the benchmark and 60 for the editor, the middle one
of three runs.)

**Why it does not interrupt:** a request that runs keeps its slot. Stopping it
would throw away work the benchmark has to ask for again.

**What to watch:** priority is strict. A program with a high priority and
endless work leaves nothing for the others. Give it less, or fewer `-slots`
than the model has. ([ADR 0006](adr/0006-priority-per-client.md))

## 8. See what is going on

**You ask:** why is it slow right now, and who is it?

**You do:** `pforte top`, from another machine `ssh -t host pforte top`.

     Model   ● my-model  ready for 2.1s
     Memory  RAM  ██████████████████░░ 110.0/121.2 GiB used · 11.2 free
     Queue   1/1 slots busy · 3 waiting · 0 leases · 1 requests · 0 errors · ~46 tok/s

     RUNNING
     CLIENT         PRIO MODEL                  PATH               PHASE         TIME      IN     OUT  TOK/S
     bench            10 my-model               chat/completions   generating    1.5s       –     ~64   46.0

     WAITING  in the order they will be served
     CLIENT         PRIO KIND     MODEL                   WAITED REASON
     editor           20 request  my-model                  0.3s The only slot is busy (Nightly benchmark).
     bench            10 request  my-model                  1.4s Nightly benchmark already uses its 1 slot.

**Why:** a queue nobody can look into feels like a program that hangs. So
everyone who waits has a reason, in a sentence. Prompts and answers are not
here and not in the log.

## 9. A second model

**You ask:** can the chat have a model of its own?

**You do:** a second `[[models]]` with another `id` and another port, then
start the Pforte again; it reads the file only at the start.

**You see:** the chat asks for `small-model`, the running answers finish, the
models change places. Here that took a second each way, with big models it is
a minute or two, and everyone waits meanwhile. When editor and chat take
turns, that happens with every message.

**What helps:** `linger = "3m"` at the model of the chat. It stays that long
for the next message of the same chat, and the others wait: `My Model stays
loaded for Chat in the browser until …`. A client with a higher priority does
not wait for it. ([ADR 0002](adr/0002-linger.md))

## 10. When the memory is short

**You ask:** what if a model does not fit, or something else takes the memory?

**You do:** load the model once, read in `pforte top` how much it takes, and
write that down as `needs_gb`. From then on the Pforte looks before it loads.

**You see:** what does not fit waits until it does. `pforte top` says why, and
a client whose time is up hears it too:

    No free slot at the Pforte after 2s. Not enough memory free for Big Model: it needs about 90.0 GiB plus 2.0 GiB reserve, 7.3 GiB are free (…).

That is before the loading. For afterwards there is a guard, off until you set
`guard_gb`: when the free RAM falls below it, the model is stopped before the
machine freezes, and `pforte top` keeps the reason: `Guard stopped my-model at
02:00:30: only 12.2 GiB RAM were free` (the limit was set high to provoke it).
The next request loads the model again. With unified memory you want the guard.

**On a small machine** the reserve of 8 GiB is too much: set `ram_reserve_gb`
lower, and the guard below it.

## 11. When something breaks

| What happens | What the program gets | What you do |
|---|---|---|
| The model does not start | after a second try a 503: `my-model did not get ready: the server exited (more in the log of the Pforte)` | read the last lines of the server in the log |
| The model server dies while it answers | the connection breaks off, so nobody takes half an answer for a whole one ([ADR 0007](adr/0007-broken-answers.md)) | nothing: the next request loads the model again, here in 1.0 seconds |
| The wait takes too long | a 503 after `queue_timeout`, ten minutes | a program that can wait asks for more with `X-Pforte-Max-Wait: 3600` |
| The Pforte restarts | running requests break off, new ones are refused for a moment | keep a model in a container (`start` and `stop`) to have it survive |

## 12. Every day

**You ask:** how do I stop thinking about it?

**You do:** let systemd run it, with [`examples/pforte.service`](../examples/pforte.service):

    mkdir -p ~/.config/systemd/user
    cp examples/pforte.service ~/.config/systemd/user/
    systemctl --user enable --now pforte
    loginctl enable-linger

From now on it starts with the machine. After half an hour without a question
the model leaves the memory by itself; `pforte unload` does it now.

**To update:** `go install …@latest`, then `systemctl --user restart pforte`.
Before version 1.0 read the [changelog](../CHANGELOG.md) first.

**To leave:** `systemctl --user disable --now pforte`, then delete
`~/go/bin/pforte`, `~/.config/pforte` and `~/.local/share/pforte`. There is
nothing else.

## Where it still pinches

| At | What | Until then |
|---|---|---|
| 1 | NVIDIA cards are not measured, macOS is untested, Windows does not build | `probe = "none"`, and tell us what you find |
| 1 | One model in memory at a time, even if two would fit | a small model for embeddings can run beside the Pforte, outside of it |
| 2 | No ready-made binaries, you need Go | – |
| 4 | A change of the configuration needs a restart, which cuts off running answers | restart when `pforte top` shows nobody |
| 4 | A Pforte that is killed (`kill -9`) leaves the server of a `cmd` model behind | the next request says so; under systemd the server ends with it |
| 6 | Plain HTTP only | a proxy with HTTPS or a VPN in front |
| 10 | `needs_gb` has to be measured by hand | `pforte top` shows the difference |
