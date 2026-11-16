const sessionTokenKey = 'vst_session_token';

export function loadSessionToken(): string {
	try {
		return localStorage.getItem(sessionTokenKey) ?? '';
	} catch {
		return '';
	}
}

export function saveSessionToken(token: string): void {
	try {
		localStorage.setItem(sessionTokenKey, token);
	} catch {}
}

export function clearSessionToken(): void {
	try {
		localStorage.removeItem(sessionTokenKey);
	} catch {}
}
