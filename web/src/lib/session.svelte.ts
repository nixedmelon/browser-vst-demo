import { AudioOutput } from './audio';
import {
	applySnapshot,
	createSession,
	createSnapshot,
	EndpointError,
	listSnapshots
} from './endpoint';
import type { CreateSessionResult, SnapshotInfo } from './endpoint';
import type { ModalController } from './modal.svelte';
import SessionExpiredModal from './components/SessionExpiredModal.svelte';
import SessionWarningModal from './components/SessionWarningModal.svelte';
import { BinaryFrame, ClientOp, ServerOp } from './protocol';
import type { ClientMessage, Edge, NodeState, Parameter, Plugin, ServerMessage } from './protocol';
import { clearStoredSession, loadStoredSession, saveStoredSession } from './sessionToken';
import { removeSharedSnapshotParam, sharedSnapshotID } from './snapshotLink';

export type NodeView = NodeState & {
	x: number;
	y: number;
};

type VideoHandler = (bitmap: ImageBitmap, width: number, height: number) => void;
type SessionStatus = 'connecting' | 'waiting' | 'ready' | 'reconnecting' | 'closed';

type PendingAdd = {
	resolve: (id: string) => void;
	reject: (error: Error) => void;
	timer: ReturnType<typeof setTimeout>;
};

const reconnectWindow = 65_000;
const resumeWindow = 5_000;
const sessionCreateWindow = 5 * 60_000;
const sessionCreateRetryDelay = 1_000;
const reconnectBaseDelay = 250;
const reconnectMaxDelay = 2_000;
const addNodeTimeout = 15_000;
const resumeConnectTimeout = 8_000;
const attachConnectTimeout = 35_000;

const sessionStatusModal = 'session-status';
const sessionErrorModal = 'session-error';
const sessionWarningModal = 'session-warning';
const sessionExpiredModal = 'session-expired';
const snapshotRestoreModal = 'snapshot-restore';

export class Session {
	plugins = $state<Plugin[]>([]);
	nodes = $state<NodeView[]>([]);
	edges = $state<Edge[]>([]);
	levels = $state<Record<string, number>>({});
	parameters = $state<Record<string, Parameter[]>>({});
	master = $state(0);
	volume = $state(1);
	status = $state<SessionStatus>('connecting');
	error = $state('');
	audioStarted = $state(false);
	snapshots = $state<SnapshotInfo[]>([]);
	snapshotError = $state('');
	snapshotBusy = $state(false);
	restoringSnapshot = $state(false);

	private readonly modal?: ModalController;
	private socket: WebSocket | null = null;
	private sessionId = '';
	private sessionToken = '';
	private disposed = false;
	private resuming = false;
	private connectTimer: ReturnType<typeof setTimeout> | null = null;
	private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
	private reconnectDeadline = 0;
	private reconnectDelay = 0;
	private positions = new Map<string, { x: number; y: number }>();
	private audio = new AudioOutput();
	private videoTargets = new Map<string, VideoHandler>();
	private pendingAdds = new Map<string, PendingAdd>();
	private pendingSharedSnapshotID: string | null = null;
	private sharedSnapshotRead = false;
	private deferredError: { title: string; message: string } | null = null;
	private pendingWarning = 0;
	private readonly handlePageHide = (event: PageTransitionEvent) => {
		if (!event.persisted) this.dispose();
	};

	constructor(modal?: ModalController) {
		this.modal = modal;
		if (typeof window !== 'undefined') {
			window.addEventListener('pagehide', this.handlePageHide);
		}
	}

	async connect(): Promise<void> {
		if (!this.sharedSnapshotRead && typeof window !== 'undefined') {
			this.sharedSnapshotRead = true;
			this.pendingSharedSnapshotID = sharedSnapshotID();
			if (this.pendingSharedSnapshotID) removeSharedSnapshotParam();
		}

		const stored = loadStoredSession();
		if (stored) {
			this.sessionId = stored.id;
			this.sessionToken = stored.token;
			this.resuming = true;
			this.reconnectDeadline = Date.now() + resumeWindow;
			this.reconnectDelay = 0;
			this.setStatus('connecting');
			this.openSocket();
			return;
		}

		const deadline = Date.now() + sessionCreateWindow;
		for (;;) {
			if (this.disposed) return;
			this.setStatus('waiting');
			let result: CreateSessionResult;
			try {
				result = await createSession();
			} catch (error: unknown) {
				if (this.disposed) return;
				const message = error instanceof Error ? error.message : String(error);
				this.error = message;
				this.setStatus('closed');
				throw error;
			}
			if (this.disposed) return;

			if (!result.ok) {
				if (result.status !== 503 || Date.now() >= deadline) {
					const message = result.message || 'cannot create session';
					this.error = message;
					this.setStatus('closed');
					throw new Error(message);
				}
				await new Promise((resolve) => setTimeout(resolve, sessionCreateRetryDelay));
				continue;
			}

			this.sessionId = result.session.id;
			this.sessionToken = result.session.token;
			saveStoredSession({ id: this.sessionId, token: this.sessionToken });
			this.resuming = false;
			this.reconnectDeadline = 0;
			this.reconnectDelay = 0;
			this.setStatus('connecting');
			this.openSocket();
			return;
		}
	}

