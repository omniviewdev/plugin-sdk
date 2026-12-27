import type { ContributionV1 } from '@omniviewdev/runtime/ui/pages/v1';

import { Overview } from './page.js';

// The second entry opens the app's own list of the type: it draws the columns that the catalog of pkg/ names, with search, sort and the object's own page. No page code is needed.
const nodes = [
  { id: 'overview', label: 'Overview', icon: 'file-text' },
  { id: 'notes', label: 'Notes', icon: 'file-text', page: 'omniview.schema', params: { type: 'note' } },
] as const;

/** What the plugin contributes to the window. */
export const contributionV1 = {
  plugin: { name: 'Template Resource' },
  rail: { icon: 'file-text' },
  // A page read in no connection draws only what `useNodes` answers, so the hook answers the same entries.
  sidebar: { label: 'Template Resource', title: 'Template Resource', nodes, useNodes: () => nodes },
  pages: {
    overview: { kind: 'custom', scope: 'plugin', title: 'Overview', icon: 'file-text', Body: Overview },
  },
  home: 'overview',
  landing: 'overview',
} satisfies ContributionV1;
