# Font licences

All three families are under the SIL Open Font License 1.1 (https://openfontlicense.org).
Files come from Fontsource 5.2.6 (latin subset), cut down further with fonttools to what
the pages draw, each checked to render pixel for pixel as the Fontsource file did at the
sizes and weights in use:

- `inter.woff2`: the weight axis starts at 400 (nothing uses less; the top master stays,
  so weights 400 to 900 draw exactly as before), and the off-by-default `frac`, `numr`,
  `dnom` and `pnum` features go (`tnum` stays: the site uses tabular figures).
- `alfa-slab-one.woff2`: uppercase `A–Z`, digits `0–9`, common punctuation, and the
  lowercase reference letters FreeType's auto-hinter measures the font by (`fijkdbh`,
  `xzroesc`, `pqgjy`; uppercase `THEZOCQSLU` are already in `A–Z`), with kerning and
  hinting kept. Covers the `MIXTAPE` wordmark and uppercase slab page masthead headers
  (decision 0105). `crates/mixtape-web/tests/wordmark.rs` keeps every wordmark `MIXTAPE`.
- `ibm-plex-mono-*.woff2`: hinting kept; only the off-by-default fraction features go.

None keeps glyph names. The recipe, with fonttools 4 (`pip install fonttools[woff]`):

```
fonttools varLib.instancer inter.woff2 wght=400:900 -o inter-400-900.ttf
pyftsubset inter-400-900.ttf --unicodes='*' --layout-features=calt,ccmp,locl,kern,mark,mkmk,tnum --no-glyph-names --hinting --flavor=woff2 --output-file=inter.woff2
pyftsubset alfa-slab-one.woff2 --text="ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 .,:/-&'\"·()_+?!#@[]~–—’fijkdbhxzroescpqgjy" --layout-features=kern --no-glyph-names --hinting --flavor=woff2 --output-file=alfa-slab-one.woff2
pyftsubset ibm-plex-mono-400.woff2 --unicodes='*' --layout-features=ccmp,mark --no-glyph-names --hinting --flavor=woff2 --output-file=ibm-plex-mono-400.woff2
```

| File | Family | Copyright |
|---|---|---|
| `inter.woff2` | Inter (variable, wght 400–900) | The Inter Project Authors |
| `alfa-slab-one.woff2` | Alfa Slab One (uppercase `A–Z`, digits, punctuation, hinting reference letters) | JM Solé |
| `ibm-plex-mono-*.woff2` | IBM Plex Mono | IBM Corp. |

The desktop app (`desktop/`), Local Mixtape and the site (`site/public/fonts/`) use these
same files.

## Agent marks

The Claude, OpenAI (Codex) and OpenCode paths in
`src/icons.rs` come from T3 Code (MIT, © T3 Tools Inc., `apps/web/src/components/Icons.tsx`
and `apps/marketing/public/harnesses/`); the T3 Code mark is from the same repo
(`apps/mobile/assets/widget/T3Mark.svg`). The Pi, Antigravity, Amp, Muse and Grok Build paths are their icons
in the Agent Client Protocol registry (`https://cdn.agentclientprotocol.com/registry/v1/latest/`
`pi-acp.svg`, `antigravity-acp.svg`, `amp-acp.svg`, `muse-code.svg` and `grok-build.svg`). The Herdr ram is
`assets/logo.svg` from `github.com/herdrdev/herdr`, without its background tile. The
Cursor, Gemini CLI and Copilot CLI paths are from Simple Icons 16.38.1 (CC0: `cursor.svg`,
`googlegemini.svg`, `githubcopilot.svg`); Kiro's is from Lobe Icons
(`@lobehub/icons-static-svg` 1.106.0, MIT, `kiro.svg`). The sparkles mark is lucide's (ISC). The marks
themselves belong to their owners and identify each agent; they imply no endorsement.
