<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import {
		dragHandle,
		dragHandleZone,
		SHADOW_ITEM_MARKER_PROPERTY_NAME,
		SHADOW_PLACEHOLDER_ITEM_ID,
		type DndEvent
	} from 'svelte-dnd-action';
	import type { NodeView } from '$lib/session.svelte';

	let {
		nodes,
		onNodeRemove,
		onNodeMove,
		addingNode = $bindable()
	}: {
		nodes: NodeView[];
		onNodeRemove: (id: string) => void;
		onNodeMove: (nodes: NodeView[]) => boolean;
		addingNode: boolean;
	} = $props();

	const flipDurationMs = 180;

	let items = $state<NodeView[]>(untrack(() => [...nodes]));
	let dragging = $state(false);
	let pendingOrder = $state<string[] | null>(null);
	let pendingTimer: ReturnType<typeof setTimeout> | null = null;

	$effect(() => {
		if (dragging) return;

		const ids = nodes.map((node) => node.id);

		const order = pendingOrder;
		if (order) {
			const matches =
				ids.length === order.length && ids.every((id, index) => id === order[index]);
			if (!matches) return;

			pendingOrder = null;
			if (pendingTimer) {
				clearTimeout(pendingTimer);
				pendingTimer = null;
			}
		}

		items = [...nodes];
	});

	onDestroy(() => {
		if (pendingTimer) clearTimeout(pendingTimer);
	});

	function isShadow(item: NodeView): boolean {
		return (
			item.id === SHADOW_PLACEHOLDER_ITEM_ID ||
			Boolean((item as unknown as Record<string, unknown>)[SHADOW_ITEM_MARKER_PROPERTY_NAME])
		);
	}

	function handleConsider(event: CustomEvent<DndEvent<NodeView>>): void {
		dragging = true;
		pendingOrder = null;
		if (pendingTimer) {
			clearTimeout(pendingTimer);
			pendingTimer = null;
		}
		items = event.detail.items;
	}

	function handleFinalize(event: CustomEvent<DndEvent<NodeView>>): void {
		const next = event.detail.items.filter((item) => !isShadow(item));
		dragging = false;

		if (!onNodeMove(next)) {
			pendingOrder = null;
			if (pendingTimer) {
				clearTimeout(pendingTimer);
				pendingTimer = null;
			}
			items = [...nodes];
			return;
		}

		items = next;
		pendingOrder = next.map((item) => item.id);

		if (pendingTimer) clearTimeout(pendingTimer);
		pendingTimer = setTimeout(() => {
			pendingOrder = null;
			items = [...nodes];
			pendingTimer = null;
		}, 1500);
	}
</script>

<div class="flex items-center gap-2 overflow-x-auto p-2">
	<button
		onclick={() => (addingNode = true)}
		class="min-h-16 min-w-32 shrink-0 cursor-pointer border transition-colors hover:bg-amber-600/50 border-amber-500 px-2 py-1 text-sm"
	>
		Add Node
	</button>

	<div
		class="flex shrink-0 gap-2"
		use:dragHandleZone={{ items, flipDurationMs, delayTouchStart: true }}
		onconsider={handleConsider}
		onfinalize={handleFinalize}
		aria-label="Signal chain"
	>
		{#each items as item (item.id)}
			<div class="flex min-h-16 min-w-40 max-w-56 shrink-0 items-start gap-2 rounded border border-line bg-surface p-2">
				<div
					class="min-w-0 flex-1 cursor-grab select-none active:cursor-grabbing"
					use:dragHandle
					aria-label={`Reorder ${item.name}`}
				>
					<div class="truncate text-sm font-medium">{item.name}</div>
					<div class="truncate font-mono text-[10px] text-muted">{isShadow(item) ? '…' : item.id}</div>
				</div>

				{#if !isShadow(item)}
					<button
						class="flex h-6 w-6 shrink-0 items-center justify-center rounded border border-line text-sm leading-none hover:border-danger"
						title="Remove node"
						aria-label={`Remove ${item.name}`}
						onclick={() => onNodeRemove(item.id)}
					>
						×
					</button>
				{/if}
			</div>
		{/each}
	</div>
</div>
