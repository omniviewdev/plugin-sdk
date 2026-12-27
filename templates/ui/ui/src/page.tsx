import { ListRows, PageHeader } from '@omniviewdev/kit';

import { NOTES } from './notes.js';

export function Notes() {
  return (
    <>
      <PageHeader title="Notes" tile={{ icon: 'file-text', tone: 'blue' }} />
      <ListRows label="Notes" rows={NOTES.map((note) => ({ id: note.name, title: note.name, detail: note.text, meta: note.owner }))} />
    </>
  );
}
