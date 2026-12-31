# Security

**Please report a hole in private:** on GitHub under *Security*, *Report a
vulnerability*. You get an answer there, and the fix comes before the details.
Only the latest version gets fixes.

What the Pforte promises, and what therefore counts as a hole:

- Nobody gets to the model without a key, and nobody gets a higher priority
  than the key has.
- Keys are stored as hashes only and never appear in the log.
- Prompts, answers, IP addresses and user agents appear neither in the log nor
  in the admin API.
- Only the user of the Pforte reaches the admin socket.

What it does not promise:

- **It speaks plain HTTP.** Whoever can listen on the network reads keys and
  texts. Across a network you do not trust, put a VPN or a proxy with HTTPS in
  front.
- **Every client is trusted with the machine's time.** A key with a high
  priority can hold everyone else up; that is what priority means here.
- **The commands in `pforte.toml` run as your user.** Whoever can write that
  file can do what you can.
- **The model server keeps its own log.** Its last lines come into the log of
  the Pforte when a start fails. Do not switch on options that write requests
  down, such as `--verbose` of llama.cpp.
