<script lang="ts">
	import '../app.css';
	import ModalHost from '$lib/components/ModalHost.svelte';
	import { ModalController, setModalContext } from '$lib/modal.svelte';

	let { children } = $props();

	const modal = new ModalController();
	setModalContext(modal);
</script>

{@render children()}
<ModalHost {modal} />