	async reconnect(): Promise<void> {
		if (this.disposed) return;
		if (this.status === 'waiting' || this.status === 'connecting') return;

		this.modal?.dismiss(sessionExpiredModal);
		this.modal?.dismiss(sessionErrorModal);

		if (this.connectTimer !== null) {
			clearTimeout(this.connectTimer);
			this.connectTimer = null;
		}
		if (this.reconnectTimer !== null) {
			clearTimeout(this.reconnectTimer);
			this.reconnectTimer = null;
		}

		const socket = this.socket;
		this.socket = null;
		if (socket) {
			try {
				socket.close();
			} catch {}
		}

		clearStoredSession();
		this.sessionId = '';
		this.sessionToken = '';
		this.resuming = false;
		this.reconnectDeadline = 0;
		this.reconnectDelay = 0;
		this.pendingWarning = 0;
		this.error = '';
		this.rejectPendingAdds('Session closed.');

		try {
			await this.connect();
		} catch (error: unknown) {
			this.error = error instanceof Error ? error.message : String(error);
			this.setStatus('closed');
		}
	}

	private setStatus(status: SessionStatus): void {
		this.status = status;
		this.presentStatus();
	}

	private presentStatus(): void {
		if (!this.modal) return;

		switch (this.status) {
			case 'waiting':
				this.modal.show({
					id: sessionStatusModal,
					title: 'Provisioning worker',
					message: 'All available workers are busy, so we\'re spinning up a new worker. This can take up to a minute or longer depending on capacity. This modal will close automatically once your session has started.',
					dismissible: false
				});
				break;
			case 'connecting':
				this.modal.show({
					id: sessionStatusModal,
					title: 'Connecting',
					message: 'Opening session...',
					dismissible: false
				});
				break;
			case 'reconnecting':
				this.modal.show({
					id: sessionStatusModal,
					title: 'Reconnecting',
					message: 'Connection was lost. Retrying...',
					dismissible: false
				});
				break;
			case 'closed':
				this.modal.show({
					id: sessionExpiredModal,
					title: 'Session expired',
					component: SessionExpiredModal,
					props: {
						message: this.error || 'This session is no longer available.',
						onReconnect: () => void this.reconnect()
					},
					dismissible: true,
					dismissLabel: 'Close'
				});
				break;
			case 'ready':
				this.modal.dismiss(sessionExpiredModal);
				if (this.deferredError) {
					const { title, message } = this.deferredError;
					this.deferredError = null;
					this.showError(title, message);
				} else {
					this.modal.dismiss(sessionStatusModal);
					this.presentWarning();
				}
				break;
		}
	}

	private showError(title: string, message: string): void {
		if (!this.modal) return;
		if (this.status !== 'ready') {
			this.deferredError = { title, message };
			return;
		}
		this.modal.show({
			id: sessionErrorModal,
			title,
			message,
			dismissible: true
		});
	}

	private presentWarning(): void {
		if (!this.modal || this.disposed || !this.pendingWarning) return;
		if (this.status !== 'ready') return;

		const expiresAt = this.pendingWarning;
		this.pendingWarning = 0;
		this.modal.show({
			id: sessionWarningModal,
			title: 'Session ending soon',
			component: SessionWarningModal,
			props: { expiresAt },
			dismissible: true,
			onDismiss: () => {
				if (this.disposed) return;
				this.send({ op: ClientOp.Sync });
			}
		});
	}

	private async applyPendingSnapshot(): Promise<void> {
		const snapshotID = this.pendingSharedSnapshotID;
		if (!snapshotID) return;
		this.pendingSharedSnapshotID = null;
		await this.applySnapshotInternal(snapshotID);
	}

