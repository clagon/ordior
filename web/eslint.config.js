import tsParser from '@typescript-eslint/parser';
import svelte from 'eslint-plugin-svelte';

export default [
	{
		ignores: ['.svelte-kit/**'],
	},
	...svelte.configs['flat/recommended'],
	{
		files: ['**/*.svelte'],
		languageOptions: {
			parserOptions: {
				parser: tsParser,
			},
		},
	},
];
