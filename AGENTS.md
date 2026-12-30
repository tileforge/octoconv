# AGENTS.md

Instructions for coding agents working in this repository.

## GSD workflow

Use the existing OctoConv GSD project. Start the appropriate GSD workflow
before editing files. Only bypass it when the user explicitly asks.

1. Work from the Core checkout root. Its ignored `.planning/` directory is a
   separate private Git checkout. Check `git rev-parse --show-toplevel`,
   `git status --short --branch` and the remote in both repositories.
   Verify `git check-ignore .planning/STATE.md` succeeds in Core. Preserve
   local edits and verify the active planning branch against recent planning
   PRs. The default branch can lag behind the active milestone.
2. Give each new Core worktree its own planning worktree. When `.planning/`
   is absent, use the existing planning repository and its verified base.
   ```sh
   git -C "$PLANNING_REPO" worktree add --no-track -b "$TASK_BRANCH" "$CORE_ROOT/.planning" "$PLANNING_BASE"
   ```
   Never share a writable planning directory via a symlink, register it as
   a submodule or initialize a second project. Resolve a missing or stale
   checkout before editing. If access is unavailable, report the blocker.
3. Run `gsd-progress` for orientation. Check `.planning/STATE.md`,
   `PROJECT.md` and `ROADMAP.md` in that directory before choosing work.
   Use `gsd-quick` for small fixes, documentation and ad hoc tasks,
   `gsd-debug` for investigation and bug fixes, and `gsd-execute-phase`
   for planned work. Follow the installed skill and its workflow.
4. Record decisions, verification and remaining work in GSD. Check both
   staged diffs. Commit and review Core and planning changes separately.
   Never force-add `.planning/` or publish private planning data in Core.

## Code Review Rules

- Check public API changes for backward compatibility.
- Do not run more than 5 review → fix iterations.
- After the fifth iteration, list the remaining problems and stop.
