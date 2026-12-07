# OneWorks Avatar

Desktop embeds the OneWorks Avatar gallery cards from
[Sailry upstream `b25ce1920`](https://github.com/sailry/sailry-harness/tree/b25ce1920406bc483d35a364df594722e047d2ef).
The `ow-*.png` files are byte-for-byte copies of the gallery assets from that
revision, now in `internal/desktop/kit/portraits/`. The matching
`internal/protocol/bot_portraits.json` is the upstream `presets.json` manifest.
No Mobile runtime code is used.

The gallery cards preserve the animal geometry, breed palettes, framing,
outline and shadow from
[OneWorks Avatar `a06ba84c`](https://github.com/oneworks-ai/avatar/tree/a06ba84c123cf82e2b1a59c36b403392e22f9d08).
Sailry upstream's `tools/avatars/README.md` at the revision above documents
how it rasterized the cards. Copyright (c) 2026-present One Works contributors.
The original [MIT license](oneworks-avatar-MIT.txt) is retained.

Stored `bot-<shape>-<color>` identifiers use the older
[Runeglow](https://github.com/hackerrahul/runeglow) vocabulary. No Runeglow
artwork or renderer is imported. Its [MIT notice](runeglow-MIT.txt) is
retained with the compatibility vocabulary.
