# agyctl Bridge

Paseo plugin that connects the `agyctl` CLI to Paseo's Antigravity providers (`antigravity` and `better-paseo-antigravity`):

- **Launch-only profile & proxy injection (`agent.open.before`)**: Reads `~/.config/agyctl/active.json` (and per-session backup account overrides from `state.json`), injects the account's isolated `HOME`, `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`, and per-account fixed proxy env (`HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY` + loopback `NO_PROXY`, or clears them in `direct` mode) with Fail-Closed port verification.
- **On-demand hot reload (`~/.config/agyctl/paseo-bridge.sock`, mode `0600`)**: Allows `agyctl use` to reload **idle** Antigravity agents in place without restarting Paseo or starting a new conversation. Running turns are never interrupted.
- **Confirmed quota recovery**. When an Antigravity session reports exhausted personal quota, a timeline card shows the reset time when available. You can choose a backup account using local quota information and reopen that session. The next prompt is up to you.
- **Background behavior**. The bridge reads the local account store on demand.
