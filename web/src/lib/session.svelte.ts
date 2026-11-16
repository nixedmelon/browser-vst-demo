import { AudioOutput } from './audio';
import { applySnapshot, createSession, createSnapshot, listSnapshots } from './endpoint';
import type { SnapshotInfo } from './endpoint';
import { BinaryFrame, ClientOp, ServerOp } from './protocol';
import type { ClientMessage, Edge, NodeState, Parameter, Plugin, ServerMessage } from './protocol';
import { clearSessionToken, loadSessionToken, saveSessionToken } from './sessionToken';

export type NodeView = NodeState & {
	x: number;
	y: number;
};

type VideoHandler = (bitmap: ImageBitmap, width: number, height: number) => void;

const reconnectWindow = 65_000;
const resumeWindow = 5_000;
const sessionCreateWindow = 5 * 60_000;
const sessionCreateRetryDelay = 1_000;
const reconnectBaseDelay = 250;
const reconnectMaxDelay = 2_000;

export class Session {
	plugins = $state<Plugin[]>([]);
	nodes = $state<NodeView[]>([]);
	edges = $state<Edge[]>([]);
	levels = $state<Record<string, number>>({});
	parameters = $state<Record<string, Parameter[]>>({});
	master = $state(0);
	status = $state<'connecting' | 'waiting' | 'ready' | 'reconnecting' | 'closed'>('connecting');
	error = $state('');
	sessionWarning = $state('');
	selected = $state('');
	audioStarted = $state(false);
	snapshots = $state<SnapshotInfo[]>([]);
	snapshotError = $state('');
	snapshotBusy = $state(false);

	private socket: WebSocket | null = null;
	private sessionToken = '';
	private disposed = false;
	private resuming = false;
	private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
	private reconnectDeadline = 0;
	private reconnectDelay = 0;
	private positions = new Map<string, { x: number; y: number }>();
	private audio = new AudioOutput();
	private videoTargets = new Map<string, VideoHandler>();
	private readonly handlePageHide = (event: PageTransitionEvent) => {
		if (!event.persisted) this.dispose();
	};

	constructor() {
		if (typeof window !== 'undefined') {
			window.addEventListener('pagehide', this.handlePageHide);
		}
	}

	async connect(): Promise<void> {
		const token = loadSessionToken();
		if (token) {
			this.sessionToken = token;
			this.resuming = true;
			this.reconnectDeadline = Date.now() + resumeWindow;
			this.reconnectDelay = 0;
			this.status = 'connecting';
			this.openSocket();
			return;
		}

		const deadline = Date.now() + sessionCreateWindow;
		for (;;) {
			if (this.disposed) return;
			this.status = 'waiting';
			const result = await createSession();
			if (this.disposed) return;

			if (!result.ok) {
				if (result.status !== 503 || Date.now() >= deadline) {
					throw new Error(result.message || 'cannot create session');
				}
				await new Promise((resolve) => setTimeout(resolve, sessionCreateRetryDelay));
				continue;
			}

			this.sessionToken = result.session.token;
			saveSessionToken(this.sessionToken);
			this.resuming = false;
			this.reconnectDeadline = 0;
			this.reconnectDelay = 0;
			this.status = 'connecting';
			this.openSocket();
			return;
		}
	}

	private openSocket(): void {
		const protocol = location.protocol === 'https:' ? 'wss' : 'ws';
		const token = this.sessionToken ? `?token=${encodeURIComponent(this.sessionToken)}` : '';
		const socket = new WebSocket(`${protocol}://${location.host}/api/sessions/ws${token}`);
		socket.binaryType = 'arraybuffer';
		this.socket = socket;

		socket.onopen = () => {
			if (this.socket !== socket) return;
			this.resuming = false;
			this.reconnectDeadline = 0;
			this.reconnectDelay = 0;
			this.status = 'ready';
			this.error = '';
			this.send({ op: ClientOp.Sync });
			if (this.audioStarted) this.send({ op: ClientOp.Start });
			void this.refreshSnapshots();
		};
		socket.onclose = () => {
			if (this.socket !== socket) return;
			this.socket = null;
			if (this.disposed) return;
			this.scheduleReconnect();
		};
		socket.onerror = () => {
			if (this.socket !== socket || this.status === 'reconnecting') return;
			this.error = 'Connection error';
		};
		socket.onmessage = (event) => this.handleMessage(event);
	}

