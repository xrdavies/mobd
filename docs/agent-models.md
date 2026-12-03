Status: built 2026-12-03 (detection for Pi, Codex, Claude Code, OpenCode; DeepSeek Harness reports
"setup unknown"). Formats checked against Pi 1.5.0, Codex 0.165.0, Claude Code 2.1.296, OpenCode
1.19.6 and DeepSeek Harness 0.2.2 on macOS, and Pi on Windows 11 ARM64.

This document has three parts: [the feature](#part-1-feature), [the decisions](#part-2-decisions)
and [the design](#part-3-design).

## Part 1: Feature

### Problem

On a new office computer Mob had to be told which models an agent can use: the model menu came from
`settings.json`, which starts empty for every agent except Claude Code. A Pi set up with four
providers showed no models in Mob until they were typed in by hand. And `mobd init` turned on every
agent it found installed, whether or not it was set up, so the first chat could fail with a login
error.

### What the feature does

mobd detects, from each agent's own files and the environment, without running the agent:

- whether it is **installed**, and whether it is **set up** (has a login, a key or a provider);
- the **models** it is configured with, and its **default model**, checked against those models;
- what to do when it is not set up.

`mobd init` turns on the agents that are set up and prints what it found. `/health` reports the same
for every supported agent, so Mob Desktop and the phones can show it right after pairing. The model
menu shows the agent's configured models, plus any added in Mob.

### What it does not do

- It does not run the agents or call their APIs: before setup they cannot answer, and detection must
  work at first run. The readiness check (`--version`, Claude's `auth status`, the ACP handshake)
  stays as it is, separately.
- It never reports or copies credentials, only whether they exist.
- It does not edit the agents' files: they stay the user's, edited on the office computer.

## Part 2: Decisions

### D1. The agent's configuration is the source of the models

- **Options:** (a) the model list in mobd's `settings.json`; (b) ask the running agent; (c) read the
  agent's own configuration.
- **Choice:** (c), with `settings.json` as a layer on top (D4).
- **Reason:** the user sets models up once, in the agent. (b) needs a working agent, which a new
  computer does not have; ACP agents still report their models during chats, and those are added.

### D2. Four setup states

| State | Meaning |
| --- | --- |
| `missing` | the program is not installed |
| `not-configured` | installed; no login, key or provider found |
| `configured` | a login, key or provider was found |
| `unknown` | installed; its setup cannot be read without running it (DeepSeek Harness) |

`configured` with no model list (OpenCode with only a built-in provider) is still `configured`; the
menu then has the default model if one is set, plus what the agent reports in chats.

### D3. A default that names nothing configured is reported, not used

Pi's `settings.json` can name a default provider that no longer exists (found on the Mac Studio:
`relay/gpt-6.1-sol`; Pi then silently picks another model). Detection checks the default against the
configured providers; an invalid one is left out of the menu and reported as a problem.

### D4. Menu = configured models + models added in Mob

`settings.json`'s per-agent `models` become **additions**: a model typed in Mob stays in the menu and
is sent to the agent as typed. Duplicates of detected models are shown once. Existing lists keep
working unchanged, so nothing disappears on upgrade. The default is `settings.json`'s `defaultModel`
when set, else the agent's own. Hiding a detected model is left for later.

### D5. `mobd init` turns on what is set up

It enables agents that are `configured` or `unknown`. If none is, it enables the installed ones, as
before, so a default agent exists and `/health` says what to set up. Agents set up later are reported
as "set up, not turned on"; mobd does not change `config.json` on its own.

## Part 3: Design

### Where each agent's setup is read

`~` is the home folder (`%USERPROFILE%` on Windows). "Key present" means the field is non-empty; its
value is never read further.

| Agent | Folder | Set up when | Models | Default |
| --- | --- | --- | --- | --- |
| Pi | `$PI_CODING_AGENT_DIR`, else `~/.pi/agent` | a provider in `models.json` has `apiKey`, `auth.json` has an entry, or a provider key variable is set | `<provider key>/<model id>` for each provider in `models.json` | `settings.json` `defaultProvider/defaultModel`, if its provider is configured |
| Codex | `$CODEX_HOME`, else `~/.codex` | `auth.json` has `OPENAI_API_KEY` or tokens, `OPENAI_API_KEY` is set, or the selected `[model_providers.*]` names an `env_key` that is set | `model`, and each `[profiles.*].model` | `model` (the selected profile's wins) |
| Claude Code | `$CLAUDE_CONFIG_DIR`, else `~/.claude` | `settings.json` `env` has `ANTHROPIC_API_KEY`/`ANTHROPIC_AUTH_TOKEN`, or `apiKeyHelper`, or Bedrock/Vertex is selected; `ANTHROPIC_API_KEY`/`ANTHROPIC_AUTH_TOKEN` is set; `.credentials.json` exists; `~/.claude.json` has `oauthAccount`; on macOS, the keychain item `Claude Code-credentials` exists | `opus`, `sonnet`, `haiku` (always accepted), plus the default | `model` from the settings files Claude loads (existing reader); `ANTHROPIC_MODEL` wins |
| OpenCode | config: `$OPENCODE_CONFIG`, else `$XDG_CONFIG_HOME/opencode` or `~/.config/opencode` (`opencode.json`, `opencode.jsonc`); data: `$XDG_DATA_HOME/opencode` or `~/.local/share/opencode` | `auth.json` has an entry, a provider has `options.apiKey`, or a provider key variable is set | `<provider>/<model>` for each `provider.*.models` key | `model` |
| DeepSeek Harness | `~/.dsh` | `unknown`: its profile is composed from bundles at start (with `!!js`) | none | none |

Provider key variables checked: `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`,
`GOOGLE_API_KEY`, `DEEPSEEK_API_KEY`, `OPENROUTER_API_KEY`, `XAI_API_KEY`, `GROQ_API_KEY`,
`MISTRAL_API_KEY`.

### Code

| Piece | File |
| --- | --- |
| `Setup` (state, detail, models, default, problems, files read) and the readers | `internal/agentsetup/` |
| Runners report it (`runner.SetupReporter`) | `internal/runner/{pi,codex,claude,acp}` |
| `/health` `agents[]`: `setup`, `setupDetail`, `models`, `defaultModel`, `problems`; `runners[]`: merged menu (D4) and `modelSources` | `internal/api/health.go` |
| `mobd init`: enable by setup, print what was found | `cmd/mobd/main.go`, `internal/config/config.go` |

Detection reads a few small files per agent and is cached with the rest of `/health` (10 s), so an
edit to an agent's files shows up in the apps within seconds, without restarting mobd.

### Later

- Hide a detected model in Mob (`hiddenModels`).
- Mob Desktop and the phones: show `setup` and `setupDetail` on first run, and each model's source.
- Ask a configured agent for its full model list, as an optional refinement.
