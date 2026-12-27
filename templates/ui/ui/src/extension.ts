import { defineViewOffer, definePlugin, hostPoints, types } from '@omniviewdev/runtime/ui/extensions/v2';

// A type of another plugin. Without that plugin there is no such resource, and the tab is not shown.
const deployments = types({ provider: 'kubernetes', type: 'k8s:apps/deployments' });

// A tab on each Deployment. views.tsx draws it, in the export of the same name.
const note = defineViewOffer(hostPoints.resourceTab, {
  label: 'Note',
  requests: ['name'],
  when: [{ type: deployments }],
});

export default definePlugin({ id: 'template-ui', offers: { note } });
