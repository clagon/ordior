<script lang="ts">
	let sections = $state(['Design', 'Issues', 'Runs']);
</script>

<svelte:head>
	<title>Ordior</title>
	<meta name="description" content="Ordior application foundation" />
</svelte:head>

<main>
	<header>
		<p class="eyebrow">APPLICATION FOUNDATION</p>
		<h1>Ordior</h1>
		<p>人間主導の開発オーケストレーター</p>
	</header>

	<section aria-labelledby="areas-title">
		<h2 id="areas-title">画面構成</h2>
		<ul>
			{#each sections as section (section)}
				<li><span>{section}</span><span class="status">未実装</span></li>
			{/each}
		</ul>
	</section>

	<p class="notice">基盤確認用の画面です。認証、保存、エージェント実行、GitHub連携はまだ利用できません。</p>
</main>

<style>
	main {
		width: min(100% - 2rem, 48rem);
		margin: 0 auto;
		padding: 4rem 0;
	}

	header,
	.notice,
	.status {
		color: var(--color-muted);
	}

	.eyebrow {
		color: var(--color-accent);
		font-size: 0.75rem;
		font-weight: 700;
		letter-spacing: 0.12em;
	}

	h1 {
		margin: 0.4rem 0;
		font-size: clamp(2.5rem, 8vw, 4rem);
		letter-spacing: -0.05em;
	}

	section {
		padding: 1.5rem;
		border: 1px solid var(--color-border);
		border-radius: 0.75rem;
		background: var(--color-surface);
	}

	h2 {
		font-size: 1rem;
	}

	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}

	li {
		display: flex;
		justify-content: space-between;
		padding: 0.75rem 0;
		border-top: 1px solid var(--color-border);
	}

	.notice {
		line-height: 1.7;
	}
</style>
