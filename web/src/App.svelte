<script lang="ts">
  import { onMount } from 'svelte';
  import Fleet from './Fleet.svelte';
  import type { Status, Host as Node, HostMetric, DeclaredHost, DeclaredService, DeclaredConnection, ObservedService, ServiceMetric, HealthState, Discovery } from './fleet';
  import { counterRate, counterRatePath } from './metricRate';
  import { relatedActiveIssues, type OperationFile } from './operationLinks';
  import { nodeState } from './topologyLayout';

  type View = 'topology' | 'hosts' | 'logs' | 'inventory' | 'operations' | 'git' | 'settings';
  type OperationCategory = 'active' | 'runbooks' | 'decisions';
  type AuditEvent = { id: number; at: string; actor: string; action: string; target: string; outcome: string };
  type LogEntry = { id: string; timestamp: string; host: string; service: string; source: string; severity: string; message: string };
  type InventoryFiles = { 'hosts.yaml': string; 'services.yaml': string; 'connections.yaml': string };
  type ObservedServiceHistory = { observed_at: string; event_type: 'added' | 'changed' | 'removed'; service: ObservedService };
  type GitStatus = { remote: string; branch: string; local_revision: string; remote_revision: string; last_fetch?: string; last_push?: string; pending_changes: boolean; conflict: boolean; syncing: boolean; error?: string };
  type RuntimeSettings = { schema_version: number; log_retention_days: number; metric_retention_days: number; log_quota_bytes: number; log_maintenance_interval_seconds: number };
  type SettingsStatus = RuntimeSettings & { schema_version: number; secure_cookie: boolean; session_lifetime_seconds: number; workspace_path: string; git_remote_configured: boolean; git_remote: string; git_branch: string; git_settings_source: string; pending_git_restart: boolean; pending_git_remote: string; pending_git_branch: string; secrets_configured: boolean; secrets_status_unavailable?: boolean; pending_restart: boolean; pending_settings: RuntimeSettings; settings_source: string };
  let authenticated = $state(false);
  let password = $state('');
  let error = $state('');
  let hosts = $state.raw<Node[]>([]);
  const nodes = $derived(hosts.filter(host => host.id));
  let view = $state<View>('hosts');
  const titles = { hosts: 'Hosts & services', topology: 'Topology', logs: 'Logs', inventory: 'Inventory', operations: 'Operations', git: 'Git workspace', settings: 'Settings' };
  let moreMenu = $state<HTMLDialogElement>();
  let detailPanel = $state<HTMLDialogElement>();
  let detailTab = $state<'Resources' | 'Services' | 'Network' | 'Access'>('Resources');
  let statusRequest = 0;
  let metricRequest = 0;
  let refreshing = $state(false);
  let statusError = $state('');
  let filter = $state<'all' | 'online' | 'unknown'>('all');
  let query = $state('');
  let theme = $state<'xianii' | 'xianii-light'>('xianii');
  let selected = $state<string | null>(null);
  let terminalTarget = $state<{ host: string; user: string } | null>(null);
  let latestMetric = $state<HostMetric | null>(null);
  let metricHistory = $state<HostMetric[]>([]);
  let metricLoading = $state(false);
  let metricRange = $state<'1h' | '24h' | '7d' | '30d' | '365d'>('1h');
  let enrollDialog = $state<HTMLDialogElement>();
  let enrollmentName = $state('');
  let enrollmentToken = $state('');
  let enrollmentError = $state('');
  let creatingEnrollment = $state(false);
  let confirmingRevoke = $state(false);
  let requestingRotation = $state(false);
  let updatedAt = $state<Date | null>(null);
  let loading = $state(true);
  let logs = $state<LogEntry[]>([]);
  let logsLoading = $state(false);
  let logsLive = $state(false);
  let logsLiveMessage = $state('');
  let logSource: EventSource | null = null;
  let logQuery = $state('');
  let logHost = $state('');
  let logService = $state('');
  let logRange = $state<'1h' | '24h' | '7d' | '30d'>('1h');
  let logOffset = $state(0);
  let inventoryFiles = $state<InventoryFiles>({ 'hosts.yaml': '', 'services.yaml': '', 'connections.yaml': '' });
  let inventoryHosts = $state<DeclaredHost[]>([]);
  let inventoryServices = $state<DeclaredService[]>([]);
  let inventoryConnections = $state<DeclaredConnection[]>([]);
  let inventoryFile = $state<keyof InventoryFiles>('hosts.yaml');
  let savedFiles = $state.raw<InventoryFiles>();
  let inventoryLoading = $state(false);
  let inventorySaving = $state(false);
  let inventoryMessage = $state('');
  let gitStatus = $state<GitStatus | null>(null);
  let gitLoading = $state(false);
  let gitMessage = $state('');
  let settingsStatus = $state<SettingsStatus | null>(null);
  let settingsLoading = $state(false);
  let settingsSaving = $state(false);
  let settingsError = $state('');
  let settingsMessage = $state('');
  let gitSettingsSaving = $state(false);
  let gitSettingsError = $state('');
  let gitSettingsMessage = $state('');
  let adminTokenError = $state('');
  let adminTokenMessage = $state('');
  let currentAdminToken = $state('');
  let rotatedAdminToken = $state('');
  let settingsDraft = $state({ logRetentionDays: 30, metricRetentionDays: 30, logQuotaMiB: 10240, logMaintenanceMinutes: 60 });
  let gitSettingsDraft = $state({ remote: '', branch: 'main' });
  let discoveries = $state.raw<Discovery[]>([]);
  const discovery = $derived(discoveries.find(item => item.host === selectedNode?.name));
  const observedServices = $derived(discovery?.services ?? []);
  const observedServiceMetrics = $derived(discovery?.service_metrics ?? []);
  let observedServiceHistory = $state.raw<ObservedServiceHistory[]>([]);
  let serviceMetricHistory = $state<ServiceMetric[]>([]);
  let serviceMetricService = $state('');
  let serviceMetricLoading = $state(false);
  let serviceMetricRequest = 0;
  const serviceMetricsTruncated = $derived(discovery?.service_metrics_truncated);
  const serviceDetailsTruncated = $derived(discovery?.service_details_truncated);
  const observedConnections = $derived([...(discovery?.connections ?? [])].sort((a, b) => a.protocol.localeCompare(b.protocol) || a.local_port - b.local_port || a.state.localeCompare(b.state)));
  const networkTruncated = $derived(discovery?.network_truncated);
  const discoveryAt = $derived(discovery?.collected_at);
  const discoveryStatus = $derived(discovery?.collector_status ?? 'unknown');
  const discoveryError = $derived(discovery?.collector_error);
  let discoveryLoading = $state(false);
  let healthStates = $state.raw<HealthState[]>([]);
  let topologyCandidates = $state(false);
  let topologyModule = $state.raw<Promise<typeof import('./TopologyFlow.svelte')>>();
  let operationFiles = $state<OperationFile[]>([]);
  let operationCategory = $state<OperationCategory>('active');
  let operationPath = $state('');
  let operationName = $state('');
  let operationContent = $state('');
  let operationOriginal = $state('');
  let operationCreating = $state(false);
  let operationsLoading = $state(false);
  let operationsSaving = $state(false);
  let operationsMessage = $state('');
  let auditEvents = $state<AuditEvent[]>([]);
  let auditError = $state('');
  let auditLoading = $state(false);

  let settingsOriginal = $state({ logRetentionDays: 30, metricRetentionDays: 30, logQuotaMiB: 10240, logMaintenanceMinutes: 60 });
  let gitSettingsOriginal = $state({ remote: '', branch: 'main' });
  const inventoryDirty = $derived(savedFiles && (Object.keys(inventoryFiles) as (keyof InventoryFiles)[]).some(file => inventoryFiles[file] !== savedFiles?.[file]));
  const operationDirty = $derived(operationContent !== operationOriginal || (!operationPath && operationName.trim() !== ''));
  const storageSettingsDirty = $derived(settingsDraft.logRetentionDays !== settingsOriginal.logRetentionDays || settingsDraft.metricRetentionDays !== settingsOriginal.metricRetentionDays || settingsDraft.logQuotaMiB !== settingsOriginal.logQuotaMiB || settingsDraft.logMaintenanceMinutes !== settingsOriginal.logMaintenanceMinutes);
  const gitWorkspaceDirty = $derived(gitSettingsDraft.remote !== gitSettingsOriginal.remote || gitSettingsDraft.branch !== gitSettingsOriginal.branch);
  const settingsDirty = $derived(storageSettingsDirty || gitWorkspaceDirty);
  const serverStatus = $derived(statusError ? updatedAt ? 'stale' : 'unavailable' : updatedAt ? 'online' : 'checking');

  const staleAfterMs = 90_000;
  const metricRangeMs = { '1h': 3_600_000, '24h': 86_400_000, '7d': 604_800_000, '30d': 2_592_000_000, '365d': 31_536_000_000 };
  const statusOf = (node: Node) => nodeState(node, Date.now(), staleAfterMs);
  const onlineCount = $derived(nodes.filter((node) => node.connected).length);
  const selectedNode = $derived(nodes.find((node) => node.id === selected) ?? null);
  const selectedHost = $derived(inventoryHosts.find((host) => host.name === selectedNode?.name));
  const managementLinks = $derived(nodes.map((node) => ({ source: node.name, destination: 'homelabdock-server', state: statusOf(node), last_observation: node.last_seen })));

  async function refresh() {
    if (!authenticated || document.hidden) return;
    const request = ++statusRequest;
    refreshing = true;
    try {
      const response = await fetch('/api/status');
      if (request !== statusRequest) return;
      if (response.status === 401) { authenticated = false; return; }
      if (!response.ok) throw new Error('Status unavailable');
      const body: Status = await response.json();
      if (request !== statusRequest) return;
      hosts = body.hosts ?? [];
      inventoryHosts = hosts.flatMap(host => host.declared ?? []);
      inventoryServices = body.declared_services ?? [];
      inventoryConnections = body.declared_connections ?? [];
      discoveries = body.observed_services ?? [];
      for (const item of discoveries) item.services ??= [];
      healthStates = body.health_checks ?? [];
      updatedAt = validDate(body.as_of);
      statusError = '';
      if (selected && !selectedNode) selected = null;
      if (selected) loadDetail(selected);
      if (view === 'logs' && !logsLive) await loadLogs();
      if (view === 'git') await loadGitStatus();
      if (view === 'operations') await loadAudit();
    } catch {
      if (request === statusRequest) statusError = 'Refresh failed. Showing last known data. Check the server connection and retry.';
    } finally {
      if (request === statusRequest) { loading = false; refreshing = false; }
    }
  }

  function navigate(next: View) {
    moreMenu?.close();
    if (next === view || !allowViewChange(next)) return;
    selected = null;
    view = next;
    window.scrollTo(0, 0);
    if (next === 'topology') topologyModule ??= import('./TopologyFlow.svelte');
    if (next === 'logs') void loadLogs();
    if (next === 'inventory' && !inventoryLoading) void loadInventory();
    if (next === 'git') void loadGitStatus();
    if (next === 'settings') void loadSettings();
    if (next === 'operations') void loadOperations();
  }

  function showLogs(host: string, service: string) {
    logHost = host;
    logService = service;
    logQuery = '';
    logOffset = 0;
    logs = [];
    navigate('logs');
  }

  async function loadSettings() {
    settingsLoading = true;
    settingsError = '';
    try {
      const response = await fetch('/api/settings');
      if (response.status === 401) { authenticated = false; return; }
      if (!response.ok) throw new Error('Server settings are unavailable.');
      const loadedSettings: SettingsStatus = await response.json();
      settingsStatus = loadedSettings;
      const pending = loadedSettings.pending_settings;
      if (pending) settingsDraft = { logRetentionDays: pending.log_retention_days, metricRetentionDays: pending.metric_retention_days, logQuotaMiB: Math.round(pending.log_quota_bytes / 1024 ** 2), logMaintenanceMinutes: Math.round(pending.log_maintenance_interval_seconds / 60) };
      settingsOriginal = { ...settingsDraft };
      gitSettingsDraft = { remote: loadedSettings.pending_git_remote, branch: loadedSettings.pending_git_branch || 'main' };
      gitSettingsOriginal = { ...gitSettingsDraft };
    } catch (cause) {
      settingsError = cause instanceof Error ? cause.message : 'Server settings are unavailable.';
      settingsStatus = null;
    } finally { settingsLoading = false; }
  }

  async function saveSettings(event: SubmitEvent) {
    event.preventDefault();
    if (!settingsStatus) return;
    const decreasesRetention = settingsDraft.logRetentionDays < settingsStatus.log_retention_days || settingsDraft.metricRetentionDays < settingsStatus.metric_retention_days;
    if (decreasesRetention && !window.confirm('Shorter retention deletes older stored data after restart. Save this change?')) return;
    settingsSaving = true;
    settingsError = '';
    settingsMessage = '';
    try {
      const response = await fetch('/api/settings', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ schema_version: 1, log_retention_days: settingsDraft.logRetentionDays, metric_retention_days: settingsDraft.metricRetentionDays, log_quota_bytes: Math.round(settingsDraft.logQuotaMiB * 1024 ** 2), log_maintenance_interval_seconds: settingsDraft.logMaintenanceMinutes * 60, confirm_retention_decrease: decreasesRetention }) });
      if (!response.ok) throw new Error(await response.text() || 'Settings could not be saved.');
      settingsMessage = 'Saved for the next Server start.';
      await loadSettings();
    } catch (cause) { settingsError = cause instanceof Error ? cause.message : 'Settings could not be saved.'; }
    finally { settingsSaving = false; }
  }

  async function rotateAdminCredential(event: SubmitEvent) {
    event.preventDefault();
    settingsSaving = true;
    adminTokenError = '';
    adminTokenMessage = '';
    rotatedAdminToken = '';
    try {
      const response = await fetch('/api/settings/admin-token', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ current_token: currentAdminToken }) });
      if (!response.ok) throw new Error(await response.text() || 'Administrator token could not be rotated.');
      const result: { token: string } = await response.json();
      rotatedAdminToken = result.token;
      currentAdminToken = '';
      adminTokenMessage = 'Token rotated. Save the new value now; it will not be shown again.';
    } catch (cause) { adminTokenError = cause instanceof Error ? cause.message : 'Administrator token could not be rotated.'; }
    finally { settingsSaving = false; }
  }

  async function resetSettings() {
    if (!window.confirm(`Remove the saved Server policy${settingsDirty ? ' and discard unsaved Settings edits' : ''}? Environment values will apply after restart and may shorten retention.`)) return;
    settingsSaving = true;
    settingsError = '';
    settingsMessage = '';
    try {
      const response = await fetch('/api/settings?confirm_retention_decrease=true', { method: 'DELETE' });
      if (!response.ok) throw new Error(await response.text() || 'Saved settings could not be removed.');
      settingsMessage = 'Saved values cleared; environment values will apply after restart.';
      await loadSettings();
    } catch (cause) { settingsError = cause instanceof Error ? cause.message : 'Saved settings could not be removed.'; }
    finally { settingsSaving = false; }
  }

  async function saveGitWorkspaceSettings(event: SubmitEvent) {
    event.preventDefault();
    gitSettingsSaving = true;
    gitSettingsError = '';
    gitSettingsMessage = '';
    try {
      const response = await fetch('/api/settings/git', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ schema_version: 1, remote: gitSettingsDraft.remote.trim(), branch: gitSettingsDraft.branch.trim() }) });
      if (!response.ok) throw new Error(await response.text() || 'Git settings could not be saved.');
      gitSettingsMessage = 'Git remote and branch saved for the next Server start.';
      await loadSettings();
    } catch (cause) { gitSettingsError = cause instanceof Error ? cause.message : 'Git settings could not be saved.'; }
    finally { gitSettingsSaving = false; }
  }

  async function resetGitWorkspaceSettings() {
    if (settingsDirty && !window.confirm('Discard unsaved Settings edits and use the environment Git values?')) return;
    gitSettingsSaving = true;
    gitSettingsError = '';
    gitSettingsMessage = '';
    try {
      const response = await fetch('/api/settings/git', { method: 'DELETE' });
      if (!response.ok) throw new Error(await response.text() || 'Saved Git settings could not be removed.');
      gitSettingsMessage = 'Environment Git settings will apply after restart.';
      await loadSettings();
    } catch (cause) { gitSettingsError = cause instanceof Error ? cause.message : 'Saved Git settings could not be removed.'; }
    finally { gitSettingsSaving = false; }
  }

  async function loadOperations(selectFirst = true) {
    operationsLoading = true;
    operationsMessage = '';
    try {
      const response = await fetch('/api/operations');
      if (!response.ok) throw new Error('Could not load operational knowledge.');
      const body: { files?: OperationFile[] | null } = await response.json();
      operationFiles = body.files ?? [];
      void loadAudit();
      const current = operationFiles.some((file) => file.path === operationPath);
      if (selectFirst && !operationPath && !operationName) {
        const first = operationFiles.find((file) => file.path.startsWith(`${operationCategory}/`));
        if (first) await openOperation(first.path);
      } else if (operationPath && !current) {
        operationPath = ''; operationName = ''; operationContent = ''; operationOriginal = ''; operationCreating = false;
      }
    } catch (reason) {
      operationsMessage = reason instanceof Error ? reason.message : 'Could not load operational knowledge.';
    } finally { operationsLoading = false; }
  }

  async function loadAudit() {
    auditLoading = true;
    auditError = '';
    try {
      const response = await fetch('/api/audit?limit=100');
      if (response.status === 401) { authenticated = false; return; }
      if (!response.ok) throw new Error('Audit history is unavailable.');
      const body: { events?: AuditEvent[] | null } = await response.json();
      auditEvents = body.events ?? [];
    } catch (reason) {
      auditError = reason instanceof Error ? reason.message : 'Audit history is unavailable.';
    } finally { auditLoading = false; }
  }

  async function openOperation(path: string) {
    const response = await fetch(`/api/operations/${path}`);
    if (!response.ok) throw new Error('Could not read this Markdown file.');
    const body: { path: string; content: string } = await response.json();
    operationPath = body.path;
    operationCategory = body.path.split('/')[0] as OperationCategory;
    operationName = body.path.split('/')[1].replace(/\.md$/, '');
    operationContent = body.content;
    operationOriginal = body.content;
    operationCreating = false;
    operationsMessage = '';
  }

  async function selectOperation(path: string) {
    if (operationDirty && !confirm('Discard unsaved Markdown changes?')) return false;
    try { await openOperation(path); return true; }
    catch (reason) { operationsMessage = reason instanceof Error ? reason.message : 'Could not read this Markdown file.'; return false; }
  }

  async function openActiveIssue(path: string) {
    if (await selectOperation(path)) navigate('operations');
  }

  function newOperation() {
    if (operationDirty && !confirm('Discard unsaved Markdown changes?')) return;
    operationPath = ''; operationName = ''; operationContent = ''; operationOriginal = '';
    operationCreating = true;
    operationsMessage = 'New Markdown file. Choose a name and save.';
  }

  function chooseOperationCategory(category: OperationCategory) {
    if (operationDirty && !confirm('Discard unsaved Markdown changes?')) return;
    operationCategory = category;
    operationPath = ''; operationName = ''; operationContent = ''; operationOriginal = '';
    operationCreating = false;
    void loadOperations();
  }

  async function saveOperation() {
    const slug = operationName.trim();
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,123}$/.test(slug)) {
      operationsMessage = 'Use a filename with letters, numbers, dots, underscores, or dashes.';
      return;
    }
    operationsSaving = true;
    try {
      const path = `${operationCategory}/${slug}.md`;
      if (!operationPath && operationFiles.some((file) => file.path === path) && !confirm(`Replace ${path}?`)) return;
      const response = await fetch(`/api/operations/${path}`, { method: 'PUT', headers: { 'Content-Type': 'text/plain' }, body: operationContent });
      if (!response.ok) throw new Error(await response.text() || 'Could not save Markdown file.');
      operationPath = path;
      operationOriginal = operationContent;
      operationCreating = false;
      operationsMessage = 'Saved. Git sync includes this file after its secret scan.';
      await loadOperations(false);
    } catch (reason) { operationsMessage = reason instanceof Error ? reason.message : 'Could not save Markdown file.'; }
    finally { operationsSaving = false; }
  }

  async function deleteOperation() {
    if (!operationPath || !confirm(`Delete ${operationPath}?`)) return;
    operationsSaving = true;
    try {
      const response = await fetch(`/api/operations/${operationPath}`, { method: 'DELETE' });
      if (!response.ok) throw new Error(await response.text() || 'Could not delete Markdown file.');
      operationPath = ''; operationName = ''; operationContent = ''; operationOriginal = '';
      operationCreating = false;
      operationsMessage = 'Deleted. Git history retains the prior version after synchronization.';
      await loadOperations(false);
    } catch (reason) { operationsMessage = reason instanceof Error ? reason.message : 'Could not delete Markdown file.'; }
    finally { operationsSaving = false; }
  }

  async function loadLogs(offset = logOffset) {
    logsLoading = true;
    try {
      const until = new Date();
      const params = new URLSearchParams({ limit: '100', offset: String(offset), since: new Date(until.getTime() - logRangeMs()).toISOString(), until: until.toISOString() });
      if (logHost) params.set('host', logHost);
      if (logService.trim()) params.set('service', logService.trim());
      if (logQuery.trim()) params.set('q', logQuery.trim());
      const response = await fetch(`/api/logs?${params}`);
      if (!response.ok) throw new Error('Could not load logs.');
      const body: { logs?: LogEntry[] | null } = await response.json();
      logs = body.logs ?? [];
      logOffset = offset;
    } catch (reason) {
      error = reason instanceof Error ? reason.message : 'Could not load logs.';
    } finally {
      logsLoading = false;
    }
  }

  function logRangeMs() {
    return ({ '1h': 60 * 60_000, '24h': 24 * 60 * 60_000, '7d': 7 * 24 * 60 * 60_000, '30d': 30 * 24 * 60 * 60_000 })[logRange];
  }

  function exportLogs() {
    const until = new Date();
    const params = new URLSearchParams({ since: new Date(until.getTime() - logRangeMs()).toISOString(), until: until.toISOString() });
    if (logHost) params.set('host', logHost);
    if (logService.trim()) params.set('service', logService.trim());
    if (logQuery.trim()) params.set('q', logQuery.trim());
    const link = document.createElement('a');
    link.href = `/api/logs/export?${params}`;
    link.download = `homelabdock-logs-${new Date().toISOString().replaceAll(':', '-')}.jsonl`;
    link.click();
  }

  function startLogTail() {
    logSource?.close();
    logSource = null;
    if (!logsLive) return;
    const params = new URLSearchParams();
    if (logHost) params.set('host', logHost);
    if (logService.trim()) params.set('service', logService.trim());
    if (logQuery.trim()) params.set('q', logQuery.trim());
    const source = new EventSource(`/api/logs/tail?${params}`);
    logSource = source;
    logsLiveMessage = 'Connecting…';
    source.onopen = () => { logsLiveMessage = 'Live · new records'; };
    source.onerror = () => { logsLiveMessage = 'Reconnecting…'; };
    source.addEventListener('log', (event) => {
      const entry = JSON.parse((event as MessageEvent<string>).data) as LogEntry;
      const key = `${entry.host}:${entry.id}`;
      if (logs.some((item) => `${item.host}:${item.id}` === key)) return;
      logs = [...logs, entry].sort((a, b) => b.timestamp.localeCompare(a.timestamp)).slice(0, 500);
      logOffset = 0;
    });
  }

  async function loadGitStatus() {
    gitLoading = true;
    gitMessage = '';
    try {
      const response = await fetch('/api/git/status');
      if (!response.ok) throw new Error('Could not load Git synchronization status.');
      gitStatus = await response.json();
    } catch (reason) {
      gitMessage = reason instanceof Error ? reason.message : 'Could not load Git synchronization status.';
    } finally { gitLoading = false; }
  }

  async function syncGit() {
    gitMessage = '';
    try {
      const response = await fetch('/api/git/sync', { method: 'POST' });
      if (!response.ok) throw new Error(await response.text() || 'Could not start Git synchronization.');
      gitMessage = 'Synchronization started.';
      await loadGitStatus();
    } catch (reason) { gitMessage = reason instanceof Error ? reason.message : 'Could not start Git synchronization.'; }
  }

  async function loadInventory() {
    if (inventorySaving) return;
    inventoryLoading = true;
    inventoryMessage = '';
    try {
      const response = await fetch('/api/inventory');
      if (!response.ok) throw new Error('Could not load declared inventory.');
      const body: { files: InventoryFiles; inventory: { hosts: DeclaredHost[]; services: DeclaredService[]; connections: DeclaredConnection[] } } = await response.json();
      savedFiles = body.files;
      inventoryFiles = { ...body.files };
      inventoryHosts = body.inventory.hosts ?? [];
      inventoryServices = body.inventory.services ?? [];
      inventoryConnections = body.inventory.connections ?? [];
    } catch (reason) {
      inventoryMessage = reason instanceof Error ? reason.message : 'Could not load declared inventory.';
    } finally {
      inventoryLoading = false;
    }
  }

  async function saveInventory() {
    inventorySaving = true;
    inventoryMessage = '';
    try {
      const file = inventoryFile;
      const body = inventoryFiles[file];
      const response = await fetch(`/api/inventory/${file}`, { method: 'PUT', headers: { 'Content-Type': 'text/plain' }, body });
      if (!response.ok) throw new Error(await response.text() || 'Inventory validation failed.');
      if (savedFiles) savedFiles = { ...savedFiles, [file]: body };
      if (file === inventoryFile && inventoryFiles[file] === body) inventoryMessage = 'Saved and validated.';
      await refresh();
    } catch (reason) {
      inventoryMessage = reason instanceof Error ? reason.message : 'Could not save inventory.';
    } finally {
      inventorySaving = false;
    }
  }

  async function loadServiceHistory(nodeID: string) {
    discoveryLoading = true;
    try {
      const response = await fetch(`/api/discoveries/history?node_id=${encodeURIComponent(nodeID)}&limit=100`);
      if (!response.ok) throw new Error('Service history unavailable.');
      const body: { observations?: ObservedServiceHistory[] } = await response.json();
      if (selected === nodeID) observedServiceHistory = body.observations ?? [];
    } catch { if (selected === nodeID) observedServiceHistory = []; }
    finally { if (selected === nodeID) discoveryLoading = false; }
  }

  async function loadSelectedMetrics(nodeID: string) {
    const request = ++metricRequest;
    metricLoading = true;
    try {
      const until = new Date();
      const from = new Date(until.getTime() - metricRangeMs[metricRange]);
      const response = await fetch(`/api/metrics?node_id=${encodeURIComponent(nodeID)}&from=${encodeURIComponent(from.toISOString())}&until=${encodeURIComponent(until.toISOString())}&max_points=500`);
      if (!response.ok) throw new Error('Metrics are not available.');
      const body: { points?: HostMetric[] | null; latest?: HostMetric } = await response.json();
      if (request !== metricRequest || selected !== nodeID) return;
      const points = body.points ?? [];
      latestMetric = body.latest ?? points.at(-1) ?? null;
      metricHistory = points;
    } catch {
      if (request === metricRequest) { latestMetric = null; metricHistory = []; }
    } finally {
      if (request === metricRequest) metricLoading = false;
    }
  }

  async function loadSelectedServiceMetrics(nodeID: string, serviceID: string) {
    const requestID = ++serviceMetricRequest;
    serviceMetricLoading = true;
    try {
      const until = new Date();
      const from = new Date(until.getTime() - metricRangeMs[metricRange]);
      const response = await fetch(`/api/service-metrics?node_id=${encodeURIComponent(nodeID)}&service_id=${encodeURIComponent(serviceID)}&from=${encodeURIComponent(from.toISOString())}&until=${encodeURIComponent(until.toISOString())}&max_points=500`);
      if (!response.ok) throw new Error('Container metrics are unavailable.');
      const body: { points?: ServiceMetric[] | null } = await response.json();
      if (requestID === serviceMetricRequest) serviceMetricHistory = body.points ?? [];
    } catch {
      if (requestID === serviceMetricRequest) serviceMetricHistory = [];
    } finally {
      if (requestID === serviceMetricRequest) serviceMetricLoading = false;
    }
  }

  function refreshMetricHistories() {
    if (!selected) return;
    if (detailTab === 'Resources') void loadSelectedMetrics(selected);
    else if (serviceMetricService) void loadSelectedServiceMetrics(selected, serviceMetricService);
  }

  function selectServiceMetric(event: Event) {
    serviceMetricService = (event.currentTarget as HTMLSelectElement).value;
    if (selected && serviceMetricService) void loadSelectedServiceMetrics(selected, serviceMetricService);
  }

  function serviceMetricPath(key: 'cpu_percent' | 'memory_percent') {
    const valueOf = (sample: ServiceMetric) => key === 'cpu_percent'
      ? sample.cpu_percent
      : sample.memory_limit_bytes > 0 ? sample.memory_used_bytes * 100 / sample.memory_limit_bytes : sample.memory_used_bytes;
    const samples = serviceMetricHistory.filter((sample) => valueOf(sample) != null);
    if (samples.length < 2) return '';
    const selectedService = observedServices.find((service) => service.id === serviceMetricService);
    const relativeMemory = key === 'memory_percent' && selectedService?.runtime !== 'docker';
    const maxValue = Math.max(1, ...samples.map((sample) => valueOf(sample) ?? 0));
    const max = relativeMemory ? 100 : Math.max(100, maxValue);
    const start = Date.now() - metricRangeMs[metricRange];
    return samples.map((sample, index) => {
      const x = Math.max(0, Math.min(100, (Date.parse(sample.collected_at) - start) * 100 / metricRangeMs[metricRange]));
      const value = valueOf(sample) ?? 0;
      const y = 30 - (relativeMemory ? value * 100 / maxValue : value) * 26 / max;
      return `${index === 0 ? 'M' : 'L'} ${x.toFixed(1)} ${y.toFixed(1)}`;
    }).join(' ');
  }

  function formatBytes(value: number) {
    if (value < 1024) return `${value} B`;
    const units = ['KiB', 'MiB', 'GiB', 'TiB'];
    let amount = value / 1024;
    let unit = 0;
    while (amount >= 1024 && unit < units.length - 1) { amount /= 1024; unit++; }
    return `${amount.toFixed(1)} ${units[unit]}`;
  }

  function serviceMetricLabel(serviceID: string) {
    const sample = observedServiceMetrics.find((metric) => metric.service_id === serviceID);
    if (!sample) return 'CPU / memory sample unavailable';
    const cpu = sample.cpu_percent == null ? 'CPU —' : `CPU ${sample.cpu_percent.toFixed(1)}%`;
    const memory = sample.memory_limit_bytes > 0
      ? `memory ${formatBytes(sample.memory_used_bytes)} / ${formatBytes(sample.memory_limit_bytes)}`
      : `memory ${formatBytes(sample.memory_used_bytes)}`;
    return `${cpu} · ${memory}`;
  }

  function metricPath(key: 'cpu_percent' | 'memory_used_percent') {
    const samples = metricHistory.filter((sample) => sample[key] != null);
    if (samples.length < 2) return '';
    const max = Math.max(100, ...samples.map((sample) => sample[key] ?? 0));
    const start = Date.now() - metricRangeMs[metricRange];
    return samples.map((sample, index) => {
      const x = Math.max(0, Math.min(100, (Date.parse(sample.collected_at) - start) * 100 / metricRangeMs[metricRange]));
      const y = 30 - (sample[key] ?? 0) * 26 / max;
      return `${index === 0 ? 'M' : 'L'} ${x.toFixed(1)} ${y.toFixed(1)}`;
    }).join(' ');
  }

  function counterHistoryRate(key: 'disk_read_bytes' | 'disk_write_bytes' | 'network_received_bytes' | 'network_sent_bytes') {
    const samples = metricHistory.filter((sample) => sample[key] != null);
    if (samples.length < 2) return null;
    const previous = samples.at(-2)!;
    const current = samples.at(-1)!;
    return counterRate(previous[key], current[key], previous.collected_at, current.collected_at);
  }

  function networkRatePath(key: 'network_received_bytes' | 'network_sent_bytes') {
    const start = Date.now() - metricRangeMs[metricRange];
    return counterRatePath(metricHistory.map((sample) => ({ collected_at: sample.collected_at, value: sample[key] })), start, metricRangeMs[metricRange]);
  }

  function formatRate(bytesPerSecond: number | null) {
    if (bytesPerSecond == null) return '—';
    const units = ['B/s', 'KiB/s', 'MiB/s', 'GiB/s'];
    let value = bytesPerSecond;
    let unit = 0;
    while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
    return `${value.toFixed(unit === 0 ? 0 : 1)} ${units[unit]}`;
  }

  function loadDetail(id: string) {
    if (detailTab === 'Resources') void loadSelectedMetrics(id);
    if (detailTab !== 'Services') return;
    void loadServiceHistory(id);
    if (!observedServices.some(item => item.id === serviceMetricService)) {
      serviceMetricService = observedServices.find(item => item.runtime !== 'frp')?.id ?? '';
    }
    if (serviceMetricService) void loadSelectedServiceMetrics(id, serviceMetricService);
  }

  function chooseHost(nodeID: string, serviceID = '') {
    confirmingRevoke = false;
    selected = nodeID;
    detailTab = serviceID ? 'Services' : 'Resources';
    latestMetric = null;
    metricHistory = [];
    observedServiceHistory = [];
    serviceMetricHistory = [];
    serviceMetricService = serviceID;
    serviceMetricRequest++;
    loadDetail(nodeID);
  }

  function socketAddress(address: string, port: number) {
    return address.includes(':') ? `[${address}]:${port}` : `${address}:${port}`;
  }

  function openTerminal(host: Node) {
    selected = null;
    terminalTarget = { host: host.name, user: host.declared?.ssh_user || 'ops' };
  }

  async function checkSession() {
    try {
      const response = await fetch('/api/me');
      authenticated = response.ok;
      if (authenticated) await Promise.all([refresh(), loadOperations(false)]);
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
      loading = true;
      await Promise.all([refresh(), loadOperations(false)]);
    } catch (reason) {
      error = reason instanceof Error ? reason.message : 'Sign in failed. Try again.';
    }
  }

  async function logout() {
    if (!allowViewChange('topology')) return;
    await fetch('/api/logout', { method: 'POST' });
    authenticated = false;
    statusRequest++;
    hosts = [];
    discoveries = [];
    updatedAt = null;
    view = 'hosts';
    inventoryFiles = { 'hosts.yaml': '', 'services.yaml': '', 'connections.yaml': '' };
    savedFiles = undefined;
    rotatedAdminToken = currentAdminToken = '';
    selected = null;
    terminalTarget = null;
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

  async function requestCredentialRotation() {
    if (!selectedNode || requestingRotation) return;
    requestingRotation = true;
    try {
      const response = await fetch(`/api/nodes/${encodeURIComponent(selectedNode.id)}/credential-rotation`, { method: 'POST' });
      if (!response.ok) error = 'Could not request Client credential rotation.';
      else await refresh();
    } catch { error = 'Could not request Client credential rotation.'; }
    finally { requestingRotation = false; }
  }

  function setTheme(next: 'xianii' | 'xianii-light') {
    theme = next;
    document.documentElement.dataset.theme = next;
    localStorage.setItem('homelabdock-theme', next);
  }

  function allowViewChange(next: View) {
    if (next === view) return true;
    if (view === 'settings' && settingsDirty) {
      if (!confirm('Discard unsaved settings changes?')) return false;
      settingsDraft = { ...settingsOriginal };
      gitSettingsDraft = { ...gitSettingsOriginal };
    }
    if (view === 'inventory' && inventoryDirty) {
      if (!confirm('Discard unsaved inventory changes?')) return false;
      if (savedFiles) inventoryFiles = { ...savedFiles };
    }
    if (view === 'operations' && operationDirty) {
      if (!confirm('Discard unsaved Markdown changes?')) return false;
      operationContent = operationOriginal;
      if (!operationPath) operationName = '';
      operationCreating = false;
    }
    return true;
  }

  async function refreshCurrentView() {
    if (view === 'inventory') {
      if (inventoryDirty && !confirm('Discard unsaved inventory changes and reload?')) return;
      await loadInventory();
    } else if (view === 'operations') {
      if (operationDirty && !confirm('Discard unsaved Markdown changes and reload?')) return;
      if (operationDirty) {
        operationContent = operationOriginal;
        if (!operationPath) operationName = '';
        operationCreating = false;
      }
      const path = operationPath;
      await loadOperations(false);
      if (path && operationFiles.some((file) => file.path === path)) {
        try { await openOperation(path); }
        catch (reason) { operationsMessage = reason instanceof Error ? reason.message : 'Could not read this Markdown file.'; }
      }
    } else if (view === 'logs') await loadLogs();
    else if (view === 'git') await loadGitStatus();
    else if (view === 'settings') {
      if (settingsDirty && !confirm('Discard unsaved settings changes and reload?')) return;
      await loadSettings();
    }
    else await refresh();
  }

  function validDate(value?: string | null) {
    const timestamp = value ? Date.parse(value) : Number.NaN;
    return Number.isFinite(timestamp) && timestamp > 0 ? new Date(timestamp) : null;
  }

  function formatDate(value?: string | null, dateOnly = false) {
    const date = validDate(value);
    return date ? date.toLocaleString([], dateOnly ? { dateStyle: 'medium' } : undefined) : 'Not observed';
  }

  function timeAgo(value: string) {
    const date = validDate(value);
    if (!date) return 'Not observed';
    const seconds = Math.max(0, Math.floor((Date.now() - date.getTime()) / 1000));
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
    return () => { window.clearInterval(timer); document.removeEventListener('visibilitychange', visible); logSource?.close(); };
  });

  $effect(() => {
    if (detailPanel && selectedNode) detailPanel.showModal();
  });

  $effect(() => {
    if (view !== 'logs' && logSource) {
      logSource.close();
      logSource = null;
      logsLive = false;
      logsLiveMessage = '';
    }
  });

  $effect(() => {
    if (!inventoryDirty && !operationDirty && !settingsDirty) return;
    const warnBeforeLeave = (event: BeforeUnloadEvent) => { event.preventDefault(); event.returnValue = ''; };
    window.addEventListener('beforeunload', warnBeforeLeave);
    return () => window.removeEventListener('beforeunload', warnBeforeLeave);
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
        <h1 id="login-title">Sign in</h1>
        <p>Use the administrator token for this HomeLabDock server.</p>
      </div>
      <form onsubmit={login}>
        <label for="admin-token">Administrator token</label>
        <input id="admin-token" type="password" autocomplete="current-password" bind:value={password} required placeholder="Enter your server token" />
        <button class="primary-button" type="submit" disabled={!password || loading}>Sign in <svg viewBox="0 0 20 20" aria-hidden="true"><path d="M4 10h11m-4-4 4 4-4 4"/></svg></button>
        {#if error}<p class="error-message" role="alert">{error}</p>{/if}
      </form>
      <p class="secure-note"><svg class="lock-icon" viewBox="0 0 20 20" aria-hidden="true"><rect x="4.5" y="8.5" width="11" height="8" rx="1.5"/><path d="M7 8.5V6a3 3 0 0 1 6 0v2.5"/></svg> Protected by an HTTP-only session</p>
    </section>
  </main>
{:else}
  <div class="app-shell">
    <aside class="sidebar">
      <a class="brand" href="/" aria-label="HomeLabDock home">
        <span class="brand-mark" aria-hidden="true"><svg viewBox="0 0 32 32" fill="none"><path d="M6 23.5V8.5h5.1l4.9 6.1 4.9-6.1H26v15h-5v-7.4l-5 5.8-5-5.8v7.4H6Z" stroke="currentColor" stroke-width="2.2" stroke-linejoin="round"/><circle cx="25.5" cy="25.5" r="2" fill="currentColor"/></svg></span>
        <span>HomeLabDock</span>
      </a>
      <nav aria-label="Primary navigation">
        {#each ['hosts', 'logs', 'topology', 'inventory', 'operations', 'git', 'settings'] as item}
          <button class:active={view === item} onclick={() => navigate(item as View)} aria-current={view === item ? 'page' : undefined}>
            <svg viewBox="0 0 20 20" aria-hidden="true">
              {#if item === 'hosts'}<rect x="3" y="3" width="14" height="5" rx="1"/><rect x="3" y="12" width="14" height="5" rx="1"/><path d="M6 5.5h.1m-.1 9h.1"/>
              {:else if item === 'logs'}<path d="M4 4h12M4 8h12M4 12h8M4 16h12"/>
              {:else if item === 'topology'}<circle cx="10" cy="4" r="2"/><circle cx="4" cy="15" r="2"/><circle cx="16" cy="15" r="2"/><path d="m9 6-4 7m6-7 4 7M6 15h8"/>
              {:else if item === 'inventory'}<path d="M4 4h12v12H4zM7 7h6M7 10h6M7 13h3"/>
              {:else if item === 'operations'}<path d="M4 4h12v12H4zM7 7h6M7 10h6M7 13h4M14 14v4m-2-2h4"/>
              {:else if item === 'git'}<circle cx="6" cy="4" r="2"/><circle cx="6" cy="16" r="2"/><circle cx="14" cy="10" r="2"/><path d="M6 6v8m2-4h4m-6-4a4 4 0 0 0 4 4"/>
              {:else}<circle cx="10" cy="10" r="3"/><path d="M10 2.5v2m0 11v2m7.5-7.5h-2m-11 0h-2m12.8-5.3-1.4 1.4m-7.8 7.8-1.4 1.4m10.6 0-1.4-1.4m-7.8-7.8L5.7 4.7"/>{/if}
            </svg>
            {item === 'hosts' ? 'Hosts' : item === 'git' ? 'Git' : titles[item as View]}
          </button>
        {/each}
        <button class="more-nav" class:active={!['hosts','topology','logs'].includes(view)} onclick={() => moreMenu?.showModal()} aria-haspopup="dialog">
          <svg viewBox="0 0 20 20" aria-hidden="true"><circle cx="4" cy="10" r="1"/><circle cx="10" cy="10" r="1"/><circle cx="16" cy="10" r="1"/></svg>More
        </button>
      </nav>
      <div class="sidebar-bottom">
        <button class="user-button" onclick={logout}><svg viewBox="0 0 20 20" aria-hidden="true"><path d="M9 3H3v14h6m-2-7h10m-4-4 4 4-4 4"/></svg>Sign out</button>
      </div>
    </aside>
    <dialog bind:this={moreMenu} class="enroll-dialog more-dialog" aria-label="More destinations">
      <div class="dialog-header"><h2>HomeLabDock</h2><button class="text-button" onclick={() => moreMenu?.close()}>Close</button></div>
      {#each ['inventory', 'operations', 'git', 'settings'] as item}
        <button aria-current={view === item ? 'page' : undefined} onclick={() => navigate(item as View)}>{titles[item as View]}</button>
      {/each}
      <button onclick={logout}>Sign out</button>
    </dialog>

    <main class="main-area">
      <header class="topbar">
        <div class="page-title">
          <h1>{titles[view]}</h1>
          {#if view === 'hosts' && hosts.length && updatedAt}<span>{onlineCount} of {hosts.length} connected</span>{/if}
        </div>
        <div class="top-actions">
          {#if updatedAt && ['hosts','topology'].includes(view)}<time datetime={updatedAt.toISOString()} title="Status refreshes every 15 seconds">Updated {updatedAt.toLocaleTimeString()}</time>{/if}
          {#if view === 'hosts' && hosts.length}
            <button class="enroll-button" onclick={openEnrollment} aria-label="Enroll host"><svg viewBox="0 0 20 20" aria-hidden="true"><path d="M10 4v12M4 10h12"/></svg><span>Enroll host</span></button>
          {/if}
          <button class="icon-button" onclick={() => void refreshCurrentView()} disabled={loading || refreshing || inventoryLoading || inventorySaving || logsLoading || logsLive || gitLoading || operationsLoading || settingsLoading} aria-label="Refresh view" title="Refresh view"><svg viewBox="0 0 20 20" aria-hidden="true"><path d="M16 10a6 6 0 0 1-10.2 4.2M4 10a6 6 0 0 1 10.2-4.2M4 14v-3h3m9-5v3h-3"/></svg></button>
          <button class="icon-button theme-button" aria-label={theme === 'xianii' ? 'Switch to light theme' : 'Switch to dark theme'} title={theme === 'xianii' ? 'Switch to light theme' : 'Switch to dark theme'} onclick={() => setTheme(theme === 'xianii' ? 'xianii-light' : 'xianii')}>
            {#if theme === 'xianii'}<svg viewBox="0 0 20 20" aria-hidden="true"><circle cx="10" cy="10" r="3.5"/><path d="M10 2v2m0 12v2M2 10h2m12 0h2M4.3 4.3l1.4 1.4m8.6 8.6 1.4 1.4m0-11.4-1.4 1.4m-8.6 8.6-1.4 1.4"/></svg>{:else}<svg viewBox="0 0 20 20" aria-hidden="true"><path d="M16.5 12.7A7 7 0 0 1 7.3 3.5a7 7 0 1 0 9.2 9.2Z"/></svg>{/if}
          </button>
        </div>
      </header>

      <section class="content-wrap">
        {#if statusError}<div class="inline-alert" role="alert">{statusError}<button class="text-button" onclick={() => void refresh()}>Retry</button></div>{/if}
        {#if error}<div class="inline-alert" role="status"><span class="alert-mark">!</span><span>{error}</span><button aria-label="Dismiss message" onclick={() => error = ''}>Dismiss</button></div>{/if}

        {#if hosts.length}
          <div hidden={view !== 'hosts'}>
            <Fleet {hosts} services={inventoryServices} connections={inventoryConnections} snapshots={discoveries} health={healthStates}
              unavailable={!!statusError} {chooseHost} {showLogs} {openTerminal} {refresh} {formatBytes} {timeAgo}
              editInventory={() => navigate('inventory')} />
          </div>
        {/if}

        {#if view === 'logs'}
          <form class="logs-toolbar" onsubmit={(event) => { event.preventDefault(); logOffset = 0; void loadLogs(0).then(() => { if (logsLive) startLogTail(); }); }}>
            <label><span>Host</span><select bind:value={logHost}><option value="">All hosts</option>{#each nodes as node}<option value={node.name}>{node.name}</option>{/each}</select></label>
            <label><span>Service</span><input bind:value={logService} placeholder="All services" /></label>
            <label class="logs-search"><span>Text search</span><input bind:value={logQuery} placeholder="Search message or source" /></label>
            <label><span>Range</span><select bind:value={logRange} onchange={() => { logOffset = 0; void loadLogs(0); }}><option value="1h">Last hour</option><option value="24h">Last 24 hours</option><option value="7d">Last 7 days</option><option value="30d">Last 30 days</option></select></label>
            <button class="refresh-button" type="submit" disabled={logsLoading}>Search</button>
            <button class="refresh-button" type="button" onclick={exportLogs} disabled={logsLoading || logs.length === 0}>Export matching logs</button>
            <button class="refresh-button" type="button" aria-pressed={logsLive} onclick={() => { logsLive = !logsLive; startLogTail(); }}>{logsLive ? 'Stop live tail' : 'Live tail'}</button>
            {#if logsLiveMessage}<span class="logs-live-state" aria-live="polite">{logsLiveMessage}</span>{/if}
            <span class="logs-range">{logRange === '1h' ? 'Last hour' : `Last ${logRange}`} · 100 per page</span>
          </form>
        {:else if view === 'topology'}<div class="map-toolbar">
          <div class="map-tools">
            <label class="search-field"><svg viewBox="0 0 20 20" aria-hidden="true"><circle cx="8.8" cy="8.8" r="5.5"/><path d="m13 13 4 4"/></svg><span class="sr-only">Search hosts</span><input bind:value={query} placeholder="Search hosts" /></label>
            <label class="filter-select"><span class="sr-only">Filter host state</span><select bind:value={filter}><option value="all">All states</option><option value="online">Online</option><option value="unknown">Unknown / stale</option></select></label>
          </div>
        </div>{/if}

        {#if view === 'settings'}
          <section class="settings-page" aria-label="HomeLabDock settings">
            {#if settingsLoading && !settingsStatus}<p class="logs-empty" role="status">Loading effective server settings…</p>
            {:else if settingsError}<p class="git-notice" role="alert">{settingsError} Use Refresh to try again.</p>
            {:else if settingsStatus}
              <section class="settings-group" aria-labelledby="settings-access">
                <header><div><h2 id="settings-access">Access and host lifecycle</h2><p>Operator authentication and Client credentials are managed separately.</p></div><span class:settings-state={settingsStatus.secure_cookie} class:settings-warning={!settingsStatus.secure_cookie}>{settingsStatus.secure_cookie ? 'Secure cookie' : 'Cookie secure flag off'}</span></header>
                <dl><div><dt>Administrator sign-in</dt><dd>Server token → HTTP-only session</dd></div><div><dt>Session lifetime</dt><dd>{Math.round(settingsStatus.session_lifetime_seconds / 3600)} hours</dd></div><div><dt>Enrolled Clients</dt><dd>{nodes.length}</dd></div></dl>
                <form class="settings-form" onsubmit={rotateAdminCredential}>
                  <label>Current administrator token<input type="password" autocomplete="current-password" bind:value={currentAdminToken} required /></label>
                  <p class="settings-form-note">Rotation invalidates existing browser sessions and bearer tokens. The new token is saved in the Server’s private data directory and shown once.</p>
                  <div class="settings-actions"><button class="text-button" type="submit" disabled={settingsSaving || currentAdminToken.length < 32}>{settingsSaving ? 'Rotating…' : 'Rotate administrator token'}</button></div>
                  {#if rotatedAdminToken}<label>New token — copy it to a secure password manager<input type="text" readonly aria-label="New administrator token, shown once" value={rotatedAdminToken} onfocus={(event) => event.currentTarget.select()} /></label>{/if}
                  {#if adminTokenMessage}<p class="settings-feedback" role="status">{adminTokenMessage}</p>{/if}{#if adminTokenError}<p class="settings-feedback settings-feedback-error" role="alert">{adminTokenError}</p>{/if}
                </form>
                <div class="settings-actions"><button class="text-button" onclick={() => void navigate('hosts')}>Manage hosts and revoke access</button></div>
              </section>

              <section class="settings-group" aria-labelledby="settings-storage">
                <header><div><h2 id="settings-storage">Storage policy</h2><p>Current values apply to this process. Saved changes take effect after restarting the Server.</p></div><span class:settings-state={!settingsStatus.pending_restart} class:settings-warning={settingsStatus.pending_restart}>{settingsStatus.pending_restart ? 'Restart required' : 'Effective'}</span></header>
                <dl><div><dt>Log retention</dt><dd>{settingsStatus.log_retention_days} days</dd></div><div><dt>Metric retention</dt><dd>{settingsStatus.metric_retention_days} days</dd></div><div><dt>Log disk quota</dt><dd>{(settingsStatus.log_quota_bytes / 1024 ** 3).toFixed(1)} GiB</dd></div><div><dt>Log maintenance</dt><dd>{settingsStatus.log_maintenance_interval_seconds >= 3600 ? `${settingsStatus.log_maintenance_interval_seconds / 3600} ${settingsStatus.log_maintenance_interval_seconds === 3600 ? 'hour' : 'hours'}` : `${Math.round(settingsStatus.log_maintenance_interval_seconds / 60)} minutes`}</dd></div></dl>
                <form class="settings-form" onsubmit={saveSettings}>
                  <label>Log retention, days<input type="number" min="1" max="3650" step="1" bind:value={settingsDraft.logRetentionDays} required /></label>
                  <label>Metric retention, days<input type="number" min="1" max="3650" step="1" bind:value={settingsDraft.metricRetentionDays} required /></label>
                  <label>Log quota, MiB<input type="number" min="1" max="1073741824" step="1" bind:value={settingsDraft.logQuotaMiB} required /></label>
                  <label>Maintenance interval, minutes<input type="number" min="1" max="1440" step="1" bind:value={settingsDraft.logMaintenanceMinutes} required /></label>
                  <p class="settings-form-note">Lowering retention removes older data after restart. Lowering quota never deletes existing logs, but may pause new uploads until usage falls below the new limit.</p>
                  <div class="settings-actions"><button class="primary-button" type="submit" disabled={settingsSaving || settingsLoading}>{settingsSaving ? 'Saving…' : 'Save for next restart'}</button>{#if settingsStatus.settings_source !== 'environment'}<button class="text-button" type="button" onclick={() => void resetSettings()} disabled={settingsSaving}>Use environment values</button>{/if}</div>
                  {#if settingsMessage}<p class="settings-feedback" role="status">{settingsMessage}</p>{/if}{#if settingsError}<p class="settings-feedback settings-feedback-error" role="alert">{settingsError}</p>{/if}
                </form>
                <div class="settings-actions"><button class="text-button" onclick={() => navigate('logs')}>Review collected logs</button><button class="text-button" onclick={() => navigate('inventory')}>Configure health checks in inventory</button></div>
              </section>

              <section class="settings-group" aria-labelledby="settings-workspace">
                <header><div><h2 id="settings-workspace">Workspace and recovery</h2><p>Declared infrastructure lives in a normal Git working tree and remains usable when this Server is offline.</p></div><span class:settings-state={!settingsStatus.pending_git_restart && settingsStatus.git_remote_configured} class:settings-warning={settingsStatus.pending_git_restart || !settingsStatus.git_remote_configured}>{settingsStatus.pending_git_restart ? 'Restart required' : settingsStatus.git_remote_configured ? 'Remote configured' : 'Local only'}</span></header>
                <dl><div><dt>Workspace</dt><dd class="settings-path">{settingsStatus.workspace_path}</dd></div><div><dt>Active remote</dt><dd class="settings-path">{settingsStatus.git_remote || 'Local only'}</dd></div><div><dt>Active branch</dt><dd>{settingsStatus.git_branch}</dd></div><div><dt>Encrypted secrets</dt><dd>{settingsStatus.secrets_status_unavailable ? 'Identity status unavailable' : settingsStatus.secrets_configured ? 'age identity and SOPS rule configured' : 'Not configured'}</dd></div></dl>
                <form class="settings-form" onsubmit={saveGitWorkspaceSettings}>
                  <label>Private GitHub repository SSH URL<input type="text" autocomplete="url" spellcheck="false" placeholder="git@github.com:OWNER/PRIVATE_REPO.git" pattern="^(git@github\.com:|ssh://git@github\.com/)[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(\.git)?$" bind:value={gitSettingsDraft.remote} aria-describedby="git-remote-help" /></label>
                  <label>Branch<input type="text" autocomplete="off" spellcheck="false" maxlength="128" pattern="[A-Za-z0-9][A-Za-z0-9._/-]*" bind:value={gitSettingsDraft.branch} required /></label>
                  <p id="git-remote-help" class="settings-form-note">Only the GitHub SSH URL and branch are stored here. Install the repository Deploy Key and a verified GitHub host key in the Server data directory. Leave the URL empty for a local-only workspace.</p>
                  <div class="settings-actions"><button class="primary-button" type="submit" disabled={gitSettingsSaving || settingsLoading}>{gitSettingsSaving ? 'Saving…' : 'Save for next restart'}</button>{#if settingsStatus.git_settings_source !== 'environment' && settingsStatus.git_settings_source !== 'environment on next start'}<button class="text-button" type="button" onclick={() => void resetGitWorkspaceSettings()} disabled={gitSettingsSaving}>Use environment values</button>{/if}</div>
                  {#if gitSettingsMessage}<p class="settings-feedback" role="status">{gitSettingsMessage}</p>{/if}{#if gitSettingsError}<p class="settings-feedback settings-feedback-error" role="alert">{gitSettingsError}</p>{/if}
                </form>
                {#if settingsStatus.pending_git_restart}<p class="settings-form-note">Pending remote: {settingsStatus.pending_git_remote || 'local only'} · branch: {settingsStatus.pending_git_branch}. Restart the Server to apply it.</p>{/if}
                <div class="settings-actions"><button class="text-button" onclick={() => void navigate('git')}>Open Git synchronization</button><a class="text-button" href="https://github.com/Nigh/HomeLabDock/blob/main/docs/recovery.md" target="_blank" rel="noreferrer">Read recovery guide</a></div>
              </section>
              <p class="settings-note">Credential values are never returned by status views. The administrator token is stored outside the synchronized workspace; Git credentials and the age identity stay private to the Server.</p>
            {/if}
          </section>
        {:else if view === 'git'}
          <section class="git-panel" aria-label="Git synchronization status">
            <header><div><h2>{gitStatus?.remote || (gitLoading && !gitStatus ? 'Loading Git workspace…' : 'No Git remote configured')}</h2><p>{!gitStatus ? 'Checking synchronization configuration…' : gitStatus.remote ? `Branch ${gitStatus.branch || 'main'} · credentials are read from the Server data directory.` : 'This workspace is local to the Server until a remote is configured.'}</p></div>{#if gitStatus?.remote}<button class="primary-button" onclick={() => void syncGit()} disabled={gitStatus.syncing}>{gitStatus.syncing ? 'Syncing…' : 'Sync now'}</button>{:else if gitStatus}<button class="text-button git-settings-link" onclick={() => void navigate('settings')}>Configure in Settings</button>{:else}<button class="text-button git-settings-link" disabled>Checking…</button>{/if}</header>
            {#if gitLoading && !gitStatus}<div class="logs-empty">Loading Git status…</div>
            {:else if gitStatus}<dl><div><dt>Local revision</dt><dd>{gitStatus.local_revision || 'No commit yet'}</dd></div><div><dt>Remote revision</dt><dd>{gitStatus.remote_revision || 'Not fetched'}</dd></div><div><dt>Local changes / divergence</dt><dd>{gitStatus.pending_changes ? 'Pending' : 'Clean'}</dd></div><div><dt>Last successful fetch</dt><dd>{formatDate(gitStatus.last_fetch)}</dd></div><div><dt>Last successful push</dt><dd>{formatDate(gitStatus.last_push)}</dd></div><div><dt>Conflict state</dt><dd class:git-error={gitStatus.conflict}>{gitStatus.conflict ? 'Resolve with Git' : 'None'}</dd></div></dl>
              {#if gitStatus.error || gitMessage}<p class="git-notice" role="status">{gitMessage || gitStatus.error}</p>{/if}
              <p class="git-help">A divergence stops automatic sync without force-pushing or discarding either side. Resolve it in the workspace with Git, then run sync again.</p>
            {:else}<p class="git-notice" role="alert">{gitMessage || 'Git status unavailable.'}</p>{/if}
          </section>
        {:else if view === 'inventory'}
          <section class="inventory-editor" aria-label="Declared inventory editor">
            <div class="inventory-tabs" role="group" aria-label="Inventory files">
              {#each ['hosts.yaml', 'services.yaml', 'connections.yaml'] as file}
                {@const key = file as keyof InventoryFiles}
                <button type="button" aria-label={file} aria-pressed={inventoryFile === file} class:active={inventoryFile === file} onclick={() => { inventoryFile = key; inventoryMessage = ''; }}>
                  {file.split('.')[0]}{savedFiles && savedFiles[key] !== inventoryFiles[key] ? ' *' : ''}
                </button>
              {/each}
            </div>
            {#if inventoryLoading}<div class="logs-empty">Loading inventory…</div>{:else}<label class="sr-only" for="inventory-yaml">Edit {inventoryFile}</label><textarea id="inventory-yaml" spellcheck="false" oninput={() => inventoryMessage = ''} bind:value={inventoryFiles[inventoryFile]}></textarea>{/if}
            <div class="inventory-footer"><span class:inventory-error={inventoryMessage && inventoryMessage !== 'Saved and validated.'} role="status">{inventoryMessage || (inventoryDirty ? 'Unsaved changes. Save each edited file separately.' : 'YAML is validated against known hosts, services, IDs, and connection references before writing.')}</span><button class="primary-button" onclick={() => void saveInventory()} disabled={inventorySaving || inventoryLoading || !savedFiles || inventoryFiles[inventoryFile] === savedFiles[inventoryFile]}>{inventorySaving ? 'Saving…' : 'Validate and save'}</button></div>
          </section>
        {:else if view === 'operations'}
          <section class="operations-panel" aria-label="Operational knowledge editor">
            <div class="operations-categories" role="group" aria-label="Operational knowledge categories">
              {#each [{id:'active',label:'Active issues'}, {id:'runbooks',label:'Runbooks'}, {id:'decisions',label:'Decisions'}] as category}
                <button type="button" aria-pressed={operationCategory === category.id} class:active={operationCategory === category.id} onclick={() => chooseOperationCategory(category.id as OperationCategory)}>{category.label}</button>
              {/each}
              <button class="primary-button operation-new" onclick={newOperation}>New file</button>
            </div>
            <div class="operations-workspace">
              <aside class="operations-files" aria-label={`${operationCategory} Markdown files`}>
                {#if operationsLoading}<p class="logs-empty">Loading files…</p>
                {:else if operationFiles.filter((file) => file.path.startsWith(`${operationCategory}/`)).length === 0}<p class="logs-empty">No Markdown files in this category.</p>
                {:else}{#each operationFiles.filter((file) => file.path.startsWith(`${operationCategory}/`)) as file (file.path)}<button class:selected={operationPath === file.path} onclick={() => void selectOperation(file.path)}><strong>{file.path.split('/').at(-1)?.replace(/\.md$/, '')}</strong><small>{formatDate(file.updated_at, true)} · {file.size} B</small></button>{/each}{/if}
              </aside>
              {#if operationPath || operationCreating}<div class="operations-editor">
                <div class="operations-toolbar">
                  <label><span>Filename</span><input bind:value={operationName} placeholder="restart-procedure" disabled={!!operationPath} /></label>
                  <span class="operation-extension">.md</span>
                  {#if operationPath}<button class="text-button operation-delete" onclick={() => void deleteOperation()} disabled={operationsSaving}>Delete</button>{/if}
                </div>
                <label class="sr-only" for="operations-markdown">Edit {operationPath || 'new Markdown file'}</label>
                <textarea id="operations-markdown" spellcheck="false" bind:value={operationContent} placeholder="# Issue or procedure&#10;&#10;Keep the current operational facts and verification steps here." disabled={operationsLoading && !operationPath}></textarea>
                <div class="inventory-footer"><span class:inventory-error={operationsMessage && !operationsMessage.startsWith('Saved.') && !operationsMessage.startsWith('Deleted.') && !operationsMessage.startsWith('New Markdown')} role="status">{operationsMessage || (operationDirty ? 'Unsaved edits · credentials stay out of Markdown.' : 'Plain Markdown only. Git sync runs the workspace secret scan.')}</span><button class="primary-button" onclick={() => void saveOperation()} disabled={operationsSaving || operationsLoading || !operationDirty}>{operationsSaving ? 'Saving…' : 'Save Markdown'}</button></div>
              </div>{:else}<div class="operations-empty"><p>{operationFiles.some((file) => file.path.startsWith(`${operationCategory}/`)) ? 'Choose a file to review or edit.' : 'No files in this category yet.'}</p><button class="primary-button" onclick={newOperation}>Create a Markdown file</button></div>{/if}
            </div>
          </section>
          <section class="audit-panel" aria-label="Recent audit events">
            <div class="audit-heading"><h2>Recent audit events</h2><span>Newest first · up to 100 records</span></div>
            {#if auditLoading && auditEvents.length === 0}<p class="logs-empty">Loading audit history…</p>
            {:else if auditError}<p class="logs-empty" role="alert">{auditError}</p>
            {:else if auditEvents.length === 0}<p class="logs-empty">No auditable events have been recorded yet.</p>
            {:else}<div class="audit-table-wrap"><table class="audit-table"><thead><tr><th>Time</th><th>Actor</th><th>Action</th><th>Target</th><th>Outcome</th></tr></thead><tbody>{#each auditEvents as event (event.id)}<tr><td data-label="Time"><time datetime={event.at}>{formatDate(event.at)}</time></td><td data-label="Actor">{event.actor}</td><td data-label="Action">{event.action}</td><td data-label="Target">{event.target || '—'}</td><td data-label="Outcome">{event.outcome}</td></tr>{/each}</tbody></table></div>{/if}
            <p class="audit-note">The relay records SSH tunnel lifecycle metadata only. End-to-end encrypted SSH contents and shell commands are not visible here.</p>
          </section>
        {:else if view === 'logs'}
          <section class="logs-panel" aria-label="Log records">
            <div class="logs-panel-heading"><strong>{logs.length} records</strong><span>Newest first</span></div>
            {#if logsLoading && logs.length === 0}<div class="logs-empty">Loading log records…</div>
            {:else if logs.length === 0}<div class="logs-empty">No records match this time range and filters. Widen the range or clear filters. If records are still missing, configure HOMELABDOCK_LOG_FILES on a Client.</div>
            {:else}<div class="logs-list">{#each logs as entry (`${entry.host}:${entry.id}`)}<article class="log-entry"><time datetime={entry.timestamp}>{formatDate(entry.timestamp)}</time><span class="log-host">{entry.host}</span><span class="log-service">{entry.service}</span><span class="log-severity" data-severity={entry.severity.toLowerCase()}>{entry.severity || '—'}</span><code>{entry.message}</code><small>{entry.source}</small></article>{/each}</div>{/if}
            <div class="logs-pagination"><button class="text-button" onclick={() => void loadLogs(Math.max(0, logOffset - 100))} disabled={logOffset === 0 || logsLoading}>Newer</button><span>{logs.length === 0 ? '0 records' : `${logOffset + 1}–${logOffset + logs.length}`}</span><button class="text-button" onclick={() => void loadLogs(logOffset + 100)} disabled={logs.length < 100 || logsLoading}>Older</button></div>
          </section>
        {:else if loading && !hosts.length}
          <div class="empty-surface" role="status">Loading hosts and services…</div>
        {:else if !hosts.length && view === 'hosts' && !statusError}
          <section class="empty-surface" aria-labelledby="empty-title">
            <h2 id="empty-title">Add your first host</h2>
            <p>Enroll a Client to see resources and running services, or declare hosts in inventory before connecting them.</p>
            <button class="primary-button" onclick={openEnrollment}>Enroll host</button>
            <button class="text-button" onclick={() => navigate('inventory')}>Open inventory</button>
          </section>
        {/if}

        {#if topologyModule}
        <div hidden={view !== 'topology'}>
          {#await topologyModule}
            <p role="status">Loading topology…</p>
          {:then module}
          <module.default
            hosts={inventoryHosts}
            enrolled={nodes}
            services={inventoryServices}
            connections={inventoryConnections}
            discoveries={topologyCandidates ? discoveries : []}
            health={healthStates}
            management={managementLinks}
            {serverStatus}
            {query}
            statusFilter={filter}
            visible={view === 'topology'}
            onSelectHost={(nodeID: string) => chooseHost(nodeID)}
            onEditService={() => { inventoryFile = 'services.yaml'; navigate('inventory'); }}
            onEnrollHost={openEnrollment}
            onLoadCandidates={(enabled) => topologyCandidates = enabled}
            {operationFiles}
            onOpenOperation={openActiveIssue}
          />
          {:catch}<p role="alert">Could not load topology. Reload the page to retry.</p>{/await}
        </div>
        {/if}

        {#if selectedNode}
          {@const selectedNodeStatus = statusOf(selectedNode)}
          <dialog class="detail-panel" bind:this={detailPanel} onclose={() => selected = null} aria-label="Selected host details">
            <header class="detail-header">
              <div class="dialog-header"><h2>{selectedNode.name}</h2>
                <button class="icon-button" aria-label="Close host details" onclick={() => detailPanel?.close()}><svg viewBox="0 0 20 20" aria-hidden="true"><path d="m5 5 10 10M15 5 5 15"/></svg></button>
              </div>
              <div class="detail-tabs" role="group" aria-label="Host details">
                {#each ['Resources', 'Services', 'Network', 'Access'] as tab}
                  <button aria-pressed={detailTab === tab} onclick={() => { detailTab = tab as typeof detailTab; confirmingRevoke = false; loadDetail(selectedNode!.id); }}>{tab}</button>
                {/each}
              </div>
            </header>
            {#if detailTab === 'Access'}
            <dl><div><dt>Connection</dt><dd><i class:online={selectedNodeStatus === 'online'} class:stale={selectedNodeStatus === 'stale'} class:unknown={selectedNodeStatus === 'unknown'} class="status-dot"></i>{selectedNodeStatus === 'online' ? 'Connected' : selectedNodeStatus === 'stale' ? 'Stale' : 'Unknown'}</dd></div><div><dt>Last observation</dt><dd>{formatDate(selectedNode.last_seen)}</dd></div><div><dt>Stable identifier</dt><dd class="mono-value">{selectedNode.id}</dd></div></dl>
            {#if selectedHost}<section class="declared-host-details" aria-label="Declared host metadata"><h3>Declared metadata</h3><dl>
              {#if selectedHost.hostname}<div><dt>Hostname</dt><dd>{selectedHost.hostname}</dd></div>{/if}
              {#if selectedHost.description}<div><dt>Description</dt><dd>{selectedHost.description}</dd></div>{/if}
              {#if selectedHost.location}<div><dt>Location</dt><dd>{selectedHost.location}</dd></div>{/if}
              {#if selectedHost.os || selectedHost.architecture}<div><dt>Platform</dt><dd>{[selectedHost.os, selectedHost.architecture].filter(Boolean).join(' · ')}</dd></div>{/if}
              {#if selectedHost.tags?.length}<div><dt>Tags</dt><dd>{selectedHost.tags.join(', ')}</dd></div>{/if}
              {#if selectedHost.ssh_user}<div><dt>SSH user</dt><dd>{selectedHost.ssh_user}</dd></div>{/if}
              {#if selectedHost.addresses?.length}<div><dt>Addresses</dt><dd>{selectedHost.addresses.join(', ')}</dd></div>{/if}
              {#if selectedHost.access_routes?.length}<div><dt>Access routes</dt><dd>{selectedHost.access_routes.join(', ')}</dd></div>{/if}
              {#if selectedHost.notes}<div><dt>Notes</dt><dd>{selectedHost.notes}</dd></div>{/if}
            </dl></section>{/if}
            {#if selectedHost}
              {@const hostIssues = relatedActiveIssues(operationFiles, [selectedHost.id, selectedHost.name, selectedHost.hostname])}
              {#if hostIssues.length}<section class="related-issues host-related-issues" aria-label="Related active issues"><h3>Active issues</h3><ul>{#each hostIssues as issue (issue.path)}<li><button type="button" onclick={() => void openActiveIssue(issue.path)}>{issue.path.split('/').at(-1)?.replace(/\.md$/, '')}<time datetime={issue.updated_at}>Updated {formatDate(issue.updated_at, true)}</time></button></li>{/each}</ul></section>{/if}
            {/if}
            {:else if detailTab === 'Resources'}
            <section class="metric-section" aria-label="Host metric history">
              <div class="metric-heading"><h3>Host metric history</h3><label class="filter-select"><span class="sr-only">Metric history range</span><select bind:value={metricRange} onchange={refreshMetricHistories}><option value="1h">Last hour</option><option value="24h">Last 24 hours</option><option value="7d">Last 7 days</option><option value="30d">Last 30 days</option><option value="365d">Last year</option></select></label></div>
              {#if metricLoading}<p class="metric-empty">Loading metrics…</p>
              {:else if latestMetric}
                <div class="resource-grid"><div><span>CPU</span><strong>{latestMetric.cpu_percent == null ? '—' : `${latestMetric.cpu_percent.toFixed(1)}%`}</strong></div><div><span>MEMORY</span><strong>{latestMetric.memory_used_percent.toFixed(1)}%</strong></div><div><span>LOAD / 1M</span><strong>{latestMetric.load_1.toFixed(2)}</strong></div><div><span>UPTIME</span><strong>{Math.floor(latestMetric.uptime_seconds / 3600)}h</strong></div><div><span>NETWORK RX</span><strong>{formatRate(counterHistoryRate('network_received_bytes'))}</strong></div><div><span>NETWORK TX</span><strong>{formatRate(counterHistoryRate('network_sent_bytes'))}</strong></div>{#if latestMetric.disk_used_percent != null}<div><span>DISK</span><strong>{latestMetric.disk_used_percent.toFixed(1)}%</strong><small>{((latestMetric.disk_available_bytes ?? 0) / 1024 ** 3).toFixed(1)} GiB free</small></div>{/if}{#if latestMetric.disk_read_bytes != null && latestMetric.disk_write_bytes != null}<div><span>DISK READ</span><strong>{formatRate(counterHistoryRate('disk_read_bytes'))}</strong></div><div><span>DISK WRITE</span><strong>{formatRate(counterHistoryRate('disk_write_bytes'))}</strong></div>{/if}</div>
                <div class="metric-charts host-metric-charts"><div><span>CPU · {metricRange}</span><svg viewBox="0 0 100 32" role="img" aria-label="CPU utilization history"><path d={metricPath('cpu_percent')} /></svg></div><div><span>Memory · {metricRange}</span><svg viewBox="0 0 100 32" role="img" aria-label="Memory utilization history"><path d={metricPath('memory_used_percent')} /></svg></div><div><span>Network received · {metricRange}</span><svg viewBox="0 0 100 32" role="img" aria-label="Network receive throughput history"><path d={networkRatePath('network_received_bytes')} /></svg></div><div><span>Network sent · {metricRange}</span><svg viewBox="0 0 100 32" role="img" aria-label="Network transmit throughput history"><path d={networkRatePath('network_sent_bytes')} /></svg></div></div>
                <p class="metric-timestamp">Observed {formatDate(latestMetric.collected_at)} · counter resets and gaps break the throughput line.</p>
              {:else}<p class="metric-empty">No host metric sample received yet.</p>{/if}
            </section>
            {:else if detailTab === 'Services'}
            <section class="metric-section" aria-label="Observed runtime services"><div class="metric-heading"><h3>Discovered runtime services</h3><span>{discoveryStatus === 'disabled' ? 'Disabled' : discoveryAt ? `${timeAgo(discoveryAt)}${Date.now() - new Date(discoveryAt).getTime() > 180_000 ? ' · stale' : ''}` : 'Not observed'}</span></div>
              <details><summary>Runtime metadata ({observedServices.length})</summary>
              {#if serviceDetailsTruncated}<p class="detail-note">Docker lifecycle metadata is sampled across containers in rotating batches; missing fields may be collected on a later cycle.</p>{/if}
              {#if discoveryLoading}<p class="metric-empty">Loading runtime observations…</p>{:else if discoveryStatus === 'disabled'}<p class="metric-empty">Runtime discovery is disabled. Configure Docker, systemd, PM2, process names, or FRP discovery on this Client.</p>{:else if discoveryStatus === 'error'}<p class="metric-empty">Collector error: {discoveryError || 'Runtime discovery is unavailable.'}{#if observedServices.length} Available service observations are shown below.{/if}</p>{/if}{#if !discoveryLoading && observedServices.length}<div class="observed-services">{#each observedServices as service (service.id)}<article><strong>{service.name}</strong><span>{service.state}{service.health ? ` · ${service.health}` : ''}</span>{#if service.frp}<small>FRP {service.frp.role}{service.frp.proxy_type ? ` · ${service.frp.proxy_type}` : ''}</small>{#if service.frp.role === 'client'}<small>{service.frp.local_address}:{service.frp.local_port || 'plugin'} → {service.frp.server_address}:{service.frp.remote_port || 'assigned'}</small>{#if service.frp.domains?.length}<small>{service.frp.domains.join(', ')}</small>{/if}{:else}<small>{service.frp.bind_address || 'Default bind'} · {service.ports?.join(', ') || 'default ports'}</small>{/if}<small>Configuration candidate · tunnel health not verified</small>{:else if service.runtime === 'systemd'}{#if service.description}<small>{service.description}</small>{/if}<small>{service.sub_state || service.state}{service.unit_file_state ? ` · ${service.unit_file_state}` : ''}{service.restart_count != null ? ` · ${service.restart_count} restarts` : ''}</small><small>{serviceMetricLabel(service.id)}{#if observedServiceMetrics.some((sample) => sample.service_id === service.id)} · sampled {timeAgo(observedServiceMetrics.find((sample) => sample.service_id === service.id)?.collected_at || '')}{/if}</small>{:else if service.runtime === 'pm2'}<small>{service.runtime_id}{service.restart_count != null ? ` · ${service.restart_count} restarts` : ''}</small>{#if service.started_at}<small>Started {new Date(service.started_at).toLocaleString()}</small>{/if}<small>{serviceMetricLabel(service.id)}{#if observedServiceMetrics.some((sample) => sample.service_id === service.id)} · sampled {timeAgo(observedServiceMetrics.find((sample) => sample.service_id === service.id)?.collected_at || '')}{/if}</small>{:else if service.runtime === 'process'}<small>Process name selector · {service.runtime_id}</small>{#if service.started_at}<small>Started {new Date(service.started_at).toLocaleString()}</small>{/if}<small>{serviceMetricLabel(service.id)}{#if observedServiceMetrics.some((sample) => sample.service_id === service.id)} · sampled {timeAgo(observedServiceMetrics.find((sample) => sample.service_id === service.id)?.collected_at || '')}{/if}</small>{:else}<small>{service.compose_project ? `${service.compose_project}/${service.compose_service}` : service.image || service.runtime_id}</small>{#if service.image}<small>{service.image}</small>{/if}{#if service.ports?.length}<small>TCP ports {service.ports.join(', ')}</small>{/if}{#if service.runtime === 'docker'}{#if service.restart_count != null}<small>{service.restart_count} restarts</small>{/if}{#if service.started_at}<small>Started {new Date(service.started_at).toLocaleString()}</small>{/if}{#if service.exit_code != null}<small>Exit code {service.exit_code}</small>{/if}<small>{serviceMetricLabel(service.id)}{#if observedServiceMetrics.some((sample) => sample.service_id === service.id)} · sampled {timeAgo(observedServiceMetrics.find((sample) => sample.service_id === service.id)?.collected_at || '')}{/if}</small>{/if}{/if}</article>{/each}</div><p class="metric-timestamp">Observed {discoveryAt ? new Date(discoveryAt).toLocaleString() : '—'}</p>{:else if discoveryStatus === 'ok'}<p class="metric-empty">No runtime services were reported by this collector.</p>{:else if discoveryStatus === 'unknown'}<p class="metric-empty">No runtime collector status has been reported yet.</p>{/if}
              </details>
              <label class="filter-select">History range <select bind:value={metricRange} onchange={refreshMetricHistories}><option value="1h">Last hour</option><option value="24h">Last 24 hours</option><option value="7d">Last 7 days</option><option value="30d">Last 30 days</option><option value="365d">Last year</option></select></label>
              {#if observedServices.some((service) => ['docker', 'pm2', 'systemd', 'process'].includes(service.runtime))}
                <div class="metric-heading service-history-heading"><h3>Service resource history</h3><label class="filter-select"><span class="sr-only">Service for resource history</span><select bind:value={serviceMetricService} onchange={selectServiceMetric}>{#each observedServices.filter((service) => ['docker', 'pm2', 'systemd', 'process'].includes(service.runtime)) as service (service.id)}<option value={service.id}>{service.name} · {service.runtime}</option>{/each}</select></label></div>
                {#if serviceMetricsTruncated}<p class="detail-note">The Client samples a bounded batch and rotates through additional eligible services between cycles.</p>{/if}
                {#if serviceMetricLoading}<p class="metric-empty">Loading service history…</p>
                {:else if serviceMetricHistory.length}<div class="metric-charts service-metric-charts"><div><span>CPU · {metricRange}</span><svg viewBox="0 0 100 32" role="img" aria-label="Service CPU history"><path d={serviceMetricPath('cpu_percent')} /></svg></div><div><span>{observedServices.find((service) => service.id === serviceMetricService)?.runtime === 'docker' ? 'Memory limit usage' : observedServices.find((service) => service.id === serviceMetricService)?.runtime === 'process' ? 'RSS · relative' : 'Memory · relative'} · {metricRange}</span><svg viewBox="0 0 100 32" role="img" aria-label="Service memory history"><path d={serviceMetricPath('memory_percent')} /></svg></div></div><p class="metric-timestamp">Samples are retained for the configured metrics period. PM2, systemd, and configured process candidates report memory without a configured limit.</p>
                {:else}<p class="metric-empty">No resource samples in this range. Docker requires Engine access; PM2 requires `monit` data in `pm2 jlist`; systemd requires available cgroup accounting properties.</p>{/if}
              {/if}
              <div class="metric-heading service-history-heading"><h3>Service state history</h3><span>recent changes · up to 100</span></div>
              {#if discoveryLoading}<p class="metric-empty">Loading service history…</p>
              {:else if observedServiceHistory.length}<div class="observed-services">{#each observedServiceHistory as event (`${event.service.id}-${event.observed_at}`)}<article><strong>{event.service.name}</strong><span>{event.event_type === 'removed' ? 'Removed' : event.event_type === 'added' ? 'Added' : 'Changed'} · {event.service.runtime}{event.event_type === 'removed' ? '' : ` · ${event.service.state}`}{event.event_type !== 'removed' && event.service.health ? ` · ${event.service.health}` : ''}</span>{#if event.service.image}<small>{event.service.image}</small>{/if}<small>{formatDate(event.observed_at)}</small></article>{/each}</div><p class="detail-note">Records first sightings, state changes, and removals only after the matching runtime collector reports a complete successful scan. Disabled, failed, legacy, or truncated scans never imply removal.</p>
              {:else}<p class="metric-empty">No service state changes have been recorded yet.</p>{/if}
            </section>
            {:else}
            <section class="metric-section" aria-label="Observed network sockets">
              <div class="metric-heading"><h3>Network sockets</h3><span>{discoveryStatus === 'disabled' ? 'Disabled' : `${observedConnections.length} groups${discoveryAt ? ` · ${timeAgo(discoveryAt)}` : ''}`}</span></div>
              {#if discoveryLoading}<p class="metric-empty">Loading network observations…</p>
              {:else if discoveryStatus === 'disabled'}<p class="metric-empty">Network discovery is disabled. Set HOMELABDOCK_NETWORK_DISCOVERY=true on this Client.</p>
              {:else if observedConnections.length}
                <div class="observed-services">{#each observedConnections.slice(0, 100) as connection (connection.id)}<article><strong>{connection.protocol.toUpperCase()} · {connection.state.replaceAll('_', ' ')}</strong><span>{socketAddress(connection.local_address, connection.local_port)}{connection.remote_address ? ` → ${socketAddress(connection.remote_address, connection.remote_port ?? 0)}` : ''}</span><small>{connection.count} matching socket{connection.count === 1 ? '' : 's'}{connection.processes?.length ? ` · process${connection.processes.length === 1 ? '' : 'es'}: ${connection.processes.join(', ')}` : ''}</small></article>{/each}</div>
                {#if networkTruncated || observedConnections.length > 100}<p class="metric-timestamp" role="status">Showing 100 of at most 512 aggregated groups{networkTruncated ? ' · collector cap reached' : ''}.</p>{/if}
                <p class="detail-note">Procfs observations include destination IPs. Short-lived sockets are aggregated; these records do not imply a service dependency or create topology edges.</p>
              {:else if discoveryStatus === 'error'}<p class="metric-empty">Network collector error: {discoveryError || 'Previous observations may be retained.'}</p>
              {:else}<p class="metric-empty">No socket observations. Enable network discovery to collect listening ports and TCP states.</p>{/if}
            </section>
            {/if}
            {#if detailTab === 'Access'}
            <button class="primary-button terminal-launch" type="button" onclick={() => openTerminal(selectedNode!)} disabled={!selectedNode.connected}>Open SSH terminal</button>
            <div class="revoke-actions">
              {#if selectedNode.rotation_requested}<p role="status">This Client will rotate its credential on its next successful HTTPS check.</p>{/if}
              <button class="text-button" onclick={() => void requestCredentialRotation()} disabled={requestingRotation || selectedNode.rotation_requested}>{selectedNode.rotation_requested ? 'Rotation requested' : requestingRotation ? 'Requesting rotation…' : 'Rotate Client credential'}</button>
              {#if confirmingRevoke}<p>This immediately revokes this Client credential.</p><button class="cancel-button" onclick={() => confirmingRevoke = false}>Cancel</button>{/if}
              <button class="revoke-button" onclick={() => void revokeSelected()}>{confirmingRevoke ? 'Confirm revoke' : 'Revoke Client access'}</button>
            </div>
            {/if}
          </dialog>
        {/if}

        {#if terminalTarget}
          {#await import('./TerminalDialog.svelte')}
            <p role="status">Loading terminal…</p>
          {:then terminal}
            <terminal.default host={terminalTarget.host} initialUser={terminalTarget.user} onClose={() => terminalTarget = null} />
          {:catch}<p role="alert">Could not load terminal. Reload the page to retry.</p>{/await}
        {/if}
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
