<script lang="ts">
	import { onMount } from 'svelte';
	import type { Session } from '$lib/session.svelte';
	import { keysymForKey } from '$lib/input';

	let { session, nodeId }: { session: Session; nodeId: string } = $props();

	let canvas = $state<HTMLCanvasElement | null>(null);
	let width = $state(913);
	let height = $state(569);
	let lastMove = 0;

	onMount(() => {
		const unregister = session.registerVideo(nodeId, (bitmap, frameWidth, frameHeight) => {
			width = frameWidth;
			height = frameHeight;
			const element = canvas;
			if (element) {
				if (element.width !== frameWidth) element.width = frameWidth;
				if (element.height !== frameHeight) element.height = frameHeight;
				element.getContext('2d')?.drawImage(bitmap, 0, 0);
			}
			bitmap.close();
		});
		return unregister;
	});

	function coordinates(event: PointerEvent | WheelEvent): { x: number; y: number } | null {
		const element = canvas;
		if (!element) return null;
		const rect = element.getBoundingClientRect();
		return {
			x: Math.round(((event.clientX - rect.left) / rect.width) * element.width),
			y: Math.round(((event.clientY - rect.top) / rect.height) * element.height)
		};
	}

	function pointer(event: PointerEvent, kind: 'down' | 'up' | 'move'): void {
		const position = coordinates(event);
		if (!position) return;
		const button = kind === 'move' ? -1 : event.button;
		session.pointer(nodeId, position.x, position.y, button, kind);
	}

	function move(event: PointerEvent): void {
		const now = performance.now();
		if (now - lastMove < 33) return;
		lastMove = now;
		pointer(event, 'move');
	}

	function wheel(event: WheelEvent): void {
		event.preventDefault();
		const position = coordinates(event);
		if (!position) return;
		session.scroll(nodeId, position.x, position.y, event.deltaY);
	}
</script>

<canvas
	bind:this={canvas}
	class="w-full rounded border border-line bg-canvas"
	style:aspect-ratio={`${width} / ${height}`}
	tabindex="0"
	onpointerdown={(event) => {
		canvas?.focus();
		canvas?.setPointerCapture(event.pointerId);
		pointer(event, 'down');
	}}
	onpointerup={(event) => {
		pointer(event, 'up');
		canvas?.releasePointerCapture(event.pointerId);
	}}
	onpointermove={move}
	onwheel={wheel}
	onkeydown={(event) => {
		const keysym = keysymForKey(event.key);
		if (keysym === null) return;
		event.preventDefault();
		session.key(nodeId, keysym, true);
	}}
	onkeyup={(event) => {
		const keysym = keysymForKey(event.key);
		if (keysym === null) return;
		event.preventDefault();
		session.key(nodeId, keysym, false);
	}}
></canvas>
