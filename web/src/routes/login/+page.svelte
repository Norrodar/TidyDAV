<script lang="ts">
  import { goto } from '$app/navigation';
  import { api, ApiError } from '$lib/api';
  import { session } from '$lib/state/session.svelte';
  import { t, tSignInWith } from '$lib/i18n';

  let email = $state('');
  let password = $state('');
  let submitting = $state(false);
  let error = $state<string | null>(null);

  // Anonymous access: a key stands in for email and password.
  const keyAccess = $derived(session.accessMode !== 'auth');
  const passwordAccess = $derived(!session.oidcOnly && session.accessMode !== 'public');
  let key = $state('');
  let newKey = $state<string | null>(null);
  let copied = $state(false);

  async function run(action: () => Promise<void>) {
    submitting = true;
    error = null;
    try {
      await action();
    } catch (err) {
      error = err instanceof ApiError ? err.message : t('sign_in_failed');
    } finally {
      submitting = false;
    }
  }

  function submitKey(event: SubmitEvent) {
    event.preventDefault();
    run(async () => {
      session.apply(await api.loginWithAccessKey(key));
      await goto('/');
    });
  }

  const createKey = () =>
    run(async () => {
      newKey = (await api.createAccessKey()).secret;
    });

  async function copyKey() {
    try {
      await navigator.clipboard.writeText(newKey ?? '');
      copied = true;
    } catch {
      copied = false; // the key is on screen and can be selected
    }
  }

  async function enter() {
    await session.refresh();
    await goto('/');
  }

  function submit(event: SubmitEvent) {
    event.preventDefault();
    run(async () => {
      session.apply(await api.login(email, password));
      await goto('/');
    });
  }
</script>

<div class="auth">
  {#if newKey}
    <div class="card">
      <h1>{t('access_key_title')}</h1>
      <p class="subtitle">{t('access_key_warning')}</p>
      <code class="key">{newKey}</code>
      <button class="button button-secondary submit-btn" type="button" onclick={copyKey}>
        {copied ? t('copied') : t('access_key_copy')}
      </button>
      <button class="button submit-btn" type="button" onclick={enter}>
        {t('access_key_saved')}
      </button>
    </div>
  {:else}
    <div class="card">
      <h1>{t('sign_in')}</h1>
      <p class="subtitle">{t('welcome_back')}</p>

      {#if error}<p class="error" role="alert">{error}</p>{/if}

      {#if passwordAccess}
        <form onsubmit={submit}>
          <label>
            <span>{t('email')}</span>
            <input class="input" type="email" bind:value={email} autocomplete="username" required />
          </label>
          <label>
            <span>{t('password')}</span>
            <input
              class="input"
              type="password"
              bind:value={password}
              autocomplete="current-password"
              required
            />
          </label>

          <button class="button submit-btn" type="submit" disabled={submitting}>
            {submitting ? t('signing_in') : t('sign_in')}
          </button>
        </form>
      {/if}

      {#if session.oidcEnabled}
        {#if passwordAccess}
          <div class="divider"><span>{t('or')}</span></div>
        {/if}

        <a class="button sso-btn" class:button-secondary={passwordAccess} href="/auth/oidc/login">
          {tSignInWith(session.oidcDisplayName)}
        </a>
      {/if}

      {#if keyAccess}
        {#if passwordAccess || session.oidcEnabled}
          <div class="divider"><span>{t('or')}</span></div>
        {/if}
        <form onsubmit={submitKey}>
          <label>
            <span>{t('access_key')}</span>
            <input
              class="input"
              type="password"
              bind:value={key}
              autocomplete="current-password"
              required
            />
          </label>
          <button class="button button-secondary" type="submit" disabled={submitting}>
            {t('access_key_login')}
          </button>
        </form>
        <button
          class="button submit-btn new-key"
          type="button"
          onclick={createKey}
          disabled={submitting}
        >
          {t('access_key_new')}
        </button>
        <p class="hint">{t('access_key_new_hint')}</p>
      {/if}

      {#if session.registrationEnabled}
        <p class="hint">{t('no_account')} <a href="/register">{t('create_one')}</a></p>
      {/if}
      {#if session.mailEnabled && passwordAccess}
        <p class="hint"><a href="/reset/request">{t('forgot_password')}</a></p>
      {/if}
    </div>
  {/if}
</div>

<style>
  .auth {
    display: flex;
    justify-content: center;
    padding-top: var(--space-7);
  }

  .card {
    width: 100%;
    max-width: 380px;
  }

  h1 {
    font-size: var(--text-2xl);
  }

  .subtitle {
    margin: var(--space-2) 0 var(--space-6);
    color: var(--text-secondary);
    font-size: var(--text-sm);
  }

  form {
    display: flex;
    flex-direction: column;
    gap: var(--space-4);
  }

  label {
    display: flex;
    flex-direction: column;
    gap: var(--space-2);
    font-size: var(--text-sm);
    color: var(--text-secondary);
  }

  .submit-btn {
    margin-top: var(--space-2);
    width: 100%;
  }

  .sso-btn {
    width: 100%;
    margin-top: var(--space-2);
  }

  .new-key {
    margin-top: var(--space-4);
  }

  .key {
    display: block;
    padding: var(--space-3);
    border: 1px solid var(--separator);
    border-radius: var(--radius-md);
    font-family: var(--font-mono);
    font-size: var(--text-sm);
    overflow-wrap: anywhere;
    user-select: all;
  }

  .error {
    margin: 0 0 var(--space-4);
    color: var(--danger);
    font-size: var(--text-sm);
  }

  .divider {
    display: flex;
    align-items: center;
    gap: var(--space-3);
    margin: var(--space-5) 0;
    color: var(--text-tertiary);
    font-size: var(--text-xs);
  }

  .divider::before,
  .divider::after {
    content: '';
    flex: 1;
    height: 1px;
    background: var(--separator);
  }

  .hint {
    margin: var(--space-4) 0 0;
    text-align: center;
    color: var(--text-tertiary);
    font-size: var(--text-sm);
  }
</style>
