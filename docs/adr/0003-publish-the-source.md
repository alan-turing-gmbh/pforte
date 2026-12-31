# ADR 0003: The source is public, our machine is not

Status: accepted, 31.12.2026

## Context

The Pforte was meant to be shared from the start, and the code was kept
generic for that. The repository is not: next to the program lies the
configuration of the machine it was written for, and the history of its first
two weeks names machines, other projects and people in most of its commits.
There is no secret among it, but none of it helps a stranger either, and what
is public once stays public.

## Decision

Two repositories instead of one.

- **The public one holds the program:** source, tests, examples, documents,
  website. It starts with one commit. The reasons behind the code are in the
  decision records, not in the old history.
- **The private one holds our machine:** its models, start scripts, unit,
  installer and working rules. It is checked out inside the public one, under
  `deploy/`, and the public one ignores that directory. So every path and
  every script stays as it is.
- **The public one becomes the place of work.** Whoever changes the program
  does it there, for our own machine as well.
- **Text in the public one is English,** commit messages included. Our own
  commits carry the name and an address of the company, not of a person.
- **Versions are tags** (`v0.1.0`), so that `go install …@latest` gives a
  version somebody meant to give out. Each has an entry in `CHANGELOG.md`.

The old history stays where it is, private and complete.

## Rejected

- **Publishing the history as it is:** nobody would have read it before.
- **Rewriting the history:** every commit would need another message and other
  files, and a mistake shows only after the publication.
- **Working in private and exporting now and then:** two versions of the
  truth, and a contribution from outside has no way back.

## Consequences

- What is written in the public repository is public at once: commits,
  branches, issues. Names of machines, clients and people stay out of it.
- `git blame` ends at the first commit for everything written before.
- A change to our machine and one to the program are two commits in two
  repositories.
- Tests must pass without `deploy/`, and they do: they check the
  configurations there only when there are any.
