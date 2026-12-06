<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { Background, BackgroundVariant, Controls, MarkerType, MiniMap, SvelteFlow, type Edge, type Node } from '@xyflow/svelte';
  import '@xyflow/svelte/dist/style.css';
  import InfraNode from './InfraNode.svelte';
  import FlowReset from './FlowReset.svelte';
  import {
    declaredEndpointDomains,
    declaredRelationships,
    dependencyLayers,
    caddyRouteEvidence,
    groupCaddyRoutesByHost,
    frpConfigurationEvidence,
    nodeState,
    stateTone,
    observationIsStale,
    observedHostLinks,
    restoreLayoutPositions,
    topologyLayoutPositions,
    stepForceLayout,
    topologyNodesChanged,
    type FRPDomainEvidence,
    type CaddyRouteEvidence,
    type RuntimeService,
    type FRPServerEvidence,
    type RuntimeDiscovery,
  } from './topologyLayout';

  type Host = { id: string; name: string; hostname?: string; location?: string; description?: string; ssh_user?: string; access_routes?: string[]; addresses?: string[]; maintenance?: boolean };
  type ClientNode = { id: string; name: string; connected: boolean; last_seen: string };
  type Service = { id: string; name: string; host_id?: string; external?: boolean; runtime?: string; runtime_id?: string; endpoints?: string[]; ports?: number[]; depends_on?: string[] };
  type Connection = { id: string; source: string; destination: string; direction?: string; type: string; protocol?: string; source_port?: number; destination_port?: number; logical_dependency?: boolean; underlying_transport?: string; intermediary_connections?: string[]; description?: string; criticality?: string; maintenance?: boolean };
  type Discovery = RuntimeDiscovery & {
    collector_error?: string;
    connections?: Array<{ protocol: string; remote_address?: string; remote_port?: number; state: string; count: number; processes?: string[] }>;
    network_truncated?: boolean;
  };
  type Management = { source: string; destination: string; state: string; last_observation: string };
  type ServerStatus = 'checking' | 'online' | 'stale' | 'unavailable';
  type GraphData = {
    kind: 'host' | 'domain' | 'endpoint' | 'server' | 'caddy' | 'docker_service';
    refID: string;
    name: string;
    subtitle?: string;
    status?: string;
    clientID?: string;
    declaredServiceIDs?: string[];
    declaredHostIDs?: string[];
    endpoints?: string[];
    frpDomains?: FRPDomainEvidence[];
    frpServers?: FRPServerEvidence[];
    caddyRoutes?: CaddyRouteEvidence[];
    runtimeService?: RuntimeService;
    mobileLayout?: boolean;
    pinned?: boolean;
  };
  type GraphEdgeData = { kinds: string[]; relationshipTypes: string[]; labels: string[]; evidenceIDs: string[]; evidence: string[]; states: string[]; observedAt: string[] };
  type GraphNode = Node<GraphData>;
  type GraphEdge = Edge<GraphEdgeData>;
  type GraphInput = {
    hosts: Host[];
    enrolled: ClientNode[];
    services: Service[];
    connections: Connection[];
    discoveries: Discovery[];
    management: Management[];
    serverStatus: ServerStatus;
    query: string;
    statusFilter: 'all' | 'online' | 'unknown';
    showDeclared: boolean;
    showObserved: boolean;
    runtimeDiscoveryEnabled: boolean;
    relationshipFilter: string;
    mobileLayout: boolean;
  };
  type Props = {
    hosts: Host[];
    enrolled: ClientNode[];
    services: Service[];
    connections: Connection[];
    discoveries: Discovery[];
    management: Management[];
    serverStatus: ServerStatus;
    query: string;
    statusFilter: 'all' | 'online' | 'unknown';
    visible: boolean;
    onSelectHost: (nodeID: string) => void;
    onEditInventory: () => void;
    onEnrollHost: () => void;
    onLoadRuntimeDiscovery: (enabled: boolean) => void;
  };
  type DomainModel = {
    id: string;
    hostname: string;
    serviceIDs: Set<string>;
    hostIDs: Set<string>;
    endpoints: Set<string>;
    frpDomains: FRPDomainEvidence[];
  };
  type EdgeDetails = {
    kind: string;
    relationshipType: string;
    label: string;
    evidenceIDs?: string[];
    evidence?: string[];
    states?: string[];
    observedAt?: string[];
  };

  let props: Props = $props();
  const hosts = $derived(props.hosts);
  const enrolled = $derived(props.enrolled);
  const services = $derived(props.services);
  const connections = $derived(props.connections);
  const discoveries = $derived(props.discoveries);
  const management = $derived(props.management);
  const serverStatus = $derived(props.serverStatus);
  const query = $derived(props.query);
  const statusFilter = $derived(props.statusFilter);
  const visible = $derived(props.visible);
  const onSelectHost = $derived(props.onSelectHost);
  const onEditInventory = $derived(props.onEditInventory);
  const onEnrollHost = $derived(props.onEnrollHost);
  const onLoadRuntimeDiscovery = $derived(props.onLoadRuntimeDiscovery);

  const nodeTypes = { infra: InfraNode };
  const storageKey = `homelabdock-topology-v1:${typeof location === 'undefined' ? 'server' : location.host}`;
  let nodes = $state.raw<GraphNode[]>([]);
  let edges = $state.raw<GraphEdge[]>([]);
  let showDeclared = $state(true);
  let showObserved = $state(true);
  let runtimeDiscoveryEnabled = $state(false);
  let mobileLayout = $state(false);
  let relationshipFilter = $state('all');
  let selectedNodeID = $state('');
  let selectedEdgeID = $state('');
  let hoveredNodeID = $state('');
  let fitRevision = $state(0);
  let layoutSaveRevision = $state(0);
  let layoutStorageAvailable = $state(true);
  let pinnedNodeIDs = $state.raw<Set<string>>(new Set());
  let layoutRestored = false;
  let simulationFrame = 0;
  let simulationAlpha = 0;
  let simulationCenter = { x: 0, y: 0 };
  let simulationLinks: Array<readonly [string, string]> = [];
  let forceVelocities = new Map<string, { x: number; y: number }>();
  let simulationRunning = false;
  let reducedMotion = false;
  let draggedNodeID = '';
  let fitOnSettle = false;
  const relationshipTypes = $derived([...new Set([...connections.map((connection) => connection.type), 'declared_endpoint', 'service_dependency', 'management', 'observed_network', 'frp_config', 'caddy_config'])].sort());
  const selectedNode = $derived(nodes.find((node) => node.id === selectedNodeID));
  const selectedEdge = $derived(edges.find((edge) => edge.id === selectedEdgeID));
  const graph = $derived.by(() => buildGraph({
    hosts, enrolled, services, connections, discoveries, management, serverStatus, query, statusFilter,
    showDeclared, showObserved, runtimeDiscoveryEnabled, relationshipFilter, mobileLayout,
  }));

  onMount(() => {
    try {
      localStorage.getItem(storageKey);
    } catch {
      layoutStorageAvailable = false;
    }
    const media = window.matchMedia('(max-width: 720px)');
    const motion = window.matchMedia('(prefers-reduced-motion: reduce)');
    const update = () => mobileLayout = media.matches;
    const updateMotion = () => reducedMotion = motion.matches;
    update();
    updateMotion();
    media.addEventListener('change', update);
    motion.addEventListener('change', updateMotion);
    return () => {
      if (simulationFrame) cancelAnimationFrame(simulationFrame);
      media.removeEventListener('change', update);
      motion.removeEventListener('change', updateMotion);
    };
  });

  $effect(() => {
    const next = graph;
    untrack(() => applyGraph(next, !mobileLayout));
  });

  $effect(() => {
    const isVisible = visible;
    untrack(() => {
      if (!isVisible) {
        if (simulationFrame) {
          cancelAnimationFrame(simulationFrame);
          simulationFrame = 0;
        }
        simulationRunning = false;
      } else if (simulationAlpha > 0 && nodes.length > 1) {
        scheduleSimulation();
      }
    });
  });
  $effect(() => {
    if (layoutSaveRevision === 0 || mobileLayout) return;
    try {
      const positions = topologyLayoutPositions(untrack(() => nodes));
      localStorage.setItem(storageKey, JSON.stringify({ positions, pinned: [...untrack(() => pinnedNodeIDs)] }));
      layoutStorageAvailable = true;
    } catch {
      layoutStorageAvailable = false;
    }
  });

  function applyGraph(built: { nodes: GraphNode[]; edges: GraphEdge[] }, restore: boolean, reset = false) {
    const previousNodes = untrack(() => nodes);
    if (restore) {
      let raw = '';
      try {
        raw = localStorage.getItem(storageKey) ?? '';
      } catch {
        layoutStorageAvailable = false;
      }
      if (raw) {
        try {
          const saved = JSON.parse(raw) as unknown;
          if (saved && typeof saved === 'object' && !Array.isArray(saved)) {
            const record = saved as Record<string, unknown>;
            const positions = 'positions' in record ? record.positions : record;
            if (!layoutRestored && Array.isArray(record.pinned)) {
              pinnedNodeIDs = new Set(record.pinned.filter((id): id is string => typeof id === 'string'));
            }
            if (positions && typeof positions === 'object' && !Array.isArray(positions)) {
              built.nodes = restoreLayoutPositions(built.nodes, positions as Record<string, { x: number; y: number }>);
            }
          }
        } catch {
          // Invalid saved layout leaves the generated layout intact.
        }
      }
      layoutRestored = true;
    } else {
      layoutRestored = false;
    }
    if (previousNodes.length && !reset) {
      built.nodes = restoreLayoutPositions(built.nodes, topologyLayoutPositions(previousNodes));
    }
    nodes = built.nodes.map((node) => ({
      ...node,
      zIndex: 1,
      data: { ...node.data, pinned: pinnedNodeIDs.has(node.id) },
    }));
    edges = built.edges.map((edge) => ({ ...edge, zIndex: 0 }));
    simulationLinks = edges.map((edge) => [edge.source, edge.target] as const);
    if (selectedNodeID && !nodes.some((node) => node.id === selectedNodeID)) selectedNodeID = '';
    if (selectedEdgeID && !edges.some((edge) => edge.id === selectedEdgeID)) selectedEdgeID = '';
    if (hoveredNodeID && !nodes.some((node) => node.id === hoveredNodeID)) hoveredNodeID = '';
    updateHighlights();
    if (reset || topologyNodesChanged(previousNodes.map((node) => node.id), nodes.map((node) => node.id))) {
      startForceSimulation(reset || (previousNodes.length < 2 && nodes.length > 1));
    }
  }

  function buildGraph(input: GraphInput): { nodes: GraphNode[]; edges: GraphEdge[] } {
    const {
      hosts, enrolled, services, connections, discoveries, management, serverStatus, query, statusFilter,
      showDeclared, showObserved, runtimeDiscoveryEnabled, relationshipFilter, mobileLayout,
    } = input;
    const text = query.trim().toLowerCase();
    const matches = (value: string | undefined) => !text || !!value?.toLowerCase().includes(text);
    const clientsByName = new Map(enrolled.map((client) => [client.name, client]));
    const declaredNames = new Set(showDeclared ? hosts.map((host) => host.name) : []);
    const declaredHosts = showDeclared ? hosts.filter((host) => matches(`${host.name} ${host.hostname ?? ''} ${host.location ?? ''} ${host.id} ${(host.addresses ?? []).join(' ')}`)) : [];
    const extraClients = showObserved
      ? enrolled.filter((client) => !declaredNames.has(client.name) && matches(`${client.name} ${client.id}`))
      : [];
    const hostModels: Array<{ key: string; name: string; host?: Host; client?: ClientNode }> = [
      ...declaredHosts.map((host) => ({ key: `host:${host.id}`, name: host.name, host, client: clientsByName.get(host.name) })),
      ...extraClients.map((client) => ({ key: `node:${client.id}`, name: client.name, client })),
    ].filter(({ client }) => statusFilter === 'all' || statusFilter === 'online' && !!client?.connected || statusFilter === 'unknown' && !client?.connected);
    const hostNodes = new Map<string, string>();
    for (const model of hostModels) {
      if (model.host) hostNodes.set(model.host.id, model.key);
      if (model.client) hostNodes.set(model.client.id, model.key);
    }
    for (const host of hosts) {
      const model = hostModels.find((item) => item.name === host.name);
      if (model) hostNodes.set(host.id, model.key);
    }
    const hostNodeID = (id: string) => {
      const separator = id.indexOf(':');
      const prefix = id.slice(0, separator);
      return prefix === 'host' || prefix === 'node' ? hostNodes.get(id.slice(separator + 1)) ?? '' : '';
    };

    const declaredDomains = showDeclared ? declaredEndpointDomains(hosts, services) : [];
    const declaredLinks = showDeclared ? declaredRelationships(hosts, services, connections, declaredDomains) : [];
    const frpEvidence = showObserved && runtimeDiscoveryEnabled
      ? frpConfigurationEvidence(hosts, enrolled, discoveries)
      : { domains: [], servers: [] };
    const caddyRoutes = showObserved && runtimeDiscoveryEnabled
      ? caddyRouteEvidence(hosts, enrolled, discoveries)
      : [];
    const caddyGroups = groupCaddyRoutesByHost(caddyRoutes)
      .map(({ sourceID, routes }) => ({
        source: hostNodeID(sourceID),
        routes: routes.filter((route) => matches(`${route.domain} ${route.port ?? ''} ${route.target} ${route.targetService?.name ?? ''}`)),
      }))
      .filter(({ source, routes }) => !!source && routes.length > 0);

    const domainModels = new Map<string, DomainModel>();
    const getDomain = (id: string, hostname: string) => {
      const existing = domainModels.get(id);
      if (existing) return existing;
      const model: DomainModel = { id, hostname, serviceIDs: new Set(), hostIDs: new Set(), endpoints: new Set(), frpDomains: [] };
      domainModels.set(id, model);
      return model;
    };
    for (const domain of declaredDomains) {
      const model = getDomain(domain.id, domain.hostname);
      for (const id of domain.serviceIDs) model.serviceIDs.add(id);
      for (const id of domain.hostIDs) model.hostIDs.add(id);
      for (const endpoint of domain.endpoints) model.endpoints.add(endpoint);
    }
    for (const evidence of frpEvidence.domains) getDomain(evidence.id, evidence.hostname).frpDomains.push(evidence);

    const graphNodes: GraphNode[] = [];
    for (const model of hostModels) {
      const client = model.client;
      graphNodes.push({
        id: model.key,
        type: 'infra',
        position: { x: 0, y: 0 },
        width: 196,
        height: 116,
        data: {
          kind: 'host',
          refID: model.host?.id ?? client?.id ?? model.key,
          clientID: client?.id,
          name: model.name,
          subtitle: model.host?.location || model.host?.hostname || (model.host ? 'Declared host' : 'Enrolled Client'),
          status: model.host?.maintenance ? 'maintenance' : client ? nodeState(client) : 'unknown',
        },
      });
    }
    for (const model of domainModels.values()) {
      if (!matches(model.hostname)) continue;
      const staleFRP = model.frpDomains.length > 0 && !model.serviceIDs.size && model.frpDomains.every((item) => item.stale);
      const evidence = [
        ...(model.serviceIDs.size ? ['Declared endpoint'] : []),
        ...(model.frpDomains.length ? ['FRP config'] : []),
      ].join(' · ');
      graphNodes.push({
        id: model.id,
        type: 'infra',
        position: { x: 0, y: 0 },
        width: 196,
        height: 116,
        data: {
          kind: 'domain',
          refID: model.hostname,
          name: model.hostname,
          subtitle: evidence,
          status: staleFRP ? 'stale' : undefined,
          declaredServiceIDs: [...model.serviceIDs].sort(),
          declaredHostIDs: [...model.hostIDs].sort(),
          endpoints: [...model.endpoints].sort(),
          frpDomains: model.frpDomains,
        },
      });
    }
    const serverEvidenceByTarget = new Map<string, FRPServerEvidence[]>();
    for (const evidence of frpEvidence.servers) {
      if (evidence.resolution === 'host' || !matches(evidence.targetAddress)) continue;
      serverEvidenceByTarget.set(evidence.targetID, [...(serverEvidenceByTarget.get(evidence.targetID) ?? []), evidence]);
    }
    for (const [id, evidence] of serverEvidenceByTarget) {
      graphNodes.push({
        id,
        type: 'infra',
        position: { x: 0, y: 0 },
        width: 196,
        height: 116,
        data: {
          kind: 'endpoint',
          refID: id,
          name: evidence[0].targetAddress,
          subtitle: evidence.some((item) => item.resolution === 'ambiguous') ? 'FRP config · multiple managed Client matches' : 'FRP config target',
          status: evidence.every((item) => item.stale) ? 'stale' : undefined,
          frpServers: evidence,
        },
      });
    }

    const runtimeServiceNodeIDs = new Set<string>();
    for (const group of caddyGroups) {
      for (const route of group.routes) {
        if (!route.targetService || !route.targetID || runtimeServiceNodeIDs.has(route.targetID)) continue;
        const service = route.targetService;
        const composeIdentity = service.compose_project
          ? `${service.compose_project}/${service.compose_service || service.name}`
          : service.compose_service || 'Docker service';
        graphNodes.push({
          id: route.targetID,
          type: 'infra',
          position: { x: 0, y: 0 },
          width: 196,
          height: 116,
          data: {
            kind: 'docker_service',
            refID: service.id,
            name: service.name,
            subtitle: `Docker · ${composeIdentity}`,
            status: service.health || service.state,
            runtimeService: service,
          },
        });
        runtimeServiceNodeIDs.add(route.targetID);
      }
      const domainCount = new Set(group.routes.map((route) => route.domain)).size;
      graphNodes.push({
        id: `caddy:${group.source}`,
        type: 'infra',
        position: { x: 0, y: 0 },
        width: 196,
        height: 116,
        data: {
          kind: 'caddy',
          refID: group.source,
          name: 'Caddy',
          subtitle: `${group.routes.length} routes · ${domainCount} domains`,
          status: group.routes.every((route) => route.stale) ? 'stale' : 'configured',
          caddyRoutes: group.routes,
        },
      });
    }
    graphNodes.unshift({
      id: 'server:homelabdock',
      type: 'infra',
      position: { x: 24, y: 28 },
      width: 196,
      height: 116,
      data: {
        kind: 'server',
        refID: 'homelabdock-server',
        name: 'HomeLabDock Server',
        subtitle: 'Control plane',
        status: serverStatus === 'unavailable' ? 'offline' : serverStatus === 'checking' ? 'unknown' : serverStatus,
      },
    });

    const visibleNodeIDs = new Set(graphNodes.map((node) => node.id));
    const graphNodeID = (id: string) => visibleNodeIDs.has(id) ? id : hostNodeID(id);
    const graphEdges: GraphEdge[] = [];
    const edgeByPair = new Map<string, GraphEdge>();
    const mergeUnique = (first: string[], second: string[]) => [...new Set([...first, ...second])];
    const addEdge = (source: string, target: string, details: EdgeDetails) => {
      if (!source || !target || source === target || !visibleNodeIDs.has(source) || !visibleNodeIDs.has(target)) return;
      if (relationshipFilter !== 'all' && relationshipFilter !== details.relationshipType) return;
      const key = `${source}\0${target}`;
      const previous = edgeByPair.get(key);
      const data: GraphEdgeData = {
        kinds: [details.kind],
        relationshipTypes: [details.relationshipType],
        labels: [details.label],
        evidenceIDs: details.evidenceIDs ?? [],
        evidence: details.evidence ?? [],
        states: details.states ?? [],
        observedAt: details.observedAt ?? [],
      };
      if (previous) {
        const prior = previous.data ?? { kinds: [], relationshipTypes: [], labels: [], evidenceIDs: [], evidence: [], states: [], observedAt: [] };
        const combined: GraphEdgeData = {
          kinds: mergeUnique(prior.kinds, data.kinds),
          relationshipTypes: mergeUnique(prior.relationshipTypes, data.relationshipTypes),
          labels: mergeUnique(prior.labels, data.labels),
          evidenceIDs: mergeUnique(prior.evidenceIDs, data.evidenceIDs),
          evidence: mergeUnique(prior.evidence, data.evidence),
          states: mergeUnique(prior.states, data.states),
          observedAt: mergeUnique(prior.observedAt, data.observedAt),
        };
        previous.data = combined;
        const control = combined.kinds.includes('management');
        const observed = combined.kinds.some((kind) => kind === 'observed_network' || kind === 'frp_config' || kind === 'caddy_config');
        const color = control ? (combined.states.includes('connected') ? '--color-success' : '--color-warning') : observed ? '--color-warning' : '--color-secondary';
        const dashed = control ? !combined.states.includes('connected') : observed;
        previous.style = `stroke: var(${color}); stroke-width: ${control ? 2 : 1.6}${dashed ? '; stroke-dasharray: 5 4' : ''}`;
        previous.markerEnd = { type: MarkerType.ArrowClosed, color: `var(${color})` };
        return;
      }
      const color = details.kind === 'management'
        ? details.states?.includes('connected') ? '--color-success' : '--color-warning'
        : details.kind === 'observed_network' || details.kind === 'frp_config' || details.kind === 'caddy_config' ? '--color-warning' : '--color-secondary';
      const dashed = details.kind === 'observed_network' || details.kind === 'frp_config' || details.kind === 'caddy_config' || details.kind === 'management' && !details.states?.includes('connected');
      const edge: GraphEdge = {
        id: `edge:${source}:${target}`,
        source,
        target,
        type: 'default',
        zIndex: 0,
        markerEnd: { type: MarkerType.ArrowClosed, color: `var(${color})` },
        style: `stroke: var(${color}); stroke-width: ${details.kind === 'management' ? 2 : 1.6}${dashed ? '; stroke-dasharray: 5 4' : ''}`,
        data,
      };
      edgeByPair.set(key, edge);
      graphEdges.push(edge);
    };

    for (const relationship of declaredLinks) {
      const connection = connections.find((item) => relationship.evidenceIDs.includes(item.id));
      const domain = domainModels.get(relationship.target);
      const evidence = relationship.type === 'declared_endpoint'
        ? domain?.endpoints ? [...domain.endpoints] : []
        : connection
          ? [`${connection.id}: ${connection.source} → ${connection.destination}${connection.description ? ` · ${connection.description}` : ''}`]
          : relationship.evidenceIDs.map((id) => `${id} declares ${relationship.type === 'service_dependency' ? 'depends_on' : relationship.type}`);
      const label = relationship.type === 'declared_endpoint'
        ? 'Declared endpoint'
        : relationship.type === 'service_dependency' ? 'Service dependency' : relationship.type.replaceAll('_', ' ');
      addEdge(relationship.source, relationship.target, {
        kind: 'declared',
        relationshipType: relationship.type,
        label,
        evidenceIDs: relationship.evidenceIDs,
        evidence,
      });
    }
    if (showObserved && (relationshipFilter === 'all' || relationshipFilter === 'management')) {
      for (const link of management) {
        const client = enrolled.find((node) => node.name === link.source);
        const host = hosts.find((item) => item.name === link.source);
        const source = host ? hostNodes.get(host.id) : client ? hostNodes.get(client.id) : undefined;
        const state = link.state === 'connected' || link.state === 'online' ? 'connected' : link.state === 'stale' ? 'stale' : 'unknown';
        addEdge(source ?? '', 'server:homelabdock', {
          kind: 'management',
          relationshipType: 'management',
          label: `Control channel · ${state}`,
          evidenceIDs: [client?.id ?? link.source],
          evidence: [`${link.source} → ${link.destination}`],
          states: [state],
          observedAt: [link.last_observation],
        });
      }
    }
    if (showObserved && runtimeDiscoveryEnabled) {
      for (const link of observedHostLinks(hosts, services, enrolled, discoveries)) {
        addEdge(hostNodes.get(link.sourceHostID) ?? '', hostNodes.get(link.targetHostID) ?? '', {
          kind: 'observed_network',
          relationshipType: 'observed_network',
          label: `TCP ${link.port} · ${link.count}`,
          evidenceIDs: [link.targetServiceID],
          evidence: [`Fresh established TCP socket matched the explicit destination IP and unique service port ${link.port}.`],
          observedAt: [link.observedAt],
        });
      }
      for (const evidence of frpEvidence.domains) {
        addEdge(graphNodeID(evidence.sourceID), evidence.id, {
          kind: 'frp_config',
          relationshipType: 'frp_config',
          label: evidence.stale ? 'FRP domain config · stale' : 'FRP domain config',
          evidenceIDs: [evidence.serviceID],
          evidence: [`Configured FRP domain ${evidence.hostname}.`],
          states: [evidence.stale ? 'stale' : 'current'],
          observedAt: [evidence.collectedAt],
        });
      }
      for (const evidence of frpEvidence.servers) {
        addEdge(graphNodeID(evidence.sourceID), graphNodeID(evidence.targetID), {
          kind: 'frp_config',
          relationshipType: 'frp_config',
          label: `FRP config · ${evidence.serverPort || 'default'} / ${evidence.remotePort || 'assigned'}`,
          evidenceIDs: [evidence.serviceID],
          evidence: [
            `Configured server ${evidence.targetAddress}:${evidence.serverPort || 'default'} (${evidence.resolution === 'host' ? 'unique managed Client match' : evidence.resolution === 'ambiguous' ? 'ambiguous managed Client match' : 'no managed Client match'}).`,
            `Configured remote port ${evidence.remotePort || 'assigned by FRP'} → ${evidence.localAddress || '127.0.0.1'}:${evidence.localPort || 'plugin'}.`,
          ],
          states: [evidence.stale ? 'stale' : 'current'],
          observedAt: [evidence.collectedAt],
        });
      }
      for (const group of caddyGroups) {
        const caddyNodeID = `caddy:${group.source}`;
        const states = [...new Set(group.routes.map((route) => route.stale ? 'stale' : 'configured'))];
        const observedAt = [...new Set(group.routes.map((route) => route.collectedAt))];
        addEdge(group.source, caddyNodeID, {
          kind: 'caddy_config',
          relationshipType: 'caddy_config',
          label: `Caddy · ${group.routes.length} routes`,
          evidenceIDs: [...new Set(group.routes.map((route) => route.serviceID))],
          evidence: group.routes.map((route) => `${route.domain}:${route.port ?? 'unknown port'} → ${route.targetKind === 'docker' ? `Docker ${route.target}` : `upstream ${route.target}`}`),
          states,
          observedAt,
        });
        const targets = new Map<string, CaddyRouteEvidence[]>();
        for (const route of group.routes) {
          if (!route.targetID) continue;
          const targetRoutes = targets.get(route.targetID) ?? [];
          targetRoutes.push(route);
          targets.set(route.targetID, targetRoutes);
        }
        for (const [targetID, targetRoutes] of targets) {
          addEdge(caddyNodeID, targetID, {
            kind: 'caddy_config',
            relationshipType: 'caddy_config',
            label: `Docker upstream · ${targetRoutes[0].target}`,
            evidenceIDs: [...new Set([...targetRoutes.map((route) => route.serviceID), ...targetRoutes.map((route) => route.targetService?.id ?? '')].filter(Boolean))],
            evidence: targetRoutes.map((route) => `${route.domain}:${route.port ?? 'unknown port'} → ${route.target}`),
            states: [...new Set(targetRoutes.map((route) => route.stale ? 'stale' : 'configured'))],
            observedAt: [...new Set(targetRoutes.map((route) => route.collectedAt))],
          });
        }
      }
    }
    const layoutNodeIDs = graphNodes.filter((node) => node.id !== 'server:homelabdock').map((node) => node.id);
    const layoutLinks = graphEdges
      .filter((edge) => edge.source !== 'server:homelabdock' && edge.target !== 'server:homelabdock')
      .map((edge) => [edge.source, edge.target] as [string, string]);
    const ranks = dependencyLayers(layoutNodeIDs, layoutLinks);
    const byLayer = new Map<number, GraphNode[]>();
    for (const node of graphNodes) {
      if (node.id === 'server:homelabdock') continue;
      const rank = ranks.get(node.id) ?? 0;
      byLayer.set(rank, [...(byLayer.get(rank) ?? []), node]);
    }

    if (layoutLinks.length) {
      for (const [rank, layer] of byLayer) {
        let y = 28 + rank * 36;
        for (const node of layer) {
          node.position = { x: 280 + rank * 280, y };
          y += (node.height ?? 116) + 28;
        }
      }
    } else {
      for (const [index, node] of [...byLayer.values()].flat().entries()) {
        const angle = index * 2.399963229728653;
        const radius = 180 + Math.sqrt(index + 1) * 150;
        node.position = { x: 280 + Math.cos(angle) * radius, y: 180 + Math.sin(angle) * radius };
      }
    }
    for (const node of graphNodes) node.data.mobileLayout = mobileLayout;
    return { nodes: graphNodes, edges: graphEdges };
  }

  function updateHighlights() {
    const focusNodeID = hoveredNodeID || selectedNodeID;
    const focusEdge = focusNodeID ? undefined : edges.find((edge) => edge.id === selectedEdgeID);
    const relatedNodeIDs = new Set<string>();
    const relatedEdgeIDs = new Set<string>();
    if (focusNodeID) {
      relatedNodeIDs.add(focusNodeID);
      for (const edge of edges) {
        if (edge.source !== focusNodeID && edge.target !== focusNodeID) continue;
        relatedEdgeIDs.add(edge.id);
        relatedNodeIDs.add(edge.source === focusNodeID ? edge.target : edge.source);
      }
    } else if (focusEdge) {
      relatedEdgeIDs.add(focusEdge.id);
      relatedNodeIDs.add(focusEdge.source);
      relatedNodeIDs.add(focusEdge.target);
    }
    const hasFocus = relatedNodeIDs.size > 0;
    nodes = nodes.map((node) => ({
      ...node,
      class: hasFocus ? relatedNodeIDs.has(node.id) ? 'topology-highlight' : 'topology-dimmed' : undefined,
    }));
    edges = edges.map((edge) => ({
      ...edge,
      class: hasFocus ? relatedEdgeIDs.has(edge.id) ? 'topology-highlight' : 'topology-dimmed' : undefined,
    }));
  }

  function selectNode(event: { node: GraphNode }) {
    selectedNodeID = event.node.id;
    selectedEdgeID = '';
    updateHighlights();
  }

  function selectEdge(event: { edge: GraphEdge }) {
    selectedEdgeID = event.edge.id;
    selectedNodeID = '';
    updateHighlights();
  }

  function hoverNode(event: { node: GraphNode }) {
    hoveredNodeID = event.node.id;
    updateHighlights();
  }

  function leaveNode(event: { node: GraphNode }) {
    if (hoveredNodeID !== event.node.id) return;
    hoveredNodeID = '';
    updateHighlights();
  }

  function clearSelection() {
    selectedNodeID = '';
    selectedEdgeID = '';
    updateHighlights();
  }

  function toggleSelectedPin() {
    if (!selectedNodeID) return;
    const next = new Set(pinnedNodeIDs);
    if (next.has(selectedNodeID)) next.delete(selectedNodeID);
    else next.add(selectedNodeID);
    pinnedNodeIDs = next;
    nodes = nodes.map((node) => node.id === selectedNodeID
      ? { ...node, data: { ...node.data, pinned: next.has(node.id) } }
      : node);
    layoutSaveRevision++;
    forceVelocities.set(selectedNodeID, { x: 0, y: 0 });
    reheatSimulation();
  }

  function scheduleSimulation() {
    if (!visible || simulationFrame) return;
    simulationRunning = true;
    simulationFrame = requestAnimationFrame(tickSimulation);
  }

  function startForceSimulation(fitWhenDone: boolean) {
    if (simulationFrame) cancelAnimationFrame(simulationFrame);
    simulationFrame = 0;
    simulationRunning = false;
    simulationLinks = edges.map((edge) => [edge.source, edge.target] as const);
    forceVelocities = new Map();
    simulationCenter = nodes.length
      ? nodes.reduce((center, node) => ({ x: center.x + node.position.x / nodes.length, y: center.y + node.position.y / nodes.length }), { x: 0, y: 0 })
      : { x: 0, y: 0 };
    simulationAlpha = nodes.length > 1 ? 1 : 0;
    fitOnSettle = fitWhenDone;
    if (simulationAlpha > 0) scheduleSimulation();
    else finishSimulation();
  }

  function tickSimulation() {
    simulationFrame = 0;
    if (!simulationRunning || !visible) return;
    const forceNodes = nodes.map((node) => ({
      id: node.id,
      position: node.position,
      width: node.width ?? 196,
      height: node.height ?? 116,
      fixed: node.id === draggedNodeID || !!node.data.pinned,
    }));
    const maxSpeed = stepForceLayout(forceNodes, simulationLinks, forceVelocities, simulationCenter, simulationAlpha);
    nodes = nodes.map((node, index) => ({ ...node, position: { ...forceNodes[index].position } }));
    simulationAlpha *= reducedMotion ? 0.9 : 0.975;
    if (simulationAlpha <= 0.025 && maxSpeed <= 0.14) {
      finishSimulation();
      return;
    }
    scheduleSimulation();
  }

  function finishSimulation() {
    simulationFrame = 0;
    simulationRunning = false;
    simulationAlpha = 0;
    if (fitOnSettle && visible) fitRevision++;
    fitOnSettle = false;
    if (nodes.length > 1) layoutSaveRevision++;
  }

  function reheatSimulation() {
    simulationAlpha = Math.max(simulationAlpha, reducedMotion ? 0.4 : 0.6);
    fitOnSettle = false;
    scheduleSimulation();
  }

  function nodeDragStart(event: { targetNode: GraphNode | null }) {
    if (!event.targetNode) return;
    draggedNodeID = event.targetNode.id;
    forceVelocities.set(draggedNodeID, { x: 0, y: 0 });
    simulationAlpha = Math.max(simulationAlpha, 0.7);
    fitOnSettle = false;
    scheduleSimulation();
  }

  function nodeDrag(event: { targetNode: GraphNode | null }) {
    if (!event.targetNode) return;
    draggedNodeID = event.targetNode.id;
    simulationAlpha = Math.max(simulationAlpha, 0.22);
    fitOnSettle = false;
    scheduleSimulation();
  }

  function nodeDragStop(event: { targetNode: GraphNode | null }) {
    const nodeID = event.targetNode?.id ?? draggedNodeID;
    if (!nodeID) return;
    draggedNodeID = '';
    forceVelocities.set(nodeID, { x: 0, y: 0 });
    reheatSimulation();
  }

  function resetLayout() {
    try {
      localStorage.removeItem(storageKey);
      layoutStorageAvailable = true;
    } catch {
      layoutStorageAvailable = false;
    }
    pinnedNodeIDs = new Set<string>();
    applyGraph(graph, false, true);
  }

  function prettyState(state: string) {
    return state ? state.replaceAll('_', ' ') : 'Unknown';
  }

  function relationshipLabel(type: string) {
    if (type === 'service_dependency') return 'Service dependency';
    if (type === 'declared_endpoint') return 'Declared endpoint';
    if (type === 'management') return 'Control channel';
    if (type === 'observed_network') return 'Observed TCP';
    if (type === 'frp_config') return 'FRP configuration';
    if (type === 'caddy_config') return 'Caddy route / Docker upstream';
    return type.replaceAll('_', ' ');
  }

  function formatDate(value?: string | null) {
    const timestamp = value ? Date.parse(value) : Number.NaN;
    return Number.isFinite(timestamp) && timestamp > 0 ? new Date(timestamp).toLocaleString() : 'Not observed';
  }
