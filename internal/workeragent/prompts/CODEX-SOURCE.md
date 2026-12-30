# Codex prompt provenance

`codex.md` adapts the `gpt-6.2-sol` model's `model_messages.instructions_template`
from [OpenAI Codex's bundled model catalog](https://github.com/openai/codex/blob/982d987bbb76b2a5a66a4c9574657c63c1b9649d/codex-rs/models-manager/models.json)
at commit `982d987bbb76b2a5a66a4c9574657c63c1b9649d`.

OpenAI Codex — Copyright 2025 OpenAI. This adapted asset is distributed under
Apache License 2.0; see [CODEX-LICENSE](CODEX-LICENSE).

ZeroLoop selected the portable writing, final-answer, task execution, permission,
autonomy and coding paragraphs. It removed the Codex identity, adjusted the
personality introduction and omitted CLI-specific channels, tools, approvals,
skills, plugins and rendering conventions. `builder.go` and `work.go` provide
ZeroLoop's platform rules. This is a pinned behavior profile for other Worker
models, not Codex's live model catalog or complete assembled prompt. It needs
neither a Codex binary nor a network fetch to load.

## GPT-6.3 Astra

`astra.md` is the unmodified `gpt-6.3-astra` model_messages.instructions_template
from the [Codex CLI 0.180.0 public catalog](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/models-manager/models.json).
Copyright OpenAI, distributed under [Apache License 2.0](CODEX-LICENSE).
SHA-256 `6e6fec53f844610a8e2283eb363f6796ac96ae04a6ac9cdbaab04edc1b968655`.
The Worker appends its runtime context separately. Tool availability, permissions,
and the actual execution environment are determined by ZeroLoop.
