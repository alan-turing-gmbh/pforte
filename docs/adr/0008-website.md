# ADR 0008: A static website that loads nothing from others

Status: accepted, 31.12.2026

## Context

A README explains the program to those who have found it. That a queue with
priorities solves the slow editor is easier to see than to read. So there is
one page that shows it, and it should not contradict what the program stands
for: nothing leaves the house.

## Decision

- **One page in this repository,** in `site/`: HTML, CSS and two scripts,
  without a build. Who changes the program changes the page in the same
  commit.
- **Nothing from others:** no fonts, scripts, counters or cookies from
  elsewhere. A content security policy on the server makes sure of it.
- **It works without scripts.** They add the moving gate, which follows the
  rules of `internal/sched`, and the copy buttons.
- **Only what is true:** measured numbers with date and setup, the limits in
  plain sight, other programs with a link to their own documentation.
- **On our own server,** under an address of the company, with its imprint and
  privacy policy.

## Rejected

- **GitHub Pages:** free and quick, but then every visitor's address goes to
  GitHub, and the page has to say so.
- **A page inside the company's website:** that one is German and speaks to
  customers. It can link here.
- **A documentation site with a generator:** more to maintain than there is to
  read.

## Consequences

- Somebody has to put a new version on the server; it does not happen by
  itself on a push.
- The comparison with other programs ages. It carries the date it was read,
  and goes when nobody has looked at it for a year. It stands in the README,
  too: whoever changes one changes both.
