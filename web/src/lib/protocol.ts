export type Plugin = {
	key: string;
	name: string;
	kind: string;
	developer?: string;
	url?: string;
	demo?: boolean;
	resource?: string;
};

export type NodeStatus = 'starting' | 'ready' | 'offline' | 'error';

export type NodeState = {
	id: string;
	plugin: string;
	name: string;
	kind: string;
	status: NodeStatus;
	error?: string;
	editor: boolean;
	width?: number;
	height?: number;
};

export type Edge = {
	from: string;
	to: string;
};

export const ParameterFlags = {
	automatable: 1 << 0,
	readOnly: 1 << 1,
	hidden: 1 << 2,
	stepped: 1 << 3,
	enum: 1 << 4,
	bypass: 1 << 5
} as const;

export type Parameter = {
	id: number;
	name: string;
	module?: string;
	flags: number;
	stepCount?: number;
	min: number;
	max: number;
	default: number;
	value: number;
	text?: string;
};

export const ClientOp = {
	Sync: 'sync',
	Start: 'start',
	AddNode: 'add_node',
	RemoveNode: 'remove_node',
	Connect: 'connect',
	Disconnect: 'disconnect',
	NoteOn: 'note_on',
	NoteOff: 'note_off',
	Editor: 'editor',
	Repaint: 'repaint',
	Pointer: 'pointer',
	Scroll: 'scroll',
	Key: 'key'
} as const;

export type ClientMessage =
	| { op: typeof ClientOp.Sync }
	| { op: typeof ClientOp.Start }
	| { op: typeof ClientOp.AddNode; request_id: string; plugin: string }
	| { op: typeof ClientOp.RemoveNode; id: string }
	| { op: typeof ClientOp.Connect; from: string; to: string }
	| { op: typeof ClientOp.Disconnect; from: string; to: string }
	| { op: typeof ClientOp.NoteOn; node: string; key: number; velocity: number }
	| { op: typeof ClientOp.NoteOff; node: string; key: number }
	| { op: typeof ClientOp.Editor; node: string; open: boolean }
	| { op: typeof ClientOp.Repaint; node: string }
	| { op: typeof ClientOp.Pointer; node: string; x: number; y: number; button: number; kind: string }
	| { op: typeof ClientOp.Scroll; node: string; x: number; y: number; delta: number }
	| { op: typeof ClientOp.Key; node: string; keysym: number; down: boolean };

export const ServerOp = {
	Catalog: 'catalog',
	State: 'state',
	Node: 'node',
	AddedNode: 'added_node',
	Levels: 'levels',
	Parameters: 'parameters',
	SessionWarning: 'session_warning',
	Error: 'error'
} as const;

export type ServerMessage =
	| { op: typeof ServerOp.Catalog; plugins: Plugin[] }
	| { op: typeof ServerOp.State; nodes: NodeState[]; edges: Edge[] | null }
	| ({ op: typeof ServerOp.Node } & NodeState)
	| { op: typeof ServerOp.AddedNode; request_id?: string; id?: string; error?: string }
	| { op: typeof ServerOp.Levels; nodes: Record<string, number>; master: number }
	| { op: typeof ServerOp.Parameters; node: string; parameters: Parameter[] }
	| { op: typeof ServerOp.SessionWarning; expires_at: string }
	| { op: typeof ServerOp.Error; message: string };

export const BinaryFrame = {
	Audio: 1,
	Video: 2
} as const;
