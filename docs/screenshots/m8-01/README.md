# M8-01 and M8-04: before and after

Each screen a finding changed, light, dark and at a phone's width (Q518). `web/e2e/screens.spec.ts` makes every state
and checks each finding; `OMEGACD_SCREENSHOTS=DIR bash test/e2e/run.sh ui-screens` shoots the whole set again.

| Screen | Finding |
| --- | --- |
| `hosts-empty` | the empty Hosts page has its own Add Host |
| `app-new-no-hosts` | no Hosts: a link to Add Host, not a CLI command |
| `hosts-locked` | Revoke in the Locked alert refused while Applications use the Host, as the footer's is |
| `apps-host-locked` | an Application whose Host is locked says Host locked, not Host offline |
| `hosts`, `hosts-offline` | a Host is Online or Offline; "machines", not "servers"; the version on one line |
| `hosts-to-approve` | no Rotate key before approval: the footer on one row |
| `apps-sync-waiting` | a Sync for an offline Host is Sync waiting, its phase's name |
| `apps` | the filters count every Application once per group; Health has Unknown |
| `app-resources` | the work dir's "(the Host's)" apart from its path; at a phone's width the panels stack, every tab in view |
| `app-history` | a row's text in one size |
| `app-sync`, `app-delete` | Sync, not Synchronize; OmegaCD, not omegacd |
| `settings` | one heading-to-text spacing in every card; Repositories, not repos |
| `reconnecting` | the live dot says Reconnecting, not Offline (a Host's word) |

New states, with no before: `*-error` and `error-me` (what failed to load, with Try again), `app-logs-disconnected`
(Reconnect), `hosts-loading` and `settings-loading`, `settings-key-delete` (the UI's own dialog, not the browser's).