	private async applySnapshotInternal(
		id: string
	): Promise<boolean> {
		if (this.status !== 'ready') {
			this.modal?.show({
				id: sessionErrorModal,
				title: 'Snapshot error',
				message: 'The session is not connected yet. Try again once it is ready.',
				dismissible: true
			});
			return false;
		}
		if (!this.sessionId || !this.sessionToken) {
			this.showError('Snapshot error', 'Session details are unavailable. Reload the page.');
			return false;
		}
		if (!id) {
			this.showError('Snapshot error', 'The selected snapshot has no id.');
			return false;
		}
		if (this.snapshotBusy) {
			this.showError('Snapshot error', 'Another snapshot operation is still running.');
			return false;
		}

		this.snapshotBusy = true;
		this.restoringSnapshot = true;
		this.snapshotError = '';
		this.modal?.show({
			id: snapshotRestoreModal,
			title: 'Restoring snapshot',
			message: "Building graph...",
			dismissible: false
		});

		try {
			await applySnapshot({ id: this.sessionId, token: this.sessionToken }, id);
			this.send({ op: ClientOp.Sync });
			this.modal?.dismiss(snapshotRestoreModal);
			await this.refreshSnapshots();
			return true;
		} catch (error: unknown) {
			const message =
				error instanceof EndpointError && error.status === 404
					? 'Snapshot not found or expired.'
					: error instanceof Error
						? error.message
						: String(error);
			this.snapshotError = message;
			this.showError('Snapshot error', message);
			return false;
		} finally {
			this.restoringSnapshot = false;
			this.snapshotBusy = false;
		}
	}

	private openSocket(): void {
		if (!this.sessionId || !this.sessionToken) {
			this.scheduleReconnect();
			return;
		}

		const protocol = location.protocol === 'https:' ? 'wss' : 'ws';
		const token = `?token=${encodeURIComponent(this.sessionToken)}`;
		const socket = new WebSocket(
			`${protocol}://${location.host}/api/sessions/${encodeURIComponent(this.sessionId)}/ws${token}`
		);
		socket.binaryType = 'arraybuffer';
		this.socket = socket;

		let failed = false;
		const clearConnectTimer = () => {
			if (this.connectTimer === null) return;
			clearTimeout(this.connectTimer);
			this.connectTimer = null;
		};
		// Browsers do not expose the HTTP status of a failed upgrade, and some
		// (notably Firefox) do not reliably deliver close for one. Treat
		// error, close, and a connect timeout as the same terminal failure so
		// reconnection never depends on a single event.
		const fail = () => {
			if (failed) return;
			failed = true;
			if (this.socket !== socket) return;
			clearConnectTimer();
			this.socket = null;
			try {
				socket.close();
			} catch {}
			if (this.disposed) return;
			this.rejectPendingAdds('Connection lost while adding a plugin.');
			this.scheduleReconnect();
		};

		this.connectTimer = setTimeout(
			fail,
			this.resuming ? resumeConnectTimeout : attachConnectTimeout
		);

		socket.onopen = () => {
			if (failed || this.socket !== socket) {
				try {
					socket.close();
				} catch {}
				return;
			}
			clearConnectTimer();
			this.resuming = false;
			this.reconnectDeadline = 0;
			this.reconnectDelay = 0;
			this.error = '';
			this.setStatus('ready');
			this.send({ op: ClientOp.Sync });
			if (this.audioStarted) this.send({ op: ClientOp.Start });
			if (this.pendingSharedSnapshotID) void this.applyPendingSnapshot();
			else void this.refreshSnapshots();
		};
		socket.onclose = fail;
		socket.onerror = fail;
		socket.onmessage = (event) => this.handleMessage(event);
	}

	private scheduleReconnect(): void {
		if (!this.sessionId || !this.sessionToken || this.disposed) {
			this.setStatus('closed');
			return;
		}

		const now = Date.now();
		const window = this.resuming ? resumeWindow : reconnectWindow;
		if (this.reconnectDeadline === 0) this.reconnectDeadline = now + window;
		if (now >= this.reconnectDeadline) {
			if (this.resuming) {
				this.resuming = false;
				clearStoredSession();
				this.sessionId = '';
				this.sessionToken = '';
				this.reconnectDeadline = 0;
				this.reconnectDelay = 0;
				this.error = '';
				void this.connect().catch((error: unknown) => {
					this.error = error instanceof Error ? error.message : String(error);
					this.setStatus('closed');
				});
				return;
			}
			this.error = 'Session expired';
			this.setStatus('closed');
			clearStoredSession();
			this.sessionId = '';
			this.sessionToken = '';
			return;
		}

		this.setStatus('reconnecting');
		const delay =
			this.reconnectDelay === 0
				? reconnectBaseDelay
				: Math.min(this.reconnectDelay * 2, reconnectMaxDelay);
		this.reconnectDelay = delay;
		this.reconnectTimer = setTimeout(() => {
			this.reconnectTimer = null;
			if (this.disposed) return;
			this.openSocket();
		}, delay);
	}

