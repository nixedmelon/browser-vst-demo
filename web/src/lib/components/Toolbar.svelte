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

<header class="flex items-center gap-3 py-2">
	<div class="text-sm font-semibold">VST.run</div>

	<div class="ml-auto flex items-center gap-2">
		<button
			class="rounded border font-mono border-zinc-700 bg-raised px-2 py-1 text-xs hover:border-accent disabled:cursor-not-allowed disabled:opacity-40"
			onclick={() => session.saveSnapshot()}
			disabled={session.status !== 'ready' || session.snapshotBusy}
		>
			{session.snapshotBusy ? 'Working...' : 'Take snapshot'}
		</button>

		<button
			class="rounded border font-mono border-zinc-700 bg-raised px-2 py-1 text-xs hover:border-accent"
			onclick={openSnapshots}
		>
			Snapshots ({session.snapshots.length})
		</button>

		<div class="ml-3 flex items-center gap-2">
			<span class="text-xs text-muted">master</span>
			<div class="h-1.5 w-24 overflow-hidden rounded-full bg-raised">
				<div
					class="h-full bg-accent transition-[width] duration-75"
					style:width={`${Math.min(session.master * 200, 100)}%`}
				></div>
			</div>
		</div>
	</div>
</header>
