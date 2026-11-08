<script lang="ts">
	import type { Session } from '$lib/session.svelte';

	let { session }: { session: Session } = $props();

	const whiteKeys = [60, 62, 64, 65, 67, 69, 71, 72];
	const blackKeys = [
		{ key: 61, position: 12.5 },
		{ key: 63, position: 25 },
		{ key: 66, position: 50 },
		{ key: 68, position: 62.5 },
		{ key: 70, position: 75 }
	];

	let active = $state<number[]>([]);

	async function press(key: number): Promise<void> {
		if(!session.audioStarted) await session.startAudio();
		if (!session.selected || active.includes(key)) return;
		active = [...active, key];
		session.noteOn(session.selected, key);
	}

	function release(key: number): void {
		if (!active.includes(key)) return;
		active = active.filter((candidate) => candidate !== key);
		session.noteOff(session.selected, key);
	}
</script>

<footer class="border-t border-line bg-surface px-4 py-2">
	<div class="flex items-center gap-4">
		<div class="w-28 text-xs text-muted">
			{#if session.selected}
				notes to {session.selected}
			{:else}
				select a node
			{/if}
		</div>

		<div class="relative mx-auto flex h-20 w-full max-w-xl select-none">
			{#each whiteKeys as key}
				<button
					class="relative flex-1 border border-line text-xs text-canvas"
					class:bg-accent={active.includes(key)}
					class:bg-fg={!active.includes(key)}
					onpointerdown={(event) => {
						event.preventDefault();
						press(key);
					}}
					onpointerup={() => release(key)}
					onpointerleave={() => release(key)}
				>
					{key}
				</button>
			{/each}

			{#each blackKeys as black}
				<button
					class="absolute top-0 z-10 h-12 w-8 -translate-x-1/2 rounded-b border border-line text-[10px]"
					class:bg-accent={active.includes(black.key)}
					class:bg-canvas={!active.includes(black.key)}
					style:left={`${black.position}%`}
					aria-label={`Note ${black.key}`}
					onpointerdown={(event) => {
						event.preventDefault();
						press(black.key);
					}}
					onpointerup={() => release(black.key)}
					onpointerleave={() => release(black.key)}
				></button>
			{/each}
		</div>

		<div class="w-28"></div>
	</div>
</footer>