	private applySessionWarning(expiresAt: string): void {
		const deadline = Date.parse(expiresAt);
		if (!Number.isFinite(deadline)) return;
		this.pendingWarning = deadline;
		this.presentWarning();
	}

	dispose(): void {
		if (this.disposed) return;
		this.disposed = true;
		if (typeof window !== 'undefined') {
			window.removeEventListener('pagehide', this.handlePageHide);
		}
		if (this.connectTimer !== null) {
			clearTimeout(this.connectTimer);
			this.connectTimer = null;
		}
		if (this.reconnectTimer !== null) {
			clearTimeout(this.reconnectTimer);
			this.reconnectTimer = null;
		}
		this.modal?.dismiss(sessionStatusModal);
		this.modal?.dismiss(sessionErrorModal);
		this.modal?.dismiss(sessionWarningModal);
		this.modal?.dismiss(sessionExpiredModal);
		this.modal?.dismiss(snapshotRestoreModal);
		this.rejectPendingAdds('Session closed.');
		this.socket?.close();
	}

	async startAudio(): Promise<void> {
		await this.audio.start();
		this.audioStarted = true;
		this.send({ op: ClientOp.Start });
	}

	setVolume(value: number): void {
		this.volume = Math.min(1, Math.max(0, value));
		this.audio.setVolume(this.volume);
	}

	async refreshSnapshots(): Promise<void> {
		if (!this.sessionId || !this.sessionToken) return;
		try {
			this.snapshots = await listSnapshots({ id: this.sessionId, token: this.sessionToken });
			this.snapshotError = '';
		} catch (error: unknown) {
			this.snapshotError = error instanceof Error ? error.message : String(error);
		}
	}

	async saveSnapshot(): Promise<void> {
		if (this.status !== 'ready' || !this.sessionId || !this.sessionToken || this.snapshotBusy) {
			return;
		}
		this.snapshotBusy = true;
		this.snapshotError = '';
		try {
			const snapshot = await createSnapshot({ id: this.sessionId, token: this.sessionToken });
			this.snapshots = [snapshot, ...this.snapshots];
		} catch (error: unknown) {
			const message = error instanceof Error ? error.message : String(error);
			this.snapshotError = message;
			this.showError('Snapshot error', message);
		} finally {
			this.snapshotBusy = false;
		}
	}

	async loadSnapshot(id: string): Promise<boolean> {
		return this.applySnapshotInternal(id);
	}

	addNode(plugin: string): Promise<string> {
		if (this.socket?.readyState !== WebSocket.OPEN) {
			const error = new Error('Session is not connected.');
			this.showError('Node error', error.message);
			return Promise.reject(error);
		}

		const requestID =
			typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
				? crypto.randomUUID()
				: `add-${Date.now()}-${Math.random().toString(36).slice(2)}`;

		return new Promise<string>((resolve, reject) => {
			const timer = setTimeout(() => {
				this.pendingAdds.delete(requestID);
				const error = new Error('Adding the plugin timed out.');
				this.showError('Node error', error.message);
				reject(error);
			}, addNodeTimeout);

			this.pendingAdds.set(requestID, { resolve, reject, timer });
			this.send({ op: ClientOp.AddNode, request_id: requestID, plugin });
		});
	}

	private handleAddedNode(message: {
		request_id?: string;
		id?: string;
		error?: string;
	}): void {
		const requestID = message.request_id ?? '';
		const pending = this.pendingAdds.get(requestID);
		if (!pending) return;

		this.pendingAdds.delete(requestID);
		clearTimeout(pending.timer);

		if (message.error) {
			this.showError('Node error', message.error);
			pending.reject(new Error(message.error));
			return;
		}
		if (!message.id) {
			const error = new Error('Engine did not return a node id.');
			this.showError('Node error', error.message);
			pending.reject(error);
			return;
		}
		pending.resolve(message.id);
	}

	private rejectPendingAdds(reason: string): void {
		for (const [requestID, pending] of this.pendingAdds) {
			clearTimeout(pending.timer);
			pending.reject(new Error(reason));
			this.pendingAdds.delete(requestID);
		}
	}

	removeNode(id: string): void {
		this.send({ op: ClientOp.RemoveNode, id });
	}

	connectNodes(from: string, to: string): void {
		this.send({ op: ClientOp.Connect, from, to });
	}

	disconnectNodes(from: string, to: string): void {
		this.send({ op: ClientOp.Disconnect, from, to });
	}

	noteOn(node: string, key: number): void {
		this.send({ op: ClientOp.NoteOn, node, key, velocity: 0.8 });
	}

