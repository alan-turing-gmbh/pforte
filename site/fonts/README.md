# Fonts

Cut down to the characters the page uses, so it loads fast. Both come from
[google/fonts](https://github.com/google/fonts) and are under the SIL Open
Font License; its text lies beside them.

| File | Made from | Changed |
|---|---|---|
| `schibsted-grotesk.woff2` | Schibsted Grotesk, all weights | fewer characters |
| `pforte-mono.woff2`, `pforte-mono-600.woff2` | IBM Plex Mono, regular and semibold | fewer characters, and another name: the license reserves "Plex" for the original |

A character that is not in there appears in a font of the reader. To add one,
cut the original again with `python3 -m fontTools.subset`, option
`--unicodes`, and give the result the name of the file here.
