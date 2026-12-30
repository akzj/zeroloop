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
ZeroLoop's platform rules. This is a pinned behavior profile for all Worker
models, not Codex's live model catalog or complete assembled prompt. It needs
neither a Codex binary nor a network fetch to load.
