import { AudioOutput } from './audio';
import type { Edge, NodeState, Parameter, Plugin, ServerMessage } from './protocol';

export type NodeView = NodeState & {
	x: number;
	y: number;
};

type VideoHandler = (bitmap: ImageBitmap, width: number, height: number) => void;

export class Session {
	plugins = $state<Plugin[]>([]);
	nodes = $state<NodeView[]>([]);
	edges = $state<Edge[]>([]);
	levels = $state<Record<string, number>>({});
	parameters = $state<Record<string, Parameter[]>>({});
	master = $state(0);
	status = $state<'connecting' | 'ready' | 'closed'>('connecting');
	error = $state('');
	selected = $state('');
	audioStarted = $state(false);

	private socket: WebSocket | null = null;
	private sessionID = '';
	private audio = new AudioOutput();
	private videoTargets = new Map<string, VideoHandler>();

	async connect(): Promise<void> {
		const response = await fetch('/api/sessions', { method: 'POST' });
		if (!response.ok) throw new Error(await response.text());

		const session = (await response.json()) as { id: string; ws: string };
		this.sessionID = session.id;

		const protocol = location.protocol === 'https:' ? 'wss' : 'ws';
		const socket = new WebSocket(`${protocol}://${location.host}${session.ws}`);
		socket.binaryType = 'arraybuffer';
		this.socket = socket;

		socket.onopen = () => {
			this.status = 'ready';
		};
		socket.onclose = () => {
			this.status = 'closed';
		};
		socket.onerror = () => {
			this.error = 'Connection error';
		};
		socket.onmessage = (event) => this.handleMessage(event);
	}

	dispose(): void {
		this.socket?.close();
		if (this.sessionID) {
			void fetch(`/api/sessions/${this.sessionID}`, { method: 'DELETE', keepalive: true });
		}
	}

	async startAudio(): Promise<void> {
		await this.audio.start();
		this.audioStarted = true;
		this.send({ op: 'start' });
	}

	addNode(plugin: string): void {
		const id = `n${Math.random().toString(36).slice(2, 8)}`;
		this.send({ op: 'add_node', id, plugin });
		this.selected = id;
	}

	removeNode(id: string): void {
		this.send({ op: 'remove_node', id });
		if (this.selected === id) this.selected = '';
	}

	connectNodes(from: string, to: string): void {
		this.send({ op: 'connect', from, to });
	}

	disconnectNodes(from: string, to: string): void {
		this.send({ op: 'disconnect', from, to });
	}

	noteOn(node: string, key: number): void {
		this.send({ op: 'note_on', node, key, velocity: 0.8 });
	}

	noteOff(node: string, key: number): void {
		this.send({ op: 'note_off', node, key });
	}

	setEditor(node: string, open: boolean): void {
		this.send({ op: 'editor', node, open });
	}

	pointer(node: string, x: number, y: number, button: number, kind: string): void {
		this.send({ op: 'pointer', node, x, y, button, kind });
	}

	scroll(node: string, x: number, y: number, delta: number): void {
		this.send({ op: 'scroll', node, x, y, delta });
	}

	key(node: string, keysym: number, down: boolean): void {
		this.send({ op: 'key', node, keysym, down });
	}

	registerVideo(id: string, handler: VideoHandler): () => void {
		this.videoTargets.set(id, handler);
		return () => {
			if (this.videoTargets.get(id) === handler) this.videoTargets.delete(id);
		};
	}

	private send(message: unknown): void {
		if (this.socket?.readyState === WebSocket.OPEN) {
			this.socket.send(JSON.stringify(message));
		}
	}

	private handleMessage(event: MessageEvent): void {
		if (typeof event.data === 'string') {
			const message = JSON.parse(event.data) as ServerMessage;
			switch (message.op) {
				case 'catalog':
					this.plugins = message.plugins;
					break;
				case 'state':
					this.applyState(message.nodes, message.edges);
					break;
				case 'node':
					this.applyNode(message);
					break;
				case 'levels':
					this.levels = message.nodes;
					this.master = message.master;
					break;
				case 'parameters':
					this.parameters = { ...this.parameters, [message.node]: message.parameters };
					break;
				case 'error':
					this.error = message.message;
					break;
			}
			return;
		}

		const bytes = new Uint8Array(event.data as ArrayBuffer);
		if (bytes.length < 2) return;
		if (bytes[0] === 1) {
			const pcm = bytes.slice(1);
			this.audio.push(new Int16Array(pcm.buffer, pcm.byteOffset, pcm.byteLength / 2));
		} else if (bytes[0] === 2) {
			void this.decodeVideo(bytes.subarray(1));
		}
	}

	private applyState(nodes: NodeState[], edges: Edge[] | null): void {
		const previous = new Map(this.nodes.map((node) => [node.id, node]));
		this.nodes = nodes.map((node, index) => {
			const existing = previous.get(node.id);
			return {
				...node,
				x: existing?.x ?? 48 + (index % 3) * 360,
				y: existing?.y ?? 48 + Math.floor(index / 3) * 360
			};
		});
		this.edges = edges ?? [];
	}

	private applyNode(node: NodeState): void {
		const index = this.nodes.findIndex((candidate) => candidate.id === node.id);
		if (index === -1) {
			this.nodes = [...this.nodes, { ...node, x: 48, y: 48 }];
			return;
		}
		this.nodes[index] = { ...this.nodes[index], ...node };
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
