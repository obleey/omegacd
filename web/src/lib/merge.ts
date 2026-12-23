// Lists that events keep current (live.svelte.ts): a list fetched while events arrive is older than they are.

/** The list that came back, by name, with every entry an event changed while it was in flight taken from current
 * instead (Q535): as the event left it, or gone if the event deleted it. */
export function merge<T extends { name: string }>(list: T[], current: Record<string, T>, changed: Set<string>): Record<string, T> {
	const next = Object.fromEntries(list.map((x) => [x.name, x]));
	for (const name of changed) {
		if (name in current) next[name] = current[name];
		else delete next[name];
	}
	return next;
}
