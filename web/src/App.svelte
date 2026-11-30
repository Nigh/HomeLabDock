<script lang="ts">
  import { onMount } from 'svelte';

  type Node = { id: string; name: string; connected: boolean; last_seen: string };
  type View = 'topology' | 'hosts';
  type HostMetric = { collected_at: string; cpu_percent?: number; memory_total_bytes: number; memory_available_bytes: number; memory_used_percent: number; load_1: number; uptime_seconds: number; network_received_bytes: number; network_sent_bytes: number };
  let authenticated = $state(false);
  let password = $state('');
  let error = $state('');
  let nodes = $state<Node[]>([]);
  let view = $state<View>('topology');
  let filter = $state<'all' | 'online' | 'unknown'>('all');
  let query = $state('');
  let theme = $state<'xianii' | 'xianii-light'>('xianii');
  let selected = $state<string | null>(null);
  let latestMetric = $state<HostMetric | null>(null);
  let metricLoading = $state(false);
  let enrollDialog = $state<HTMLDialogElement>();
  let enrollmentName = $state('');
  let enrollmentToken = $state('');
  let enrollmentError = $state('');
  let creatingEnrollment = $state(false);
  let confirmingRevoke = $state(false);
  let updatedAt = $state<Date | null>(null);
  let loading = $state(true);

  const staleAfterMs = 90_000;
  const statusOf = (node: Node) => node.connected ? 'online' : Date.now() - new Date(node.last_seen).getTime() > staleAfterMs ? 'stale' : 'unknown';
  const filteredNodes = $derived(nodes.filter((node) => {
    const matchesText = node.name.toLowerCase().includes(query.trim().toLowerCase());
    const status = statusOf(node);
    const matchesState = filter === 'all' || (filter === 'online' && status === 'online') || (filter === 'unknown' && status !== 'online');
    return matchesText && matchesState;
  }));
  const onlineCount = $derived(nodes.filter((node) => node.connected).length);
  const unknownCount = $derived(nodes.length - onlineCount);
  const selectedNode = $derived(nodes.find((node) => node.id === selected) ?? null);

  async function refresh() {
    if (!authenticated || document.hidden) return;
    try {
      const response = await fetch('/api/nodes');
      if (response.status === 401) { authenticated = false; return; }
      if (!response.ok) throw new Error('Could not load node status.');
      const body: { schema_version: number; as_of: string; nodes: Node[] } = await response.json();
      nodes = body.nodes;
      updatedAt = new Date(body.as_of);
      if (selected && !nodes.some((node) => node.id === selected)) { selected = null; latestMetric = null; }
      if (selected) await loadSelectedMetrics(selected);
      confirmingRevoke = false;
      error = '';
    } catch {
      error = 'Status could not refresh. Check the server connection and try again.';
    } finally {
      loading = false;
    }
  }

  async function loadSelectedMetrics(nodeID: string) {
    metricLoading = true;
    try {
      const response = await fetch(`/api/metrics?node_id=${encodeURIComponent(nodeID)}&limit=1`);
      if (!response.ok) throw new Error('Metrics are not available.');
      const body: { points: HostMetric[] } = await response.json();
      latestMetric = body.points[0] ?? null;
    } catch {
      latestMetric = null;
    } finally {
      metricLoading = false;
    }
  }

  function chooseHost(nodeID: string) {
    confirmingRevoke = false;
    selected = selected === nodeID ? null : nodeID;
    latestMetric = null;
    if (selected) void loadSelectedMetrics(selected);
  }

  async function checkSession() {
    try {
      const response = await fetch('/api/me');
      authenticated = response.ok;
      if (authenticated) await refresh();
    } catch {
      error = 'HomeLabDock Server is not reachable.';
    } finally {
      loading = false;
    }
  }

  async function login(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    try {
      const response = await fetch('/api/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ token: password }),
      });
      if (!response.ok) throw new Error(response.status === 401 ? 'That administrator token was not accepted.' : 'Sign in failed. Try again.');
      password = '';
      authenticated = true;
      await refresh();
    } catch (reason) {
      error = reason instanceof Error ? reason.message : 'Sign in failed. Try again.';
    }
  }

  async function logout() {
    await fetch('/api/logout', { method: 'POST' });
    authenticated = false;
    nodes = [];
    selected = null;
  }

  function openEnrollment() {
    enrollmentName = '';
    enrollmentToken = '';
    enrollmentError = '';
    enrollDialog?.showModal();
  }

  async function createEnrollment(event: SubmitEvent) {
    event.preventDefault();
    creatingEnrollment = true;
    enrollmentError = '';
    try {
      const response = await fetch('/api/enrollment-tokens', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ node_name: enrollmentName.trim() }),
      });
      const body = await response.json();
      if (!response.ok) throw new Error(body.message ?? 'Could not create an enrollment token.');
      enrollmentToken = body.token;
      await refresh();
    } catch (reason) {
      enrollmentError = reason instanceof Error ? reason.message : 'Could not create an enrollment token.';
    } finally {
      creatingEnrollment = false;
    }
  }

  async function copyToken() {
    try { await navigator.clipboard.writeText(enrollmentToken); }
    catch { enrollmentError = 'Clipboard access is unavailable. Select and copy the token.'; }
  }

  async function revokeSelected() {
    if (!selectedNode) return;
    if (!confirmingRevoke) { confirmingRevoke = true; return; }
    const response = await fetch(`/api/nodes/${encodeURIComponent(selectedNode.id)}`, { method: 'DELETE' });
    if (!response.ok) { error = 'Could not revoke this Client. Try again.'; return; }
    selected = null;
    confirmingRevoke = false;
    await refresh();
  }

  function setTheme(next: 'xianii' | 'xianii-light') {
    theme = next;
    document.documentElement.dataset.theme = next;
    localStorage.setItem('homelabdock-theme', next);
  }

  function timeAgo(value: string) {
    const seconds = Math.max(0, Math.floor((Date.now() - new Date(value).getTime()) / 1000));
    if (seconds < 60) return `${seconds}s ago`;
    if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
    if (seconds < 86400) return `${Math.floor(seconds / 3600)}h ago`;
    return `${Math.floor(seconds / 86400)}d ago`;
  }

  onMount(() => {
    const stored = localStorage.getItem('homelabdock-theme');
    if (stored === 'xianii-light' || stored === 'xianii') setTheme(stored);
    void checkSession();
    const timer = window.setInterval(() => void refresh(), 15_000);
    const visible = () => { if (!document.hidden) void refresh(); };
    document.addEventListener('visibilitychange', visible);
    return () => { window.clearInterval(timer); document.removeEventListener('visibilitychange', visible); };
  });
