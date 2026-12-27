# M8 · UI polish, then release

Make it feel finished, then ship v0.2.0, the only release (Q489). The toasts (M8-07) go first (Q485).

### M8-01 · UX pass over every screen
**Status:** done (2026-12-21, PR #211)
**Depends on:** M5-04

Walk every screen with real Agents: empty states, loading, errors, offline, locked, queued; wording consistent with
the glossary; no dead ends (every error says what to do). The states and screenshots come from a Playwright spec,
`web/e2e/screens.spec.ts`, that the gate runs (Q510, Q517). It does M8-04's work too, in the same PR (Q514).

**Done when:** a list of findings is fixed and before/after screenshots of the screens they changed are committed and
in the PR (Q518).

### M8-02 · Accessibility and phones
**Status:** done (2026-12-23, PR #213)
**Depends on:** M8-01

Keyboard navigation, focus, contrast in both themes, screen-reader labels; every screen usable on a phone.

**Done when:** `@axe-core/playwright` finds no serious or critical violation on any screen of M8-01's spec in either
theme, in the gate, and a walk-through on a real phone is noted in TESTING.md (Q511).

### M8-03 · Performance
**Status:** done (2026-12-23, PR #215)
**Depends on:** M8-01

Fast first load (bundle sizes, lazy loading), smooth live updates with many apps and Hosts (hundreds), no needless
re-renders.

**Done when:** numbers before/after are recorded in TESTING.md (load size, time to interactive, update latency with 200
apps), measured against a test-only load tool under `test/` that simulates the Agents (Q512).

### M8-04 · Visual consistency
**Status:** done (2026-12-21, PR #211, with M8-01: Q514)
**Depends on:** M8-01

Badges, colors, spacing and animations consistent in both themes, Catppuccin's Latte and Mocha (Q513); new README
screenshots.

Found on 2026-11-22: on Settings, a section's heading sits too close to the text under it (Registry credentials and
its "Private image registries…" line, and the other sections the same way): one heading-to-text spacing for every card.

**Done when:** screenshots replaced in the README.

### M8-05 · Release notes
**Status:** todo
**Depends on:** M7-05

Release notes for v0.2.0: what it is, reinstall from v0.1 (Q489). Changes since the rcs to name: an Agent of rc.10 or
earlier that stopped in the middle of a key rotation enrolls again (Q565); `omegacd import` needs `import: true` in the
Agent's settings (Q557).

**Done when:** reviewed.

### M8-06 · Release v0.2.0
**Status:** todo
**Depends on:** M8-05, M7-04

Tag `v0.2.0` on `main`, OmegaCD's first stable release (Q97); images public; the GitHub release with the notes. v0.1
goes entirely (Q489): the `v0.1.0-rc.*` GitHub releases, their tags and images, the `release-0.1` branch and every
line of v0.1 code or docs left, each deletion confirmed with the maintainer first.

**Done when:** v0.2.0 is published and installable with `install.sh`, and nothing of v0.1 is left.

### M8-07 · Toasts only for your own actions, and only when they go wrong
**Status:** done (2026-12-18, PR #201)
**Depends on:** M5-04

Found on 2026-12-13 in the real-world run (#62): every Sync of every Application toasts (started, then succeeded,
waiting or failed: `web/src/lib/live.svelte.ts` `opToast`), Auto-Sync, webhooks, Self-Heal and other users' included.
A toast only for your own actions in this browser, and only when they go wrong: the request refused, or a Sync you
started ending Failed or Waiting for its Host; success shows on the Application itself, never as a toast; a few
explicit confirmations stay ("Command copied"). Syncs started anywhere else never toast (Q446, Q447). Playwright comes
with it (Q486).

**Done when:** UI unit tests for each case (own Sync failed / waiting / succeeded, another's Sync, a refused request);
a Playwright check against the real binary that a background Sync shows no toast, run by the gate on Linux.
