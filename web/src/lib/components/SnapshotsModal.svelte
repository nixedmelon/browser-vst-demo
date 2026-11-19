<script lang="ts">
	import { onMount } from 'svelte';
	import type { Session } from '$lib/session.svelte';
	import type { ModalController } from '$lib/modal.svelte';
	import { buildSnapshotShareURL, copyText } from '$lib/snapshotLink';

	let { session, modal }: { session: Session; modal: ModalController } = $props();

	let shareInfo = $state<{ id: string; url: string; copied: boolean } | null>(null);

	onMount(() => {
		void session.refreshSnapshots();
	});

	function formatSnapshotTime(value: string): string {
		const date = new Date(value);
		if (Number.isNaN(date.getTime())) return value;
		return date.toLocaleTimeString([], {
			hour: '2-digit',
			minute: '2-digit'
		});
	}

	function loadSnapshot(id: string): void {
		void session.loadSnapshot(id);
	}

	async function shareSnapshot(id: string): Promise<void> {
		const url = buildSnapshotShareURL(id);
		const copied = await copyText(url);
		shareInfo = { id, url, copied };
	}
</script>

<div class="mt-3 flex flex-col gap-2">
	{#if session.snapshots.length === 0}
		<p class="text-xs text-muted">No snapshots yet.</p>
	{:else}
		{#each session.snapshots as snapshot (snapshot.id)}
			<div class="flex items-center gap-3 rounded border border-line px-2 py-1.5">
				<div class="min-w-0 flex-1">
					<div class="text-xs">{formatSnapshotTime(snapshot.created_at)}</div>
				</div>
				<button
					class="rounded border border-line px-2 py-0.5 text-xs hover:border-accent disabled:cursor-not-allowed disabled:opacity-40"
					disabled={session.status !== 'ready' || session.snapshotBusy}
					onclick={() => loadSnapshot(snapshot.id)}
				>
					Load
				</button>
				<button
					class="rounded border border-line px-2 py-0.5 text-xs hover:border-accent"
					onclick={() => void shareSnapshot(snapshot.id)}
				>
					Share
				</button>
			</div>
		{/each}
	{/if}

	{#if session.snapshotError}
		<p class="text-xs text-danger">{session.snapshotError}</p>
	{/if}

	{#if shareInfo}
		<div class="rounded border border-line bg-raised px-2 py-1.5">
			<p class="text-xs text-muted">
				{shareInfo.copied ? 'Link copied to the clipboard.' : 'Copy this link:'}
			</p>
			<code class="mt-1 block select-all break-all text-[10px] text-fg">{shareInfo.url}</code>
		</div>
	{/if}
</div>
