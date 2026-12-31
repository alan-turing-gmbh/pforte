# ADR 0004: MIT license

Status: accepted, 31.12.2026

## Context

Without a license nobody may use, change or pass on the program, even if the
source is public. The Pforte is a tool that sits between other tools. It is
worth most when many people run it, in companies too, and report what breaks.

What it stands on allows every choice: BurntSushi/toml is under the MIT
license, golang.org/x/term and golang.org/x/sys are under the 3-clause BSD
license. The programs around it, llama.cpp, llama-swap and Ollama, are under
the MIT license.

## Decision

The MIT license, copyright Alan Turing GmbH.

- **Contributions** come under the same license. No separate agreement to
  sign.
- **The fonts** of the website keep their own license, the SIL Open Font
  License; the texts lie beside them.
- **The name** is not part of it: a changed version may say that it comes from
  the Pforte, but should not pass for it.

## Rejected

- **Apache-2.0:** adds a patent grant, and with it more text and duties for
  whoever passes it on. We know of no patent that would make it matter.
- **AGPL-3.0:** would oblige those who offer a changed version over a network
  to publish it. That protects a service, not a tool for the machine under
  the desk, and many companies do not allow it in the house.

## Consequences

- Others may sell it or build it into closed products. That is fine.
- A version once given out keeps its license; a later change concerns only
  later versions.
- Ready-made binaries would have to carry the license texts of the libraries
  inside. With `go install` nobody passes on a binary.
