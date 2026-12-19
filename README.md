# `if-ai` — Stateless AI Intent Resolver for `if-lang`

Zero-dependency Go (standard library only) companion binary for [`if-lang`](https://github.com/davidseegert/if-lang). Invoked by native `if-lang` hosts (`if-cli`, `if-server`, `if-mud-server`) to resolve free-form player input into a single canonical `.if` command (`!cmd`, `@obj!cmd`, or `@obj`).

Website & Documentation: <https://if-lang.org/>

## Prerequisites

- **Go ≥ 1.23** (standard library only — nothing to `go get`)

## Build, Test & Verify

```bash
go test ./...
go build -o if-ai .
./if-ai --version
./if-ai --check --config ./ai.if
```

Place `if-ai` and `ai.if` next to your `if` executable (never inside `data/`).

## CLI Flags

```text
if-ai [--protocol 1] [--timeout 5000] [--config ./ai.if]
if-ai --check [--config ./ai.if]
if-ai --version
```

- `--protocol`: wire protocol version (default `1`; unsupported versions exit `2` with diagnostic on `stderr`).
- `--timeout`: upstream request deadline in milliseconds (default `5000`).
- `--config`: path to `ai.if` (default: `IF_AI_CONFIG` → `./ai.if` → `<exe-dir>/ai.if` → `~/.config/if/ai.if`).

## Configuration (`ai.if`)

Host keys start with `_` (read by `if`); sidecar keys have no `_` (read only by `if-ai`, invisible to game scripts):

```text
$ _mode "fallback"           ' "off" | "fallback" | "always"
$ _timeout 5000              ' ms

$ provider "openai"          ' "openai" | "anthropic" | "replicate" | "decisions"
$ url "http://127.0.0.1:11434/v1/chat/completions"
$ model "llama3.2"
' $ api_key_env "OPENROUTER_API_KEY"
' $ api_key "sk-..."
' $ min_confidence 0.70      ' decisions provider threshold (0..1)
' $ system_prompt
'     | You are a strict command resolver for an interactive fiction game.
'     | Map PLAYER INPUT to one matching entry from CATALOG, or NONE.
```

## Protocol v1 (`stdin` / `stdout`)

- **`stdin`:** UTF-8 `.if`-style 4-space indented blocks (`input:`, `catalog:`, optional `room:`, `reason:`, `context:`, `prompt:`), closed at `EOF`.
- **`stdout`:** single-line `.if` command (e.g. `@merchant!sell 3 apple for 50`) or empty / `NONE` for no match.
- **Exit codes:** `0` ok/no-match, `1` internal error, `2` bad request / unsupported protocol, `3` config/credentials error, `4` provider error, `5` timeout (`stderr` carries human-readable diagnostics).

## License

`if-ai` is licensed under the [Mozilla Public License 2.0](LICENSE) (MPL-2.0). Modifications to `if-ai` source files must remain open source under MPL-2.0.

## Ecosystem

| Repository | Description |
| :--- | :--- |
| [**if-lang**](https://github.com/davidseegert/if-lang) | Core Interactive Fiction (`.if`) engine, compilers (C, JS, Z-code, Glulx, WASM), CLI/Web/MUD servers, linter, and LSP |
| [**if-demos**](https://github.com/davidseegert/if-demos) | Playable demo games built with IF (Kontor, Duskhollow, Batavia, Neon Rain, Rabenstein, Visual Novel, Shadow of Eldermere) |
| [**if-ai**](https://github.com/davidseegert/if-ai) | Optional zero-dependency AI intent-resolution sidecar for native `if-lang` hosts |
| [**if-vscode**](https://github.com/davidseegert/if-vscode) | VS Code extension with syntax highlighting and bundled `if-lsp` language server |
| [**if-zed**](https://github.com/davidseegert/if-zed) | Zed editor extension with tree-sitter grammar and syntax highlighting |
| [**if-skills**](https://github.com/davidseegert/if-skills) | Agent / LLM skills for authoring `.if` games and contributing to the engine |
| [**if-website**](https://github.com/davidseegert/if-website) | Documentation website ([if-lang.org](https://if-lang.org/)) |
