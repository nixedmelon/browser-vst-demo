<script lang="ts">
	import type { Session } from '$lib/session.svelte';
	import SnapshotsModal from '$lib/components/SnapshotsModal.svelte';
	import { getModalContext } from '$lib/modal.svelte';

	let { session }: { session: Session } = $props();

	const modal = getModalContext();

	function openSnapshots(): void {
		modal.show({
			id: 'snapshots',
			title: 'Snapshots',
			component: SnapshotsModal,
			props: { session, modal },
			dismissible: true
		});
	}
</script>

<header class="flex flex-col sm:flex-row items-center justify-between gap-3 py-2 px-4">
	<div class="text-sm font-semibold">VST.run</div>

	<div class="grid grid-rows-1 grid-cols-2 sm:grid-cols-4 gap-2">
		<button
			class="rounded border border-zinc-700 bg-raised px-2 py-1 text-xs hover:border-accent disabled:cursor-not-allowed disabled:opacity-40"
			onclick={() => session.saveSnapshot()}
			disabled={session.status !== 'ready' || session.snapshotBusy}
		>
			{session.snapshotBusy ? 'Working...' : 'Take snapshot'}
		</button>

		<button
			class="rounded border border-zinc-700 bg-raised px-2 py-1 text-xs hover:border-accent"
			onclick={openSnapshots}
		>
			Snapshots ({session.snapshots.length})
		</button>

		<div class="flex items-center gap-2">
			<span class="text-xs text-muted">output</span>
			<div class="h-1.5 w-24 overflow-hidden rounded-full bg-raised">
				<div
					class="h-full bg-accent transition-[width] duration-75"
					style:width={`${Math.min(session.master * 200, 100)}%`}
				></div>
			</div>
		</div>

		<label class="flex min-h-11 items-center gap-2 sm:min-h-0">
			<span class="text-xs text-muted">vol</span>
			<input
				class="h-11 w-32 sm:h-8 sm:w-24"
				style="accent-color: var(--color-accent)"
				type="range"
				min="0"
				max="100"
				step="1"
				value={Math.round(session.volume * 100)}
				oninput={(event) => session.setVolume(Number(event.currentTarget.value) / 100)}
				aria-label="Output volume"
			/>
			<span class="w-9 text-right text-xs">{Math.round(session.volume * 100)}%</span>
		</label>
	</div>
</header>