</script>

<section class="topology-panel flow-panel" aria-label="Infrastructure topology graph">
  <div class="topology-heading"><div><h2>Infrastructure topology</h2><p>{hosts.length} declared hosts · {services.length} declared services · {connections.length} declared relationships · {enrolled.length} Clients</p></div><button class="text-button" type="button" onclick={onEditInventory}>Edit inventory</button></div>
  <div class="flow-toolbar" role="group" aria-label="Topology filters">
    <label><input type="checkbox" bind:checked={showDeclared} /> Declared</label>
    <label><input type="checkbox" bind:checked={showObserved} /> Observed</label>
    <label><input type="checkbox" checked={runtimeDiscoveryEnabled} disabled={!showObserved} onchange={(event) => { runtimeDiscoveryEnabled = event.currentTarget.checked; onLoadRuntimeDiscovery(runtimeDiscoveryEnabled); }} /> Runtime discovery</label>
    <label class="relationship-select">Relationship<select bind:value={relationshipFilter}><option value="all">All types</option>{#each relationshipTypes as type (type)}<option value={type}>{relationshipLabel(type)}</option>{/each}</select></label>
    <button type="button" class="text-button" onclick={resetLayout}>Reset layout</button>
  </div>
  {#if showObserved && runtimeDiscoveryEnabled}
    {#if discoveries.length === 0}<p class="discovery-status" role="status">No runtime discovery snapshots are available yet.</p>{/if}
    {#each discoveries.filter((item) => item.collector_status !== 'ok' || observationIsStale(item.collected_at)) as item (item.host)}
      <p class="discovery-status" role="status">{item.host}: {item.collector_status !== 'ok' ? `Collector error: ${item.collector_error || 'unavailable'}` : `Discovery snapshot stale · ${formatDate(item.collected_at)}`}</p>
    {/each}
    {#each discoveries.filter((item) => item.network_truncated) as item (item.host)}<p class="discovery-status" role="status">{item.host}: observed network records were truncated.</p>{/each}
  {/if}
  {#if hosts.length === 0 && enrolled.length === 0 && services.length === 0}
    <div class="topology-empty">
      <h3>No infrastructure mapped yet</h3>
      <p>Enroll a Client to see its host, then add inventory endpoints and relationships as you map the lab.</p>
      <button class="primary-button" type="button" onclick={onEnrollHost}>Enroll a Client</button>
    </div>
  {:else if graph.nodes.length === 1}
    <div class="topology-empty"><h3>No topology items match</h3><p>Add a declared host or absolute HTTP(S) endpoint, or adjust search and source filters.</p></div>
  {:else}
    <div class="flow-canvas">
      <SvelteFlow
        bind:nodes
        bind:edges
        {nodeTypes}
        onnodeclick={selectNode}
        onedgeclick={selectEdge}
        onnodepointerenter={hoverNode}
        onnodepointerleave={leaveNode}
        onnodedragstart={nodeDragStart}
        onnodedrag={nodeDrag}
        onnodedragstop={nodeDragStop}
        fitView
        fitViewOptions={{ padding: '18%' }}
        panOnDrag={true}
        zoomOnScroll={true}
        zoomOnPinch={true}
        elevateEdgesOnSelect={false}
        zIndexMode="manual"
        minZoom={0.12}
        maxZoom={2}
        deleteKey={null}
        ariaLabelConfig={{ 'node.a11yDescription.default': 'Press Enter or Space to select this topology node. Press Escape to clear selection.', 'node.a11yDescription.keyboardDisabled': 'This topology item is not keyboard movable.', 'edge.a11yDescription.default': 'Press Enter or Space to inspect this relationship. Press Escape to clear selection.', 'controls.ariaLabel': 'Topology controls', 'controls.zoomIn.ariaLabel': 'Zoom in on topology', 'controls.zoomOut.ariaLabel': 'Zoom out on topology', 'controls.fitView.ariaLabel': 'Fit topology to view', 'controls.interactive.ariaLabel': 'Toggle interactivity', 'minimap.ariaLabel': 'Topology overview map', 'handle.ariaLabel': 'Topology connection handle' }}
      >
        <Background variant={BackgroundVariant.Dots} gap={20} size={1} />
        <Controls />
        <MiniMap ariaLabel="Infrastructure topology overview map" pannable zoomable />
        <FlowReset fitRevision={fitRevision} {visible} {mobileLayout} />
      </SvelteFlow>
      {#if selectedNode || selectedEdge}
        <aside class="flow-inspector" aria-label="Selected topology evidence">
          <button class="inspector-close" aria-label="Close details" type="button" onclick={clearSelection}>×</button>
          {#if selectedNode}
            {@const data = selectedNode.data}
            <span class="flow-kicker">{data.kind === 'endpoint' ? 'CONFIGURED ENDPOINT' : data.kind === 'caddy' ? 'CADDY ROUTES' : data.kind === 'docker_service' ? 'DOCKER SERVICE' : data.kind.toUpperCase()}</span>
            <h3>{data.name}</h3>
            {#if data.kind === 'host'}
              {@const host = hosts.find((item) => item.id === data.refID)}
              {@const client = enrolled.find((item) => item.id === data.clientID) ?? enrolled.find((item) => item.name === host?.name)}
              {#if host?.description}<p>{host.description}</p>{/if}
              <dl>
                <div><dt>Evidence</dt><dd>{host ? 'Declared host inventory' : 'Enrolled Client'}</dd></div>
                {#if host?.hostname}<div><dt>Hostname</dt><dd>{host.hostname}</dd></div>{/if}
                {#if host?.location}<div><dt>Location</dt><dd>{host.location}</dd></div>{/if}
                {#if host?.addresses?.length}<div><dt>Addresses</dt><dd>{host.addresses.join(', ')}</dd></div>{/if}
                {#if host}<div><dt>Declared state</dt><dd>{host.maintenance ? 'Maintenance' : 'Normal'}</dd></div>{/if}
                <div><dt>Client observation</dt><dd class={`status-value tone-${stateTone(client?.connected ? 'online' : client ? nodeState(client) : 'unknown')}`}>{client?.connected ? 'Connected' : client ? prettyState(nodeState(client)) : 'Not observed'}</dd></div>
                {#if client}<div><dt>Last seen</dt><dd>{formatDate(client.last_seen)}</dd></div>{/if}
              </dl>
              {#if client}<button class="text-button" type="button" onclick={() => { onSelectHost(client.id); selectedNodeID = ''; }}>Open host details</button>{/if}
            {:else if data.kind === 'domain'}
              <dl>
                <div><dt>Evidence</dt><dd>{[data.declaredServiceIDs?.length ? 'Declared HTTP(S) endpoint' : '', data.frpDomains?.length ? 'FRP configuration' : ''].filter(Boolean).join(' · ')}</dd></div>
                {#if data.declaredHostIDs?.length}<div><dt>Declaring hosts</dt><dd>{data.declaredHostIDs.join(', ')}</dd></div>{/if}
                {#if data.declaredServiceIDs?.length}<div><dt>Source service IDs</dt><dd>{data.declaredServiceIDs.join(', ')}</dd></div>{/if}
                {#if data.endpoints?.length}<div><dt>Declared endpoint URLs</dt><dd>{data.endpoints.join('; ')}</dd></div>{/if}
                {#each data.frpDomains ?? [] as item (`${item.serviceID}-${item.collectedAt}`)}<div><dt>FRP config {item.stale ? '· Stale' : ''}</dt><dd>{item.serviceID} · {formatDate(item.collectedAt)}</dd></div>{/each}
              </dl>
            {:else if data.kind === 'caddy'}
              <p>Caddy route configuration only. It does not prove that a route is active, reachable, or healthy.</p>
              <dl>
                {#each data.caddyRoutes ?? [] as route (route.id)}
                  <div>
                    <dt>{route.domain}:{route.port ?? 'unknown port'}</dt>
                    <dd>{route.targetKind === 'docker' ? `Docker target · ${route.target}${route.targetService ? '' : ' · not uniquely matched'}` : `Upstream · ${route.target}`}{route.stale ? ' · stale' : ''}</dd>
                  </div>
                {/each}
                {#if data.caddyRoutes?.length}<div><dt>Configuration read</dt><dd>{data.caddyRoutes.every((route) => route.stale) ? 'Stale · ' : ''}{formatDate(data.caddyRoutes[0].collectedAt)}</dd></div>{/if}
              </dl>
            {:else if data.kind === 'endpoint'}
              <p>This is a configured FRP target. It does not establish server identity, an active tunnel, or endpoint health.</p>
              <dl>
                {#each data.frpServers ?? [] as item (`${item.serviceID}-${item.collectedAt}`)}
                  <div><dt>Configuration source</dt><dd>{item.serviceID}</dd></div>
                  <div><dt>Configured server</dt><dd>{item.targetAddress}:{item.serverPort ?? 'default'}</dd></div>
                  <div><dt>Remote port</dt><dd>{item.remotePort ?? 'Assigned by FRP'}</dd></div>
                  <div><dt>Configuration read</dt><dd>{item.stale ? 'Stale · ' : ''}{formatDate(item.collectedAt)}</dd></div>
                {/each}
              </dl>
            {:else if data.kind === 'docker_service'}
              <p>Observed Docker service state is independent of Caddy route configuration.</p>
              <dl>
                <div><dt>Runtime ID</dt><dd>{data.runtimeService?.runtime_id || 'Unknown'}</dd></div>
                <div><dt>Service state</dt><dd class={`status-value tone-${stateTone(data.runtimeService?.health || data.runtimeService?.state)}`}>{prettyState(data.runtimeService?.state ?? '')}</dd></div>
                {#if data.runtimeService?.health}<div><dt>Docker health</dt><dd class={`status-value tone-${stateTone(data.runtimeService.health)}`}>{data.runtimeService.health}</dd></div>{/if}
                {#if data.runtimeService?.compose_project}<div><dt>Compose identity</dt><dd>{data.runtimeService.compose_project}/{data.runtimeService.compose_service || data.runtimeService.name}</dd></div>{/if}
                <div><dt>Observed</dt><dd>{formatDate(data.runtimeService?.observed_at)}</dd></div>
              </dl>
            {:else}
              <p>The Client management control channel terminates at HomeLabDock Server. It is not an infrastructure service path.</p>
              <dl><div><dt>Evidence</dt><dd>Server control plane</dd></div><div><dt>Server status</dt><dd>{prettyState(serverStatus)}</dd></div></dl>
            {/if}
            <button class="text-button" type="button" aria-pressed={!!data.pinned} onclick={toggleSelectedPin}>{data.pinned ? 'Unpin node' : 'Pin node in layout'}</button>
          {:else if selectedEdge}
            {@const detail = selectedEdge.data as GraphEdgeData}
            <span class="flow-kicker">RELATIONSHIP EVIDENCE</span>
            <h3>{detail.relationshipTypes.map(relationshipLabel).join(' · ') || 'Topology relationship'}</h3>
            <dl>
              <div><dt>Relationship types</dt><dd>{detail.relationshipTypes.map(relationshipLabel).join(', ')}</dd></div>
              {#if detail.labels.length}<div><dt>Relationship details</dt><dd>{detail.labels.join('; ')}</dd></div>{/if}
              {#if detail.evidenceIDs.length}<div><dt>Evidence IDs</dt><dd>{detail.evidenceIDs.join(', ')}</dd></div>{/if}
              {#if detail.states.length}<div><dt>Observed state</dt><dd>{detail.states.map(prettyState).join(', ')}</dd></div>{/if}
              {#each detail.observedAt as timestamp (`at-${timestamp}`)}<div><dt>Observed</dt><dd>{formatDate(timestamp)}</dd></div>{/each}
              {#each detail.evidence as item (`evidence-${item}`)}<div><dt>Evidence</dt><dd>{item}</dd></div>{/each}
            </dl>
            {#if detail.kinds.includes('frp_config')}<p class="inspector-note">FRP edges show configuration only. Tunnel state, FRPS identity, and endpoint health remain unknown.</p>{/if}
            {#if detail.kinds.includes('caddy_config')}<p class="inspector-note">Caddy edges are plugin-reported configuration evidence; they do not verify live proxy traffic or Docker health.</p>{/if}
            {#if detail.kinds.includes('observed_network')}<p class="inspector-note">This fresh socket observation is not a durable dependency and is never saved to inventory.</p>{/if}
            {#if detail.kinds.includes('management')}<p class="inspector-note">The management control channel is separate from the host's infrastructure relationships.</p>{/if}
          {/if}
        </aside>
      {/if}
    </div>
  {/if}
  <div class="flow-legend">
    <span><i class="legend-declared"></i>Declared relationship</span>
    <span><i class="legend-management"></i>Client control channel</span>
    <span><i class="legend-observed"></i>Observed TCP · fresh only</span>
    <span><i class="legend-config"></i>FRP / Caddy configuration only</span>
    <small>{!layoutStorageAvailable ? 'Browser storage unavailable; layout is not saved.' : mobileLayout ? 'Mobile layout is automatic; mobile positions are not saved.' : 'Drag to arrange; layout is saved in this browser.'} Hover a node to highlight its neighbors; select an edge for exact relationship details and evidence. FRP and Caddy configuration never imply tunnel, route, or service health.</small>
  </div>
</section>

<style>
  .flow-toolbar { display: flex; flex-wrap: wrap; align-items: center; gap: 9px 16px; min-height: 48px; padding: 8px 12px; border-bottom: 1px solid var(--line); background: var(--surface); }
  .flow-toolbar label { display: inline-flex; align-items: center; gap: 7px; min-height: 36px; color: var(--muted); font-size: 11px; cursor: pointer; }
  .flow-toolbar label input { width: 15px; height: 15px; accent-color: var(--color-primary); }
  .relationship-select { margin-left: auto; }
  .relationship-select select { min-height: 34px; max-width: 200px; padding: 0 8px; border: 1px solid var(--line); border-radius: 5px; color: var(--text); background: var(--surface-raised); font-size: 11px; }
  .flow-toolbar .text-button { font-size: 11px; }
  .discovery-status { margin: 0; padding: 7px 12px; border-bottom: 1px solid var(--line); color: var(--muted); background: var(--surface); font-size: 10px; overflow-wrap: anywhere; }
  .topology-empty { display: grid; justify-items: center; gap: 9px; padding: 48px 20px; text-align: center; }
  .topology-empty h3, .topology-empty p { margin: 0; }
  .topology-empty p { max-width: 480px; color: var(--muted); font-size: 12px; line-height: 1.5; }
  .flow-canvas { position: relative; height: min(68vh, 760px); min-height: 480px; overflow: hidden; border-bottom: 1px solid var(--line); background: var(--surface-raised); }
  .flow-canvas :global(.svelte-flow) { --xy-node-background-color: var(--surface); --xy-node-color: var(--text); --xy-edge-stroke: var(--line-strong); --xy-controls-button-background-color: var(--surface); --xy-controls-button-color: var(--text); --xy-controls-button-border-color: var(--line); --xy-minimap-background-color: var(--surface); --xy-minimap-mask-background-color: color-mix(in srgb, var(--color-base-300) 65%, transparent); --xy-minimap-node-background-color: var(--color-secondary); }
  .flow-canvas :global(.svelte-flow__node.topology-dimmed), .flow-canvas :global(.svelte-flow__edge.topology-dimmed) { opacity: .18; transition: opacity 140ms ease; }
  .flow-canvas :global(.svelte-flow__node.topology-highlight), .flow-canvas :global(.svelte-flow__edge.topology-highlight) { opacity: 1; }
  .flow-canvas :global(.svelte-flow__edge.topology-highlight .svelte-flow__edge-path) { stroke-width: 2.4px; }
  .flow-canvas :global(.svelte-flow__minimap) { border: 1px solid var(--line); border-radius: 5px; }
  .flow-inspector { position: absolute; z-index: 5; top: 12px; right: 12px; width: min(320px,calc(100% - 24px)); max-height: calc(100% - 24px); overflow: auto; padding: 15px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--surface); box-shadow: var(--shadow); }
  .inspector-close { position: absolute; top: 6px; right: 8px; min-width: 32px; min-height: 32px; padding: 0 4px; border: 0; color: var(--muted); background: transparent; cursor: pointer; font-size: 18px; }
  .flow-kicker { color: var(--muted); font: 600 9px var(--font-mono); letter-spacing: .08em; }
  .flow-inspector h3 { margin: 6px 28px 7px 0; font-size: 14px; overflow-wrap: anywhere; }
  .flow-inspector p { margin: 5px 0 10px; color: var(--muted); font-size: 11px; line-height: 1.5; overflow-wrap: anywhere; }
  .flow-inspector dl { display: grid; gap: 0; margin: 9px 0; }
  .flow-inspector dl div { display: flex; justify-content: space-between; gap: 10px; padding: 7px 0; border-top: 1px solid var(--line); }
  .flow-inspector dt { color: var(--muted); font-size: 10px; }
  .flow-inspector dd { max-width: 68%; margin: 0; color: var(--text); font: 10px/1.45 var(--font-mono); text-align: right; overflow-wrap: anywhere; }
  .flow-inspector .text-button { margin-top: 4px; font-size: 11px; }
  .inspector-note { padding: 8px; border-radius: 5px; background: var(--surface-raised); }
  .flow-legend { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 16px; min-height: 42px; padding: 8px 12px; color: var(--muted); font-size: 10px; }
  .flow-legend span { display: inline-flex; align-items: center; gap: 6px; }
  .flow-legend i { width: 17px; border-top: 2px solid var(--color-secondary); }
  .flow-legend .legend-management { border-color: var(--color-success); }
  .flow-legend .legend-observed, .flow-legend .legend-config { border-top-style: dashed; border-color: var(--color-warning); }
  .flow-legend small { margin-left: auto; font-size: 10px; }
  @media (max-width: 720px) {
    .flow-toolbar { gap: 5px 10px; }
    .flow-toolbar label { min-height: 44px; }
    .relationship-select { flex: 1 1 100%; margin-left: 0; }
    .relationship-select select { width: 100%; max-width: none; min-height: 40px; }
    .flow-toolbar .text-button { min-height: 40px; }
    .flow-canvas { height: 64vh; min-height: 440px; }
    .flow-inspector { top: auto; right: 8px; bottom: 8px; left: 8px; width: auto; max-height: 45%; }
    .flow-legend small { flex-basis: 100%; margin-left: 0; }
  }
  @media (prefers-reduced-motion: reduce) {
    .flow-canvas :global(.svelte-flow__node.topology-dimmed), .flow-canvas :global(.svelte-flow__edge.topology-dimmed) { transition: none; }
  }
</style>
