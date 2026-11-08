export type Plugin = {
	key: string;
	name: string;
	kind: string;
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

export type ServerMessage =
	| { op: 'catalog'; plugins: Plugin[] }
	| { op: 'state'; nodes: NodeState[]; edges: Edge[] | null }
	| ({ op: 'node' } & NodeState)
	| { op: 'levels'; nodes: Record<string, number>; master: number }
	| { op: 'parameters'; node: string; parameters: Parameter[] }
	| { op: 'error'; message: string };
