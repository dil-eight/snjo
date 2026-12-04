# Snjo

**Your device. Your AI. Your data.**

Snjo is an open-source runtime for autonomous product testing. It connects to an application running in a simulator, emulator or browser, observes it, executes actions and collects evidence, using the AI provider of your choice.

> **Status: pre-alpha.** This repository has just been created. Nothing is implemented yet, and everything described here is a plan.

## Goals

- Local-first: runs on your machine, no mandatory cloud.
- Bring your own AI: local models or your own API keys.
- Device control, observation (screenshots, accessibility trees) and action execution behind a versioned protocol.
- Deterministic replay of recorded action sequences.
- MCP server for integration with external AI agents.

## Planned layout

Directories will be added as the code that needs them lands.

```text
cmd/        CLI and runtime entry points
runtime/    execution, observation, devices, sessions, artifacts, replay
adapters/   AI providers and device adapters
native/     Apple-specific bridge
protocol/   versioned JSON-RPC schemas
```

## License

The license has not been finalized. Until a `LICENSE` file is added, all rights are reserved.

Website: [snjo.dev](https://snjo.dev)

Maintained by DIL EIGHT LLC.
