/** What this plugin knows of: its own type. The page lists it, and the tab of a Deployment shows the one of its name. */
export type Note = {
  readonly name: string;
  readonly owner: string;
  readonly text: string;
};

export const NOTES: readonly Note[] = [
  { name: 'checkout', owner: 'Payments', text: 'Ask before a restart during a sale.' },
  { name: 'search', owner: 'Discovery', text: 'Rebuilds its index for a minute after it starts.' },
];
