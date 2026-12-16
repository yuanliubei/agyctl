# agyctl Bridge

Minimal server-only Paseo plugin that connects the `agyctl` CLI to Paseo's Antigravity providers (`antigravity` and `better-paseo-antigravity`):

- **Launch-only profile injection (`agent.open.before`)**: Reads `~/.config/agyctl/active.json` and injects the active `agyctl` account's isolated `HOME` and `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`.
- **On-demand hot reload (`~/.config/agyctl/paseo-bridge.sock`, mode `0600`)**: Allows `agyctl use` to reload **idle** Antigravity agents in place without restarting Paseo or starting a new conversation. Running turns are never interrupted.
- **Zero background polling & zero auto-fallback**: Makes no external network requests and never switches accounts automatically.
