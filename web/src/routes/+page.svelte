<script lang="ts">
	import {onMount} from 'svelte';
	import {type NodeView, Session} from '$lib/session.svelte';
	import NodeCard from '$lib/components/NodeCard.svelte';
	import Piano from '$lib/components/Piano.svelte';
	import Toolbar from '$lib/components/Toolbar.svelte';
	import NodeBar from "$lib/components/NodeBar.svelte";
	import PluginSelection from "$lib/components/PluginSelection.svelte";
	import { getModalContext } from '$lib/modal.svelte';

	const modal = getModalContext();
	const session = new Session(modal);

	let loading = $state(true);
	let isAddingNode = $state(false);
	let addInFlight = false;

	onMount(() => {
		session
			.connect()
			.then(() => {
				loading = false;
			})
			.catch((error) => {
				session.error = error instanceof Error ? error.message : String(error);
			});

		return () => session.dispose();
	});

	let orderedNodes = $derived.by(() => {
		if(!session.nodes.length) return [];
		if(session.nodes.length > 1) {
			if(session.edges.length) {
				const nodes: NodeView[] = [];
				const outgoing = new Map<string, string[]>();
				const incoming = new Set<string>();
				for(const edge of session.edges) {
					incoming.add(edge.to);
					if(!outgoing.has(edge.from)) {
						outgoing.set(edge.from, [])
					}
					outgoing.get(edge.from)!.push(edge.to)
				}

				const rootNodes = session.nodes.filter(node => !incoming.has(node.id))

				if(!rootNodes.length) {
					throw new Error("No root nodes found");
				}

				let currentTarget = rootNodes.pop();

				nodes.push(currentTarget!);

				while(true) {
					const next = outgoing.get(currentTarget!.id)
					if(!next || !next.length) break;
					currentTarget = session.nodes.find(node => node.id === next[0]);
					if(!currentTarget) break;
					nodes.push(currentTarget!)
				}

				// Keep disconnected nodes visible. A rejected or partial edge
				// change must never hide a node from the timeline.
				const visited = new Set(nodes.map((node) => node.id));
				for (const node of session.nodes) {
					if (!visited.has(node.id)) nodes.push(node);
				}

				return nodes;
			}

			return [...session.nodes];
		}

		return [session.nodes[0]];
	});

	let lastNodeId: string | null = $derived(orderedNodes.length ? orderedNodes[orderedNodes.length - 1].id : null);

	const addNode = async (pluginName: string | null) => {
		if(!pluginName) {
			isAddingNode = false;
			return;
		}
		if (addInFlight) return;

		const plugin = session.plugins.find((candidate) => candidate.key === pluginName);
		const firstNode = orderedNodes[0] ?? null;
		const lastNode = lastNodeId;

		addInFlight = true;
		try {
			const addedNodeId = await session.addNode(pluginName);

			if (plugin?.kind === 'instrument') {
				if (firstNode && firstNode.kind !== 'instrument') {
					session.connectNodes(addedNodeId, firstNode.id);
				}
			} else if (lastNode !== null) {
				session.connectNodes(lastNode, addedNodeId);
			}
		} catch {
			// Session presents add failures through the modal.
		} finally {
			addInFlight = false;
			isAddingNode = false;
		}
	}

	const onNodeMove = (nextNodes: NodeView[]): boolean => {
		if (nextNodes.slice(1).some((node) => node.kind === 'instrument')) {
			modal.show({
				title: 'Invalid Operation',
				message: 'Only instruments can be at the start of a signal chain.'
			});
			return false;
		}

		const currentOrder = orderedNodes.map((node) => node.id);
		const nextOrder = nextNodes.map((node) => node.id);
		if (
			currentOrder.length === nextOrder.length &&
			currentOrder.every((id, index) => id === nextOrder[index])
		) {
			return true;
		}

		const key = (from: string, to: string) => `${from}>${to}`;
		const desired = new Set<string>();
		for (let index = 0; index < nextNodes.length - 1; index++) {
			desired.add(key(nextNodes[index].id, nextNodes[index + 1].id));
		}

		const current = new Set(session.edges.map((edge) => key(edge.from, edge.to)));

		for (const edge of session.edges) {
			if (!desired.has(key(edge.from, edge.to))) {
				session.disconnectNodes(edge.from, edge.to);
			}
		}

		for (let index = 0; index < nextNodes.length - 1; index++) {
			const from = nextNodes[index].id;
			const to = nextNodes[index + 1].id;
			if (!current.has(key(from, to))) {
				session.connectNodes(from, to);
			}
		}

		return true;
	};

	const onNodeRemove = (nodeId: string | null) => {
		const nodeToBeDeleted = session.nodes.find(node => node.id === nodeId);
		if(!nodeToBeDeleted) return;
		const edges = session.edges.filter(edge => edge.from === nodeId || edge.to === nodeId);
		if(!edges.length) {
			session.removeNode(nodeToBeDeleted.id)
			return;
		}

		const incoming = edges
				.filter(edge => edge.to === nodeToBeDeleted.id)
				.map(edge=> edge.from)

		const outgoing = edges.filter(edge => edge.from === nodeToBeDeleted.id)
				.map(edge=> edge.to)

		if(outgoing.length) {
			const target = outgoing[0];
			for(const incomingNode of incoming) {
				session.connectNodes(incomingNode, target);
			}
		}

		session.removeNode(nodeToBeDeleted.id)
	}
</script>

<div class="flex h-dvh gap-2 flex-col max-w-7xl mx-auto overflow-hidden bg-canvas">
	<Toolbar {session} />
	{#if !loading}
		{#if isAddingNode || !orderedNodes.length}
			{#if session.nodes.length}
				<div>
					<button onclick={()=> isAddingNode = false} class="rounded border font-mono border-orange-500 px-2 py-1 text-xs hover:border-accent">
						Cancel
					</button>
				</div>
			{/if}
			<PluginSelection plugins={session.plugins} onSelect={addNode} />
        {:else}
			<main class="h-full overflow-auto">
				<div class="mb-5">
					<NodeBar
							nodes={orderedNodes}
							onNodeRemove={onNodeRemove}
							onNodeMove={onNodeMove}
							bind:addingNode={isAddingNode}
					/>
				</div>
				<div class="flex flex-col gap-5 items-center">
					{#each orderedNodes as node (node.id)}
						<NodeCard onRemove={onNodeRemove} node={node} session={session} />
					{/each}
				</div>
			</main>
			<Piano target={orderedNodes.length ? orderedNodes[0].id : undefined} {session} />
        {/if}
	{:else}
		<div class="min-h-0 flex-1"></div>
	{/if}
</div>