import { sveltekit } from '@sveltejs/kit/vite';
import tailwindcss from '@tailwindcss/vite';
import { defineConfig } from 'vite';

export default defineConfig({
	plugins: [sveltekit(), tailwindcss()],
	server: {
		port: 5175,
		strictPort: true,
		proxy: {
			'/api': {
				target: 'http://localhost:8080',
				ws: true
			}
		}
	},
	preview: {
		port: 4175,
		strictPort: true
	}
});
