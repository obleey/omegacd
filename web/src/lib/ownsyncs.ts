// The Syncs this tab started (Q491): only they toast, and only when they go wrong (Q446).
import type { SyncOperation } from './api.ts';
import type { Toast } from './toast.svelte.ts';

export type OwnToast = Omit<Toast, 'id'>;

const mine = new Set<number>();

/** Follow a Sync this tab started; seen is the app's latest op, which may have ended before the request returned. */
export function startedSync(id: number, seen?: SyncOperation): OwnToast | null {
	mine.add(id);
	return seen?.id === id ? ownSync(seen) : null;
}

/** The toast for an op's new phase: Failed or Waiting, of a Sync this tab started. */
export function ownSync(op: SyncOperation): OwnToast | null {
	if (!mine.has(op.id) || op.phase === 'Running') return null;
	const href = `/apps/${encodeURIComponent(op.app)}`;
	const body = op.message || `Revision ${op.revision.slice(0, 7)}`; // api.ts's helpers don't load under node --test
	if (op.phase === 'Waiting') return { tone: 'yellow', title: `Sync waiting for its Host: ${op.app}`, body, href };
	mine.delete(op.id);
	return op.phase === 'Failed' ? { tone: 'red', title: `Sync failed: ${op.app}`, body, href } : null;
}
