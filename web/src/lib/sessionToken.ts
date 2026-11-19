export type StoredSession = {
	id: string;
	token: string;
};

const sessionKey = 'vst_session';
const legacyTokenKey = 'vst_session_token';

export function loadStoredSession(): StoredSession | null {
	try {
		const stored = localStorage.getItem(sessionKey);
		if (!stored) return null;
		const parsed = JSON.parse(stored) as Partial<StoredSession>;
		if (typeof parsed.id !== 'string' || typeof parsed.token !== 'string') return null;
		if (!parsed.id || !parsed.token) return null;
		return { id: parsed.id, token: parsed.token };
	} catch {
		return null;
	}
}

export function saveStoredSession(session: StoredSession): void {
	try {
		localStorage.setItem(sessionKey, JSON.stringify(session));
		localStorage.removeItem(legacyTokenKey);
	} catch {}
}

export function clearStoredSession(): void {
	try {
		localStorage.removeItem(sessionKey);
		localStorage.removeItem(legacyTokenKey);
	} catch {}
}
