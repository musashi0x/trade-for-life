# Claude Code — project memory

Follow **[AGENTS.md](./AGENTS.md)** for all work in this repository. That file is the single source of truth for architecture, commands, conventions, OpenSpec workflow, and skill routing.

@AGENTS.md

## Skill bootstrapping (Claude)

If `.agents/skills/` is missing (often gitignored), restore project skills before large work:

```bash
npx skills experimental_install
# or re-add from lockfile sources, e.g.:
# npx skills add clerk/skills --skill clerk --skill clerk-nextjs-patterns -y
# npx skills add samber/cc-skills-golang --skill golang-how-to -y
# npx skills add vercel-labs/agent-skills --skill vercel-react-best-practices -y
# npx skills add wshobson/agents --skill nextjs-app-router-patterns --skill typescript-advanced-types -y
# npx skills add vercel/next.js --skill next-dev-loop -y
```

Before any Go coding, review, debugging, troubleshooting, or setup task, load the `samber/cc-skills-golang@golang-how-to` skill first — it routes to whichever other Go skills the task needs.

For Next.js/React performance work, load `vercel-react-best-practices` and `nextjs-app-router-patterns`. For Clerk, start with the `clerk` router skill. For OpenSpec changes, use the `openspec-*` skills under `.claude/skills/`.
