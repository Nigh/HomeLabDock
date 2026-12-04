import { mount } from 'svelte';
import App from './App.svelte';
import '@xterm/xterm/css/xterm.css';
import './app.css';
import './design-system.css';

mount(App, { target: document.getElementById('app')! });
