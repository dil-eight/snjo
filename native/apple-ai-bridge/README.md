# snjo-apple-ai

A small stdio helper that exposes Apple's on-device Foundation Models to the Snjo runtime.
It speaks JSON-RPC 2.0, one JSON object per line, and exits when stdin closes. Logs go to stderr.

| Method               | Result                                                   |
| -------------------- | -------------------------------------------------------- |
| `protocol.version`   | `{protocol, helper}`                                     |
| `ai.provider.health` | `{available, reason?, variant?, contextSize?}`           |
| `ai.generate`        | `{content, elapsedMs}`; params `{instructions?, prompt, schema}` |

`schema` is a JSON Schema subset (`object`, `string` with `enum`, `integer`, `number`, `boolean`,
`array`). The model's output is constrained to it.

Requirements: macOS 26 or newer, Apple Intelligence enabled, Xcode with Swift 6.2+.

```sh
swift build -c release
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"ai.provider.health"}' | .build/release/snjo-apple-ai
```

Point the runtime at the binary with `SNJO_APPLE_AI=/path/to/snjo-apple-ai`.
Requests are handled one at a time because on-device inference is serialized.
