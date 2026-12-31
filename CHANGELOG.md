# Changelog

What changes for those who run the Pforte. Versions before 1.0 may break
something; it then says here what to do.

## 0.1.0, 2026-12-31

The first public version.

- One queue for all clients: strict priority, then arrival, slots for each
  client, leases, a longer wait on request.
- Models on demand: loaded with the first question, switched when the first in
  line wants another one, stopped after `idle_stop`; `linger` keeps a model for
  the chat that uses it.
- Check of the memory before loading and a guard for the RAM, on Linux, with
  AMD cards or without a card.
- OpenAI and Anthropic API, streamed or not.
- `pforte top`, `status`, `client`, `load`, `unload`, `example`.
