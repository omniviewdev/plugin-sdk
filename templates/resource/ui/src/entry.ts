import type { ContributionV1 } from '@omniviewdev/runtime/ui/pages/v1';

import { Overview } from './page.js';

// The second entry opens the app's own list of the type: it draws the columns that the catalog of pkg/ names and its schema declares, with search, sort and the object's own page. No page code is needed.
const nodes = [
  { id: 'overview', label: 'Overview', icon: 'house' },
  { id: 'notes', label: 'Notes', icon: 'list', page: 'omniview.schema', params: { type: 'note' } },
] as const;

/** What the plugin contributes to the window. */
export const contributionV1 = {
  plugin: { name: 'Template Resource' },
  rail: { icon: 'file-text' },
  // A page read in no connection draws only what `useNodes` answers, so the hook answers the same entries.
  sidebar: { label: 'Template Resource', title: 'Template Resource', nodes, useNodes: () => nodes },
  pages: {
    overview: { kind: 'custom', scope: 'plugin', title: 'Overview', icon: 'house', Body: Overview },
  },
  // No `landing`: with one, the app sends every entry that names no connection there, the list of the notes too.
  home: 'overview',
} satisfies ContributionV1;
