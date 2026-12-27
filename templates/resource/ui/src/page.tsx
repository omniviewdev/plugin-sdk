import { KeyValue, Link, PageHeader, SectionCard, Stack } from '@omniviewdev/kit';

// The first page of the plugin: it says where the parts are. Make it what your reader needs first.
export function Overview() {
  return (
    <>
      <PageHeader title="Overview" tile={{ icon: 'house', tone: 'blue' }} />
      <Stack pad={16} gap={12}>
        <SectionCard title="Notes" pad actions={<Link to={{ page: 'omniview.schema', params: { type: 'note' } }}>Open notes</Link>}>
          <KeyValue
            labelWidth={160}
            rows={[
              { label: 'Change the notes in', value: 'pkg/provider.go', mono: true },
              { label: 'Change this page in', value: 'ui/src/page.tsx', mono: true },
            ]}
          />
        </SectionCard>
      </Stack>
    </>
  );
}
