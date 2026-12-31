# ADR 0006: The priority belongs to the client

Status: accepted, 19.12.2026 (written down on 31.12.2026)

## Context

Everyone who shares a model waits at some point. Who goes first can hang on
three things: on the model, on the single request, or on who is asking.

On the model does not help here: the person and the benchmark use the same
one. On the request asks every program to be honest about itself, and most
cannot say it at all, since they only know a base URL and a key.

## Decision

- **Every client has a key, and the priority hangs on it.** The owner of the
  machine sets it; no request can raise it.
- **It is strict:** the higher number goes first, and among equals who came
  first.
- **Nobody is interrupted.** A request that runs keeps its slot to the end.
- **A client holds at most its number of slots.** So one with many requests
  leaves room even for those below it.
- **Everyone who waits can see why,** in one sentence.

## Rejected

- **Fair shares, or a priority that grows with the wait:** kinder to those
  below, but then the answer to "why am I waiting" is a formula. And a person
  at the editor would wait behind a benchmark that has waited long enough.
- **Interrupting what runs:** the model would have worked for nothing, and the
  other client would get half an answer.

## Consequences

- A client with a high priority and endless work holds everyone else up. That
  is what strict means; its number of slots is the brake.
- A program that does urgent and slow work needs two keys.
- After eleven days with thirteen clients and 15,434 requests, half of the
  requests had not waited at all, at every priority. The difference shows in
  the longest waits: one in a hundred took about 18 seconds or more at
  priority 20, and about four minutes or more at priority 5.