</script>

<svelte:head>
  <title>{authenticated ? 'Infrastructure — HomeLabDock' : 'Sign in — HomeLabDock'}</title>
</svelte:head>

{#if !authenticated}
  <main class="auth-shell">
    <section class="login-panel" aria-labelledby="login-title">
      <a class="brand" href="/" aria-label="HomeLabDock home">
        <span class="brand-mark" aria-hidden="true"><svg viewBox="0 0 32 32" fill="none"><path d="M6 23.5V8.5h5.1l4.9 6.1 4.9-6.1H26v15h-5v-7.4l-5 5.8-5-5.8v7.4H6Z" stroke="currentColor" stroke-width="2.2" stroke-linejoin="round"/><circle cx="25.5" cy="25.5" r="2" fill="currentColor"/></svg></span>
        <span>HomeLabDock</span>
      </a>
      <div class="login-copy">
        <h1 id="login-title">Your infrastructure,<br />within reach.</h1>
        <p>Sign in to inspect your hosts and manage secure SSH access.</p>
      </div>
      <form onsubmit={login}>
        <label for="admin-token">Administrator token</label>
        <input id="admin-token" type="password" autocomplete="current-password" bind:value={password} required placeholder="Enter your server token" />
        <button class="primary-button" type="submit" disabled={!password || loading}>Sign in <svg viewBox="0 0 20 20" aria-hidden="true"><path d="M4 10h11m-4-4 4 4-4 4"/></svg></button>
        {#if error}<p class="error-message" role="alert">{error}</p>{/if}
      </form>
      <p class="secure-note"><svg class="lock-icon" viewBox="0 0 20 20" aria-hidden="true"><rect x="4.5" y="8.5" width="11" height="8" rx="1.5"/><path d="M7 8.5V6a3 3 0 0 1 6 0v2.5"/></svg> Protected by an HTTP-only session</p>
    </section>
    <aside class="auth-aside" aria-hidden="true">
      <div class="auth-orbit orbit-one"></div><div class="auth-orbit orbit-two"></div>
      <div class="auth-center"><span class="center-dot"></span><span>CONTROL PLANE</span></div>
      <div class="auth-line line-one"></div><div class="auth-line line-two"></div><div class="auth-line line-three"></div>
      <div class="auth-node auth-node-one"></div><div class="auth-node auth-node-two"></div><div class="auth-node auth-node-three"></div>
      <div class="auth-aside-caption">One clear view of a distributed home lab.</div>
    </aside>
  </main>
{:else}
  <div class="app-shell">
    <aside class="sidebar">
      <a class="brand" href="/" aria-label="HomeLabDock home">
        <span class="brand-mark" aria-hidden="true"><svg viewBox="0 0 32 32" fill="none"><path d="M6 23.5V8.5h5.1l4.9 6.1 4.9-6.1H26v15h-5v-7.4l-5 5.8-5-5.8v7.4H6Z" stroke="currentColor" stroke-width="2.2" stroke-linejoin="round"/><circle cx="25.5" cy="25.5" r="2" fill="currentColor"/></svg></span>
        <span>HomeLabDock</span>
      </a>
      <div class="workspace-label">WORKSPACE</div>
      <nav aria-label="Primary navigation">
        <button class:active={view === 'topology'} onclick={() => view = 'topology'} aria-current={view === 'topology' ? 'page' : undefined}>
          <svg viewBox="0 0 20 20" aria-hidden="true"><circle cx="10" cy="4" r="2"/><circle cx="4" cy="15" r="2"/><circle cx="16" cy="15" r="2"/><path d="m9 6-4 7m6-7 4 7M6 15h8"/></svg>Topology
        </button>
        <button class:active={view === 'hosts'} onclick={() => view = 'hosts'} aria-current={view === 'hosts' ? 'page' : undefined}>
          <svg viewBox="0 0 20 20" aria-hidden="true"><rect x="3" y="3" width="14" height="5" rx="1"/><rect x="3" y="12" width="14" height="5" rx="1"/><path d="M6 5.5h.1m-.1 9h.1"/></svg>Hosts <span class="nav-count">{nodes.length}</span>
        </button>
      </nav>
      <div class="sidebar-bottom">
        <div class="server-chip"><span class="status-dot online"></span><div><strong>Server</strong><small>Connected locally</small></div></div>
        <button class="user-button" onclick={logout}><span class="user-avatar">OP</span><span class="user-meta"><strong>Operator</strong><small>Administrator</small></span><span class="logout-glyph" aria-hidden="true"><svg viewBox="0 0 20 20"><path d="M6 14 14 6m-7 0h7v7"/></svg></span></button>
      </div>
    </aside>

    <main class="main-area">
      <header class="topbar">
        <div class="breadcrumb"><span>Infrastructure</span><span class="crumb-separator">/</span><strong>{view === 'topology' ? 'Topology' : 'Hosts'}</strong></div>
        <div class="top-actions">
          <span class="live-state"><span class="status-dot online"></span>Server online</span>
          <button class="icon-button theme-button" aria-label={theme === 'xianii' ? 'Switch to light theme' : 'Switch to dark theme'} title={theme === 'xianii' ? 'Switch to light theme' : 'Switch to dark theme'} onclick={() => setTheme(theme === 'xianii' ? 'xianii-light' : 'xianii')}>
            {#if theme === 'xianii'}<svg viewBox="0 0 20 20" aria-hidden="true"><circle cx="10" cy="10" r="3.5"/><path d="M10 2v2m0 12v2M2 10h2m12 0h2M4.3 4.3l1.4 1.4m8.6 8.6 1.4 1.4m0-11.4-1.4 1.4m-8.6 8.6-1.4 1.4"/></svg>{:else}<svg viewBox="0 0 20 20" aria-hidden="true"><path d="M16.5 12.7A7 7 0 0 1 7.3 3.5a7 7 0 1 0 9.2 9.2Z"/></svg>{/if}
          </button>
        </div>
      </header>

      <section class="content-wrap">
        <div class="page-heading">
          <div><h1>{view === 'topology' ? 'Infrastructure map' : 'Hosts'}</h1><p>See which hosts are connected to your HomeLabDock Server.</p></div>
          <div class="heading-actions">
          <button class="enroll-button" onclick={openEnrollment}><svg viewBox="0 0 20 20" aria-hidden="true"><path d="M10 4v12M4 10h12"/></svg><span>Enroll host</span></button>
          <button class="refresh-button" onclick={() => void refresh()} disabled={loading} aria-label="Refresh host status"><svg viewBox="0 0 20 20" aria-hidden="true"><path d="M16 10a6 6 0 0 1-10.2 4.2M4 10a6 6 0 0 1 10.2-4.2M4 14v-3h3m9-5v3h-3"/></svg><span>Refresh</span></button>
          </div>
        </div>

        {#if error}<div class="inline-alert" role="status"><span class="alert-mark">!</span><span>{error}</span><button aria-label="Dismiss message" onclick={() => error = ''}><svg viewBox="0 0 20 20" aria-hidden="true"><path d="m5 5 10 10M15 5 5 15"/></svg></button></div>{/if}

        <section class="overview-strip" aria-label="Host status summary">
          <div class="overview-item"><span class="overview-label">MANAGED HOSTS</span><strong>{nodes.length.toString().padStart(2, '0')}</strong></div>
          <span class="overview-divider"></span>
          <div class="overview-item"><span class="overview-label">CONNECTED</span><strong class="metric-online"><i class="status-dot online"></i>{onlineCount.toString().padStart(2, '0')}</strong></div>
          <span class="overview-divider"></span>
          <div class="overview-item"><span class="overview-label">UNKNOWN / STALE</span><strong class="metric-muted"><i class="status-dot unknown"></i>{unknownCount.toString().padStart(2, '0')}</strong></div>
          <div class="overview-updated"><span>OBSERVED</span><strong>{updatedAt ? updatedAt.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '—'}</strong></div>
        </section>

        <div class="map-toolbar">
          <div class="view-tabs" role="tablist" aria-label="Infrastructure views">
            <button role="tab" aria-selected={view === 'topology'} class:selected-tab={view === 'topology'} onclick={() => view = 'topology'}>Map view</button>
            <button role="tab" aria-selected={view === 'hosts'} class:selected-tab={view === 'hosts'} onclick={() => view = 'hosts'}>List view <span>{nodes.length}</span></button>
          </div>
          <div class="map-tools">
            <label class="search-field"><svg viewBox="0 0 20 20" aria-hidden="true"><circle cx="8.8" cy="8.8" r="5.5"/><path d="m13 13 4 4"/></svg><span class="sr-only">Search hosts</span><input bind:value={query} placeholder="Search hosts" /></label>
            <label class="filter-select"><span class="sr-only">Filter host state</span><select bind:value={filter}><option value="all">All states</option><option value="online">Online</option><option value="unknown">Unknown / stale</option></select></label>
          </div>
        </div>

        {#if loading && nodes.length === 0}
          <div class="empty-surface loading-surface"><span class="loading-mark"></span><p>Loading observed host state…</p></div>
        {:else if nodes.length === 0}
          <section class="empty-surface" aria-labelledby="empty-title">
            <div class="empty-diagram" aria-hidden="true"><span class="empty-server"><i></i><i></i><i></i></span><span class="empty-link"></span><span class="empty-host"><i></i><i></i></span></div>
            <h2 id="empty-title">No hosts connected yet</h2>
            <p>Enroll a HomeLabDock Client on a host. It will connect outbound and appear here when the first observation arrives.</p>
            <span class="empty-hint">Your existing services keep running if this server is offline.</span>
          </section>
        {:else if filteredNodes.length === 0}
          <section class="empty-filter"><h2>No matching hosts</h2><p>Try another name or state filter.</p><button class="text-button" onclick={() => { query = ''; filter = 'all'; }}>Clear filters</button></section>
        {:else if view === 'topology'}
          <section class="topology-panel" aria-label="Observed host connectivity map">
            <div class="topology-heading"><div><h2>Management connections</h2><p>Current Client connections to this Server</p></div><span class="edge-key"><i></i>Observed WebSocket</span></div>
            <div class="topology-canvas">
              <div class="map-grid" aria-hidden="true"></div>
              <svg class="connection-lines" viewBox="0 0 1000 500" preserveAspectRatio="none" aria-hidden="true">
                {#each filteredNodes as node, i (node.id)}
                  {@const x = filteredNodes.length === 1 ? 500 : 100 + i * (800 / (filteredNodes.length - 1))}
                  <path class:line-online={statusOf(node) === 'online'} class:line-unknown={statusOf(node) !== 'online'} d={`M ${x} 134 C ${x} 220, 500 250, 500 330`} />
                {/each}
              </svg>
              <div class="node-row">
                {#each filteredNodes as node (node.id)}
                  {@const status = statusOf(node)}
                  <button class="host-node" class:node-selected={selected === node.id} onclick={() => chooseHost(node.id)} aria-pressed={selected === node.id}>
                    <span class="node-glyph"><svg viewBox="0 0 24 24" aria-hidden="true"><rect x="4" y="3" width="16" height="7" rx="1.5"/><rect x="4" y="14" width="16" height="7" rx="1.5"/><path d="M7 6.5h.1M7 17.5h.1M11 6.5h6M11 17.5h6"/></svg></span>
                    <span class="node-label"><strong>{node.name}</strong><span><i class:online={status === 'online'} class:unknown={status !== 'online'} class="status-dot"></i>{status === 'online' ? 'Connected' : status === 'stale' ? 'Stale observation' : 'Unknown'}</span></span>
                  </button>
                {/each}
              </div>
              <div class="server-node"><span class="server-node-mark"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 18V6h4l3 4 3-4h4v12h-4v-5l-3 3-3-3v5H5Z"/></svg></span><span><strong>HomeLabDock Server</strong><small>Control plane</small></span><i class="status-dot online"></i></div>
            </div>
            <div class="map-legend"><span><i class="status-dot online"></i>Connected now</span><span><i class="status-dot unknown"></i>State unavailable</span><small>Map shows observed management transport only; service dependencies are not configured here.</small></div>
          </section>
        {:else}
          <section class="host-table" aria-label="Managed hosts">
            <div class="table-head"><span>HOST</span><span>CONNECTION</span><span>LAST OBSERVATION</span><span></span></div>
            {#each filteredNodes as node (node.id)}
              {@const status = statusOf(node)}
              <button class="host-row" onclick={() => chooseHost(node.id)} aria-pressed={selected === node.id}>
                <span class="host-name"><span class="node-glyph"><svg viewBox="0 0 24 24" aria-hidden="true"><rect x="4" y="3" width="16" height="7" rx="1.5"/><rect x="4" y="14" width="16" height="7" rx="1.5"/><path d="M7 6.5h.1M7 17.5h.1"/></svg></span><strong>{node.name}</strong></span>
                <span class="state-label"><i class:online={status === 'online'} class:unknown={status !== 'online'} class="status-dot"></i>{status === 'online' ? 'Connected' : status === 'stale' ? 'Stale' : 'Unknown'}</span>
                <span class="last-seen"><span>{timeAgo(node.last_seen)}</span><time datetime={node.last_seen}>{new Date(node.last_seen).toLocaleString()}</time></span>
                <span class="row-arrow" aria-hidden="true"><svg viewBox="0 0 20 20"><path d="M6 14 14 6m-7 0h7v7"/></svg></span>
              </button>
            {/each}
          </section>
        {/if}

        {#if selectedNode}
          <aside class="detail-panel" aria-label="Selected host details">
            <div><span class="detail-kicker">HOST DETAILS</span><h2>{selectedNode.name}</h2></div>
            <button class="icon-button close-detail" aria-label="Close host details" onclick={() => { selected = null; confirmingRevoke = false; }}><svg viewBox="0 0 20 20" aria-hidden="true"><path d="m5 5 10 10M15 5 5 15"/></svg></button>
            <dl><div><dt>Connection</dt><dd><i class:online={selectedNode.connected} class:unknown={!selectedNode.connected} class="status-dot"></i>{selectedNode.connected ? 'Connected' : 'Unknown'}</dd></div><div><dt>Last observation</dt><dd>{new Date(selectedNode.last_seen).toLocaleString()}</dd></div><div><dt>Stable identifier</dt><dd class="mono-value">{selectedNode.id}</dd></div></dl>
            <section class="metric-section" aria-label="Latest host metrics">
              <div class="metric-heading"><h3>Latest host sample</h3><span>{latestMetric ? timeAgo(latestMetric.collected_at) : ''}</span></div>
              {#if metricLoading}<p class="metric-empty">Loading metrics…</p>
              {:else if latestMetric}
                <div class="resource-grid"><div><span>CPU</span><strong>{latestMetric.cpu_percent == null ? '—' : `${latestMetric.cpu_percent.toFixed(1)}%`}</strong></div><div><span>MEMORY</span><strong>{latestMetric.memory_used_percent.toFixed(1)}%</strong></div><div><span>LOAD / 1M</span><strong>{latestMetric.load_1.toFixed(2)}</strong></div><div><span>UPTIME</span><strong>{Math.floor(latestMetric.uptime_seconds / 3600)}h</strong></div></div>
                <p class="metric-timestamp">Observed {new Date(latestMetric.collected_at).toLocaleString()}</p>
              {:else}<p class="metric-empty">No host metric sample received yet.</p>{/if}
            </section>
            <p class="detail-note">Service discovery and disk-capacity metrics are not available in this Client build.</p>
            <div class="revoke-actions">
              {#if confirmingRevoke}<p>This immediately revokes this Client credential.</p><button class="cancel-button" onclick={() => confirmingRevoke = false}>Cancel</button>{/if}
              <button class="revoke-button" onclick={() => void revokeSelected()}>{confirmingRevoke ? 'Confirm revoke' : 'Revoke Client access'}</button>
            </div>
          </aside>
        {/if}

        <footer class="page-footer"><span>HomeLabDock keeps services independent of this control plane.</span><span>Refreshes every 15 seconds{updatedAt ? ` · updated ${timeAgo(updatedAt.toISOString())}` : ''}</span></footer>
      </section>
      <dialog class="enroll-dialog" bind:this={enrollDialog} aria-labelledby="enroll-title">
        <div class="dialog-header"><div><span class="detail-kicker">NEW MANAGED HOST</span><h2 id="enroll-title">Enroll a Client</h2></div><button class="icon-button" aria-label="Close" onclick={() => enrollDialog?.close()}><svg viewBox="0 0 20 20" aria-hidden="true"><path d="m5 5 10 10M15 5 5 15"/></svg></button></div>
        {#if !enrollmentToken}
          <form class="enroll-form" onsubmit={createEnrollment}>
            <label for="node-name">Host name</label><input id="node-name" bind:value={enrollmentName} maxlength="128" pattern={"[A-Za-z0-9][A-Za-z0-9._-]{0,127}"} required placeholder="e.g. cn-vps" aria-describedby="node-name-help" />
            <p id="node-name-help">Use letters, numbers, dots, underscores, or dashes.</p>
            <p>Creates a single-use token for this host. It expires in 30 minutes and is shown once.</p>
            {#if enrollmentError}<p class="error-message" role="alert">{enrollmentError}</p>{/if}
            <button class="primary-button" type="submit" disabled={!enrollmentName.trim() || creatingEnrollment}>{creatingEnrollment ? 'Creating token…' : 'Create enrollment token'}</button>
          </form>
        {:else}
          <div class="token-result"><p>Use this token as <code>HOMELABDOCK_ENROLLMENT_TOKEN</code> in the Client environment. It is scoped to <strong>{enrollmentName}</strong> and expires in 30 minutes.</p><label for="issued-token">Single-use enrollment token</label><textarea id="issued-token" readonly rows="3" bind:value={enrollmentToken}></textarea><button class="copy-button" onclick={() => void copyToken()}><svg viewBox="0 0 20 20" aria-hidden="true"><rect x="7" y="6" width="9" height="11" rx="1"/><path d="M12 6V4H4v10h3"/></svg>Copy token</button><p class="token-warning">After enrollment, the Client stores a separate persistent credential in its data volume. Keep this token out of Git and shell history.</p>{#if enrollmentError}<p class="error-message" role="alert">{enrollmentError}</p>{/if}</div>
        {/if}
      </dialog>
    </main>
  </div>
{/if}