	private scheduleReconnect(): void {
		if (!this.sessionToken || this.disposed) {
			this.status = 'closed';
			return;
		}

		const now = Date.now();
		const window = this.resuming ? resumeWindow : reconnectWindow;
		if (this.reconnectDeadline === 0) this.reconnectDeadline = now + window;
		if (now >= this.reconnectDeadline) {
			if (this.resuming) {
				this.resuming = false;
				clearSessionToken();
				this.sessionToken = '';
				this.reconnectDeadline = 0;
				this.reconnectDelay = 0;
				this.error = '';
				void this.connect().catch((error: unknown) => {
					this.status = 'closed';
					this.error = error instanceof Error ? error.message : String(error);
				});
				return;
			}
			this.status = 'closed';
			this.error = 'Session expired';
			clearSessionToken();
			this.sessionToken = '';
			return;
		}

		this.status = 'reconnecting';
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

	private applySessionWarning(remainingSeconds: number): void {
		const seconds = Math.max(0, remainingSeconds);
		const minutes = Math.floor(seconds / 60);
		const remainder = seconds % 60;
		this.sessionWarning =
			seconds > 60
				? `Session ends in ${minutes}:${remainder.toString().padStart(2, '0')}`
				: `Session ends in ${seconds}s`;
	}

	dispose(): void {
		if (this.disposed) return;
		this.disposed = true;
		if (typeof window !== 'undefined') {
			window.removeEventListener('pagehide', this.handlePageHide);
		}
		if (this.reconnectTimer !== null) {
			clearTimeout(this.reconnectTimer);
			this.reconnectTimer = null;
		}
		this.socket?.close();
	}

	async startAudio(): Promise<void> {
		await this.audio.start();
		this.audioStarted = true;
		this.send({ op: ClientOp.Start });
	}

	async refreshSnapshots(): Promise<void> {
		if (!this.sessionToken) return;
		try {
			this.snapshots = await listSnapshots(this.sessionToken);
			this.snapshotError = '';
		} catch (error: unknown) {
			this.snapshotError = error instanceof Error ? error.message : String(error);
		}
	}

	async saveSnapshot(): Promise<void> {
		if (this.status !== 'ready' || !this.sessionToken || this.snapshotBusy) return;
		this.snapshotBusy = true;
		this.snapshotError = '';
		try {
			const snapshot = await createSnapshot(this.sessionToken);
			this.snapshots = [snapshot, ...this.snapshots];
		} catch (error: unknown) {
			this.snapshotError = error instanceof Error ? error.message : String(error);
		} finally {
			this.snapshotBusy = false;
		}
	}

	async loadSnapshot(id: string): Promise<void> {
		if (this.status !== 'ready' || !this.sessionToken || !id || this.snapshotBusy) return;
		this.snapshotBusy = true;
		this.snapshotError = '';
		try {
			await applySnapshot(this.sessionToken, id);
		} catch (error: unknown) {
			this.snapshotError = error instanceof Error ? error.message : String(error);
		} finally {
			this.snapshotBusy = false;
		}
	}

	addNode(plugin: string): void {
		const id = `n${Math.random().toString(36).slice(2, 8)}`;
		this.send({ op: ClientOp.AddNode, id, plugin });
		this.selected = id;
	}

	removeNode(id: string): void {
		this.send({ op: ClientOp.RemoveNode, id });
		if (this.selected === id) this.selected = '';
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
				case ServerOp.Levels:
					this.levels = message.nodes;
					this.master = message.master;
					break;
				case ServerOp.Parameters:
					this.parameters = { ...this.parameters, [message.node]: message.parameters };
					break;
				case ServerOp.SessionWarning:
					this.applySessionWarning(message.remaining_seconds);
					break;
				case ServerOp.Error:
					this.error = message.message;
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
