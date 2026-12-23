# M8-02: before and after

Light, dark and at a phone's width (Q518). `web/e2e/screens.spec.ts` runs axe at every state and checks each change.

| Screen | Change |
| --- | --- |
| `login` | 16 px fields on a phone, so iOS Safari doesn't zoom in; a 2 px focus ring |
| `apps`, `app-resources`, `app-diff` | Latte's status colours as text darkened to 4.5:1 (Q519); white text on the solid buttons; Sync Policy and the tiles' names as h2 |
| `app-host-offline` | the last known Health grey and dashed instead of faded |
| `hosts` | one plain line of description, as Applications'; an Application's dot read out as its status |
| `hosts-locked`, `hosts-offline` | why Rename…, Revoke and Rotate key are refused, under them and read with them, not in a tooltip (Q522) |
| `settings` | one plain line of description; links in sentences underlined |
| `app-new-no-hosts` | the Add a Host link underlined |

Not shown: the skip link (on Tab), Home and End on the tabs, the root font following the browser's, and iOS no longer
enlarging long paragraphs on its own.
