import type { ContributionV1 } from '@omniviewdev/runtime/ui/pages/v1';

import { Notes } from './page.js';

const nodes = [{ id: 'notes', label: 'Notes', icon: 'file-text' }] as const;

/** What the plugin contributes to the window. */
export const contributionV1 = {
  plugin: { name: 'Template UI' },
  rail: { icon: 'file-text' },
  // A page read in no connection draws only what `useNodes` answers, so the hook answers the same entry.
  sidebar: { label: 'Template UI', title: 'Template UI', nodes, useNodes: () => nodes },
  pages: {
    // The plugin has no connections, so its page is read in none: `scope: 'plugin'`.
    notes: { kind: 'custom', scope: 'plugin', title: 'Notes', icon: 'file-text', Body: Notes },
  },
  home: 'notes',
  landing: 'notes',
} satisfies ContributionV1;
