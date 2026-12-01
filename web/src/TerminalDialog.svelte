<script lang="ts">
  import { onMount } from 'svelte';
  import type { FitAddon as FitAddonType } from '@xterm/addon-fit';
  import type { Terminal as TerminalType } from '@xterm/xterm';

  let { host, initialUser, onClose }: { host: string; initialUser: string; onClose: () => void } = $props();
  let dialog = $state<HTMLDialogElement>();
  let surface = $state<HTMLDivElement>();
  let user = $state('');
  let port = $state(22);
  let status = $state('Not connected');
  let error = $state('');
  let busy = $state(false);
  let ready = $state(false);
  let socket: WebSocket | undefined;
  let terminal: TerminalType | undefined;
  let fit: FitAddonType | undefined;
  let keepalive: number | undefined;
  let resizeObserver: ResizeObserver | undefined;

  onMount(() => {
    user = initialUser;
    let disposed = false;
    const colors = document.createElement('span');
    colors.style.color = 'var(--text)';
    colors.style.backgroundColor = 'var(--surface)';
    document.body.append(colors);
    const style = getComputedStyle(colors);
    colors.remove();
    dialog?.showModal();
    void Promise.all([import('@xterm/xterm'), import('@xterm/addon-fit')]).then(([xterm, fitAddon]) => {
      if (disposed) return;
      terminal = new xterm.Terminal({
        allowProposedApi: false,
        cursorBlink: true,
        fontFamily: 'JetBrains Mono, Fira Code, ui-monospace, monospace',
        fontSize: 13,
        screenReaderMode: true,
        scrollback: 3000,
        theme: { foreground: style.color, background: style.backgroundColor, cursor: style.color, selectionBackground: 'rgba(231, 131, 162, .35)' },
      });
      fit = new fitAddon.FitAddon();
      terminal.loadAddon(fit);
      terminal.open(surface!);
      fit.fit();
      terminal.writeln(`HomeLabDock SSH · ${host}`);
      terminal.writeln('Host key verification is strict. Enter the SSH account password if prompted.');
      terminal.writeln('');
      terminal.onData((data) => {
        if (socket?.readyState === WebSocket.OPEN) socket.send(new TextEncoder().encode(data));
      });
      resizeObserver = new ResizeObserver(() => sendSize());
      resizeObserver.observe(surface!);
      ready = true;
    }).catch(() => {
      error = 'Terminal interface could not load. Reload this page and try again.';
      status = 'Unavailable';
    });
    return () => {
      disposed = true;
      resizeObserver?.disconnect();
      if (keepalive) window.clearInterval(keepalive);
      socket?.close(1000, 'terminal closed');
      terminal?.dispose();
    };
  });

  function sendSize() {
    if (!fit || !terminal) return;
    fit.fit();
    if (socket?.readyState === WebSocket.OPEN) {
      socket.send(JSON.stringify({ type: 'resize', cols: terminal.cols, rows: terminal.rows }));
    }
  }

  function connect(event: SubmitEvent) {
    event.preventDefault();
    if (!ready || busy || socket?.readyState === WebSocket.OPEN) return;
    error = '';
    busy = true;
    status = 'Connecting…';
    terminal?.writeln(`\r\nConnecting to ${user}@${host}:${port}…\r\n`);
    const params = new URLSearchParams({ node: host, user: user.trim(), port: String(port) });
    const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:';
    socket = new WebSocket(`${scheme}//${location.host}/api/terminal?${params}`);
    socket.binaryType = 'arraybuffer';
    socket.onopen = () => {
      busy = false;
      status = 'Connected';
      sendSize();
      terminal?.focus();
      keepalive = window.setInterval(() => {
        if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: 'ping' }));
      }, 25000);
    };
    socket.onmessage = (message) => {
      if (message.data instanceof ArrayBuffer) terminal?.write(new Uint8Array(message.data));
      else terminal?.writeln(`\r\n${String(message.data)}\r\n`);
    };
    socket.onerror = () => {
      busy = false;
      status = 'Connection failed';
      error = 'SSH could not connect. Check the host is online and its verified host key is in access/known_hosts.';
    };
    socket.onclose = () => {
      busy = false;
      status = 'Disconnected';
      if (keepalive) window.clearInterval(keepalive);
      keepalive = undefined;
    };
  }

  function close() {
    socket?.close(1000, 'operator closed terminal');
    dialog?.close();
  }
</script>

<dialog class="terminal-dialog" bind:this={dialog} aria-labelledby="terminal-title" onclose={onClose}>
  <header class="terminal-header">
    <div><h2 id="terminal-title">SSH terminal</h2><p role="status" aria-live="polite"><span class:connected={status === 'Connected'} class="terminal-state" aria-hidden="true"></span>{status} <span aria-hidden="true">·</span> {host}</p></div>
    <button class="icon-button" type="button" aria-label="Close terminal" onclick={close}><svg viewBox="0 0 20 20" aria-hidden="true"><path d="m5 5 10 10M15 5 5 15"/></svg></button>
  </header>
  <form class="terminal-connect" onsubmit={connect}>
    <label>SSH user<input bind:value={user} autocomplete="username" maxlength="32" pattern={"[A-Za-z_][A-Za-z0-9._-]{0,31}"} required disabled={status === 'Connected'} /></label>
    <label>Port<input bind:value={port} type="number" min="1" max="65535" required disabled={status === 'Connected'} /></label>
    <button class="primary-button" type="submit" disabled={!ready || busy || status === 'Connected'}>{busy ? 'Connecting…' : !ready ? 'Loading…' : status === 'Connected' ? 'Connected' : 'Connect'}</button>
    {#if status === 'Connected'}<button class="text-button terminal-disconnect" type="button" onclick={close}>End session</button>{/if}
  </form>
  {#if error}<p class="terminal-error" role="alert">{error}</p>{/if}
  <div class="terminal-surface" bind:this={surface} role="region" aria-label={`Interactive SSH terminal for ${host}`}></div>
  <footer class="terminal-footer">Uses the host's verified SSH identity over the reverse tunnel. Terminal input and output are not recorded.</footer>
</dialog>
