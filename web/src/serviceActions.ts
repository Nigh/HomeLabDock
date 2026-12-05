export type ServiceAction = 'start' | 'stop' | 'restart';

const actions: readonly ServiceAction[] = ['start', 'stop', 'restart'];

export function availableServiceActions(features: readonly string[], runtime: string, state: string): ServiceAction[] {
  if (runtime !== 'docker' && runtime !== 'pm2') return [];
  return actions.filter((action) => {
    const allowedState = action === 'start'
      ? ['created', 'exited', 'dead'].includes(state)
      : state === 'running';
    return allowedState && features.includes(`service_action_${runtime}_${action}`);
  });
}
