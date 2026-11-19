export function sharedSnapshotID(href: string | undefined = currentHref()): string | null {
	if (!href) return null;
	const url = new URL(href);
	const id = url.searchParams.get('snapshot');
	return id ? id : null;
}

export function removeSharedSnapshotParam(): void {
	if (typeof window === 'undefined') return;

	const url = new URL(window.location.href);
	if (!url.searchParams.has('snapshot')) return;
	url.searchParams.delete('snapshot');
	window.history.replaceState(window.history.state, '', url);
}

export function buildSnapshotShareURL(id: string, href: string | undefined = currentHref()): string {
	const url = new URL(href ?? '/', currentOrigin());
	url.searchParams.set('snapshot', id);
	return url.toString();
}

export async function copyText(text: string): Promise<boolean> {
	if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
		try {
			await navigator.clipboard.writeText(text);
			return true;
		} catch {
			return false;
		}
	}
	return false;
}

function currentHref(): string | undefined {
	return typeof window === 'undefined' ? undefined : window.location.href;
}

function currentOrigin(): string {
	return typeof window === 'undefined' ? 'http://localhost' : window.location.origin;
}
