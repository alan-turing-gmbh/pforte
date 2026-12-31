# ADR 0002: A model lingers for the chat that uses it

Status: accepted, 30.12.2026

## Context

Only one model fits into the memory of our machine at a time. Somebody chats
with a big model while other clients keep asking for another one. By the
rules of ADR 0001 the model is switched as soon as another one is first in
line, so with every message of the chat the Pforte loaded two models: 34
loads in less than two hours of one evening, and of the last 25 messages 14
waited more than 30 seconds. The model of the chat, with 128 billion
parameters, takes 75 to 85 seconds to load.

## Decision

A model can have a `linger` time. After a request it stays loaded that long
for the next request of the same client, which overtakes the others.

- **Clients with a higher priority do not wait for it.** Priorities stay the
  way to say who matters more.
- **Nobody waits for it longer than half of `queue_timeout`,** counted from
  the arrival, plus the answer that is running then. So there is time left
  to load the other model before the request would get a 503. In a
  simulation of a chat beside a busy client five minutes gave no 503, seven
  gave some.
- **It ends when the same client asks for another model:** the chat has
  moved on, and the first in line gets its model.
- **Off by default,** and set per model: the model everybody uses needs none.

## Consequences

- The chat waits for its model now and then instead of with every message.
  In the simulation of a chat with that model beside short requests of another
  client its median wait fell from 82 seconds to none.
- The others pay for it: their median wait rose from 164 seconds to 322, and
  beside a chat with a fast model from 22 to 322. A client that must not
  wait gets a higher priority.
- Two people behind one client (one Open WebUI) end each other's lingering
  when they use different models.
