<script lang="ts">
	import { onDestroy } from 'svelte';
	import type { Session } from '$lib/session.svelte';
	import type { Sequencer } from '$lib/sequencer.svelte';
	import {
		formatPosition,
		GRID_TICKS,
		MAX_BARS,
		MAX_BPM,
		MIN_BARS,
		MIN_BPM
	} from '$lib/sequence';
	import Piano from './Piano.svelte';
	import PianoRoll from './PianoRoll.svelte';

	let {
		session,
		target = '',
		sequencer
	}: { session: Session; target?: string; sequencer: Sequencer } = $props();

	let mode = $state<'manual' | 'roll'>('manual');

	let position = $derived(formatPosition(sequencer.playheadTick));

	$effect(() => {
		sequencer.setTarget(target ?? '');
	});

	onDestroy(() => sequencer.stop());

	function setMode(next: 'manual' | 'roll'): void {
		if (next === mode) return;
		if (mode === 'roll') sequencer.stop();
		mode = next;
	}

	function togglePlay(): void {
		if (sequencer.playing) sequencer.stop();
		else void sequencer.play();
	}

	function updateBpm(event: Event): void {
		const input = event.currentTarget as HTMLInputElement;
		sequencer.setBpm(input.valueAsNumber);
	}

	function updateBars(event: Event): void {
		const select = event.currentTarget as HTMLSelectElement;
		sequencer.setLengthBars(Number(select.value));
	}

	function updateLoop(event: Event): void {
		const input = event.currentTarget as HTMLInputElement;
		sequencer.loop = input.checked;
	}

	function scrub(event: Event): void {
		const input = event.currentTarget as HTMLInputElement;
		sequencer.seek(input.valueAsNumber);
	}
</script>

{#if mode === 'manual'}
	<Piano {session} {target} />
{:else}
	<section
		class="flex h-[min(70dvh,560px)] shrink-0 flex-col border-t border-line bg-surface pb-[env(safe-area-inset-bottom)]"
	>
		<div class="flex shrink-0 flex-wrap items-center gap-x-3 gap-y-1.5 px-2 py-1.5 text-xs">
			<button
				type="button"
				class="min-h-8 w-12 shrink-0 rounded border px-2 py-1 hover:border-accent"
				class:border-accent={sequencer.playing}
				class:text-accent={sequencer.playing}
				class:border-line={!sequencer.playing}
				onclick={togglePlay}
			>
				{sequencer.playing ? 'Stop' : 'Play'}
			</button>

			<span class="w-12 shrink-0 font-mono text-muted">{position}</span>

			<input
				class="min-w-24 flex-1"
				style="accent-color: var(--color-accent)"
				type="range"
				min="0"
				max={sequencer.lengthTicks}
				step={GRID_TICKS}
				value={sequencer.playheadTick}
				oninput={scrub}
				aria-label="Playhead"
			/>

			<label class="flex items-center gap-1 text-muted">
				BPM
				<input
					class="w-16"
					style="accent-color: var(--color-accent)"
					type="range"
					min={MIN_BPM}
					max={MAX_BPM}
					step="1"
					value={sequencer.sequence.bpm}
					oninput={updateBpm}
					aria-label="BPM"
				/>
				<span class="w-6 text-right font-mono text-fg">{sequencer.sequence.bpm}</span>
			</label>

			<label class="flex items-center gap-1 text-muted">
				Bars
				<select
					class="min-h-8 rounded border border-line bg-raised px-1 py-1 text-xs"
					value={sequencer.sequence.lengthBars}
					onchange={updateBars}
					aria-label="Length in bars"
				>
					{#each [MIN_BARS, 2, 4, MAX_BARS] as bars (bars)}
						<option value={bars}>{bars}</option>
					{/each}
				</select>
			</label>

			<label class="flex items-center gap-1 text-muted">
				<input type="checkbox" checked={sequencer.loop} onchange={updateLoop} />
				Loop
			</label>

			<button
				type="button"
				class="min-h-8 rounded border border-line px-2 py-1 text-xs hover:border-accent"
				onclick={() => setMode('manual')}
			>
				Keyboard
			</button>
		</div>

		<div class="min-h-0 flex-1">
			<PianoRoll {sequencer} />
		</div>
	</section>
{/if}
