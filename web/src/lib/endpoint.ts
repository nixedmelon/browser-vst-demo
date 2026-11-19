export type SessionAuth = {
	id: string;
	token: string;
};

export type SessionReservation = SessionAuth & {
	ws: string;
};

export type CreateSessionResult =
	| { ok: true; session: SessionReservation }
	| { ok: false; status: number; message: string };

export type SnapshotInfo = {
	id: string;
	created_at: string;
	size: number;
};

export class EndpointError extends Error {
	readonly status: number;

	constructor(message: string, status: number) {
		super(message);
		this.name = 'EndpointError';
		this.status = status;
	}
}

export async function createSession(): Promise<CreateSessionResult> {
	const response = await fetch('/api/sessions', { method: 'POST' });
	if (!response.ok) {
		return {
			ok: false,
			status: response.status,
			message: await responseError(response, 'cannot create session')
		};
	}
	return {
		ok: true,
		session: (await response.json()) as SessionReservation
	};
}

export async function createSnapshot(session: SessionAuth): Promise<SnapshotInfo> {
	const response = await fetch(sessionURL(session, '/snapshot'), {
		method: 'POST',
		headers: authHeaders(session.token)
	});
	if (!response.ok) {
		throw new EndpointError(await responseError(response, 'cannot create snapshot'), response.status);
	}
	return (await response.json()) as SnapshotInfo;
}

export async function listSnapshots(session: SessionAuth): Promise<SnapshotInfo[]> {
	const response = await fetch(sessionURL(session, '/snapshots'), {
		headers: authHeaders(session.token),
		cache: 'no-store'
	});
	if (!response.ok) {
		throw new EndpointError(await responseError(response, 'cannot list snapshots'), response.status);
	}
	const result = (await response.json()) as { snapshots: SnapshotInfo[] };
	return result.snapshots;
}

export async function applySnapshot(session: SessionAuth, snapshotID: string): Promise<void> {
	const response = await fetch(
		sessionURL(session, `/snapshots/${encodeURIComponent(snapshotID)}/apply`),
		{
			method: 'POST',
			headers: authHeaders(session.token)
		}
	);
	if (!response.ok) {
		throw new EndpointError(await responseError(response, 'cannot load snapshot'), response.status);
	}
}

function sessionURL(session: SessionAuth, suffix: string): string {
	return `/api/sessions/${encodeURIComponent(session.id)}${suffix}`;
}

function authHeaders(token: string): HeadersInit {
	return token ? { Authorization: `Bearer ${token}` } : {};
}

async function responseError(response: Response, fallback: string): Promise<string> {
	const text = await response.text();
	if (!text) return fallback;
	try {
		const body = JSON.parse(text) as { error?: string; message?: string };
		return body.error ?? body.message ?? text;
	} catch {
		return text;
	}
}
