// The prompt a reader pastes into a coding agent to set up the Logchef CLI.
// The Quick Start, CLI and Agent Setup docs pages all show this text.
// Every command must exist in the latest CLI release.
export const agentSetupPrompt = `Set up the Logchef CLI on this machine.

1. Install the latest Logchef CLI from https://github.com/mr-karan/logchef/releases?q=cli (its tags start with cli-v). Download the logchef-cli archive for this OS and architecture, put the logchef binary on my PATH, and check it with \`logchef --version\`.
2. Ask me for my Logchef server URL, then sign in with \`logchef auth --server <url>\`. If no browser opens, show me the sign-in URL it prints. If the server does not offer browser sign-in, do not ask me to paste a token here: ask me to create an API token in my Logchef profile and set LOGCHEF_SERVER_URL and LOGCHEF_AUTH_TOKEN in my environment myself.
3. Run \`logchef doctor\` and fix any problem it reports.
4. Install the bundled agent skills with \`logchef skills install\` (pass \`--dry-run\` to preview, \`--project\` for the current repository, or \`--dir <path>\` for another skills directory). Re-run it after upgrading the CLI.
5. Add this line to my user-level agent instructions (AGENTS.md, CLAUDE.md, or this agent's equivalent): "When investigating logs, use the logchef CLI. Run \`logchef skills get core\` first."`;
