# Contributing

Reports and changes are welcome, above all from machines we do not have: see
[ADR 0005](docs/adr/0005-supported-machines.md) for what nobody has tried yet.

## Reporting

Open an issue with the output of `pforte version`, the system, the card, the
model server and its version, and the lines of the log around the trouble.
The log holds no prompts and no answers; the names of your clients and models
are in it, though, and the last lines of the model server when a start fails.
Look through it before you post it, and never post a key.

Holes in the security go another way: [SECURITY.md](SECURITY.md).

## Changing something

    gofmt -l cmd internal examples
    go vet ./...
    go test -race ./...

The tests need no GPU and no model. A few habits of this repository:

- **Standard library first.** A new dependency needs a good reason.
- **Nothing about the content.** Prompts, answers, addresses and user agents
  belong neither in the log nor in `pforte top` nor in an error message.
- **Everyone who waits can see why.** A new reason to wait needs its sentence.
- **A new setting** goes into `examples/pforte.toml` with its meaning; a test
  checks that. A new command goes into the README.
- **The queue** is shown on the website by the same rules. A change in
  `internal/sched` may need one in `site/queue.js`; a test compares the two
  when node is installed.
- **A decision others would ask about** gets a record in `docs/adr/`: context,
  decision, what was rejected, consequences, one page.

What you contribute comes under the [MIT license](LICENSE), like the rest.

Talk about bigger changes in an issue before you write them. Several models in
memory at once, accounts and billing are outside of what the Pforte wants to
be.
