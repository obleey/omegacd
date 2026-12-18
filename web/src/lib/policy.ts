// A Sync Policy change and what goes with it (M7-11, Q479): a sub-option goes off with the option it belongs to,
// Prune volumes with Prune and Self-Heal with Auto-Sync, as the server requires.
export type PolicyField = 'autoSync' | 'selfHeal' | 'prune' | 'pruneVolumes';

export function policyPatch(f: PolicyField, on: boolean): Partial<Record<PolicyField, boolean>> {
	if (!on && f === 'prune') return { prune: false, pruneVolumes: false };
	if (!on && f === 'autoSync') return { autoSync: false, selfHeal: false };
	return { [f]: on };
}
