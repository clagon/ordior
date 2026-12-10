import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vite';

export default defineConfig({
	plugins: [
		sveltekit({
			adapter: adapter({
				assets: '../internal/site/dist',
				fallback: '200.html',
				pages: '../internal/site/dist',
			}),
		}),
	],
});
