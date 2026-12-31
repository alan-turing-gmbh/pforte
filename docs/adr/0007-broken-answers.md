# ADR 0007: An answer that breaks off ends with a cut connection

Status: accepted, 29.12.2026 (written down on 31.12.2026)

## Context

A model server can die while it answers. The guard stops it on purpose when
the memory runs short. By then the client has the status 200 and the first
half of the text.

At first the Pforte treated the end of the server's answer as the end of the
answer. The client got half a text with a proper ending and took it for a
whole one. For a chat that is odd; for an agent that writes the text into a
file it is damage.

## Decision

When the server's answer ends too early, the Pforte cuts the connection to the
client without the ending that HTTP asks for. In the log the request has the
status 502, and the model is checked before the next one.

## Rejected

- **An error inside the stream:** OpenAI and Anthropic clients each expect
  another form, many ignore what they do not know, and an answer without
  streaming has no place for it.
- **Asking again on the client's behalf:** the client has shown the first half
  already, and the second try writes another text.

## Consequences

- Every client notices: `curl` ends with the error 18, the usual libraries
  report a connection error.
- Libraries that try again by themselves come back as a new request and queue
  again. That is right: the model has to be loaded first.
- It needs a server that sends its answer with a length or in chunks. Without
  either, the end of the connection is the end of the answer, and nobody can
  tell the difference.
