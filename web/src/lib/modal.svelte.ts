import { getContext, setContext } from 'svelte';
import type { Component, Snippet } from 'svelte';

export type ModalOptions = {
	id?: string;
	title?: string;
	message?: string;
	component?: Component<any>;
	props?: Record<string, any>;
	content?: Snippet;
	dismissible?: boolean;
	dismissLabel?: string;
	onDismiss?: () => void;
};

export type ModalEntry = ModalOptions & { id: string };

const modalContextKey = Symbol('modal');

export class ModalController {
	current = $state<ModalEntry | null>(null);

	show(options: ModalOptions): string {
		const id = options.id ?? 'modal';
		this.current = { ...options, id };
		return id;
	}

	dismiss(id?: string): boolean {
		const entry = this.current;
		if (!entry) return false;
		if (id !== undefined && entry.id !== id) return false;

		this.current = null;
		entry.onDismiss?.();
		return true;
	}
}

export function setModalContext(controller: ModalController): void {
	setContext(modalContextKey, controller);
}

export function getModalContext(): ModalController {
	const controller = getContext<ModalController | undefined>(modalContextKey);
	if (!controller) {
		throw new Error('modal context is not available');
	}
	return controller;
}
