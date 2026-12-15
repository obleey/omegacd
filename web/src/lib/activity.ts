// Someone using the UI (Q429): the time of the last click, key or back/forward navigation. The API's requests within
// a minute of it are marked X-Omegacd-Active, and only those keep the session going; background polling alone
// doesn't, so an idle tab's session ends.
export const activeWindow = 60_000;

let last = 0;

export function markActive(now = Date.now()) {
	last = now;
}

// activeHeaders: the header that slides the session, while someone is using the UI.
export function activeHeaders(now = Date.now()): Record<string, string> {
	return now - last < activeWindow ? { 'X-Omegacd-Active': '1' } : {};
}

if (typeof window !== 'undefined') {
	for (const ev of ['pointerdown', 'keydown', 'popstate']) {
		window.addEventListener(ev, () => markActive(), { capture: true, passive: true });
	}
}