	noteOff(node: string, key: number): void {
		this.send({ op: ClientOp.NoteOff, node, key });
	}

	setEditor(node: string, open: boolean): void {
		this.send({ op: ClientOp.Editor, node, open });
	}

	repaint(node: string): void {
		this.send({ op: ClientOp.Repaint, node });
	}

	pointer(node: string, x: number, y: number, button: number, kind: string): void {
		this.send({ op: ClientOp.Pointer, node, x, y, button, kind });
	}

	scroll(node: string, x: number, y: number, delta: number): void {
		this.send({ op: ClientOp.Scroll, node, x, y, delta });
	}

	key(node: string, keysym: number, down: boolean): void {
		this.send({ op: ClientOp.Key, node, keysym, down });
	}

	registerVideo(id: string, handler: VideoHandler): () => void {
		this.videoTargets.set(id, handler);
		return () => {
			if (this.videoTargets.get(id) === handler) this.videoTargets.delete(id);
		};
	}

	private send(message: ClientMessage): void {
		if (this.socket?.readyState === WebSocket.OPEN) {
			this.socket.send(JSON.stringify(message));
		}
	}

	private handleMessage(event: MessageEvent): void {
		if (typeof event.data === 'string') {
			const message = JSON.parse(event.data) as ServerMessage;
			switch (message.op) {
				case ServerOp.Catalog:
					this.plugins = message.plugins;
					break;
				case ServerOp.State:
					this.applyState(message.nodes, message.edges);
					break;
				case ServerOp.Node:
					this.applyNode(message);
					break;
				case ServerOp.AddedNode:
					this.handleAddedNode(message);
					break;
				case ServerOp.Levels:
					this.levels = message.nodes;
					this.master = message.master;
					break;
				case ServerOp.Parameters:
					this.parameters = { ...this.parameters, [message.node]: message.parameters };
					break;
				case ServerOp.SessionWarning:
					this.applySessionWarning(message.expires_at);
					break;
				case ServerOp.Error:
					this.error = message.message;
					this.showError('Session error', message.message);
					break;
			}
			return;
		}

		const bytes = new Uint8Array(event.data as ArrayBuffer);
		if (bytes.length < 2) return;
		if (bytes[0] === BinaryFrame.Audio) {
			const pcm = bytes.slice(1);
			this.audio.push(new Int16Array(pcm.buffer, pcm.byteOffset, pcm.byteLength / 2));
		} else if (bytes[0] === BinaryFrame.Video) {
			void this.decodeVideo(bytes.subarray(1));
		}
	}

	private applyState(nodes: NodeState[], edges: Edge[] | null): void {
		const previous = new Map(this.nodes.map((node) => [node.id, node]));
		for (const node of this.nodes) {
			this.positions.set(node.id, { x: node.x, y: node.y });
		}
		this.nodes = nodes.map((node, index) => {
			const existing = previous.get(node.id);
			const saved = this.positions.get(node.id);
			return {
				...node,
				x: existing?.x ?? saved?.x ?? 48 + (index % 3) * 360,
				y: existing?.y ?? saved?.y ?? 48 + Math.floor(index / 3) * 360
			};
		});
		this.edges = edges ?? [];
	}

	private applyNode(node: NodeState): void {
		const index = this.nodes.findIndex((candidate) => candidate.id === node.id);
		if (index === -1) {
			const saved = this.positions.get(node.id);
			this.nodes = [...this.nodes, { ...node, x: saved?.x ?? 48, y: saved?.y ?? 48 }];
			return;
		}
		this.nodes[index] = { ...this.nodes[index], ...node };
		this.positions.set(node.id, { x: this.nodes[index].x, y: this.nodes[index].y });
	}

	private async decodeVideo(payload: Uint8Array): Promise<void> {
		if (payload.length < 9) return;
		const idLength = payload[0];
		if (payload.length < 1 + idLength + 8) return;

		const id = new TextDecoder().decode(payload.subarray(1, 1 + idLength));
		const header = 1 + idLength;
		const view = new DataView(payload.buffer, payload.byteOffset + header, 8);
		const width = view.getUint16(0, true);
		const height = view.getUint16(2, true);
		const jpeg = payload.subarray(header + 8);

		let bitmap: ImageBitmap;
		try {
			const image = new Uint8Array(jpeg.length);
			image.set(jpeg);
			bitmap = await createImageBitmap(new Blob([image], { type: 'image/jpeg' }));
		} catch {
			return;
		}

		const handler = this.videoTargets.get(id);
		if (!handler) {
			bitmap.close();
			return;
		}
		handler(bitmap, width, height);
	}
}
