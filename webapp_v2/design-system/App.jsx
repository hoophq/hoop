import { useEffect, useState } from 'react';
import { Box, Stack, Text, Title } from '@mantine/core';
import Tabs from '@/components/Tabs';
import classes from './design-system.module.css';
import PageNav from './PageNav';
import Primitives from './Primitives';
import Components from './Components';

const PAGES = ['primitives', 'components'];

function pageFromHash() {
  const page = window.location.hash.replace('#', '').split('/')[0];
  return PAGES.includes(page) ? page : 'primitives';
}

// Two pages, chosen by the URL hash so a link opens the right one:
// /design-system/#primitives and /design-system/#components. A section is
// after a slash: #primitives/typography (PageNav).
export default function App() {
  const [page, setPage] = useState(pageFromHash);

  useEffect(() => {
    const onHash = () => setPage(pageFromHash());
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);

  const select = (value) => {
    window.location.hash = value;
  };

  return (
    <Box className={classes.shell}>
      <Stack gap="xl">
        <Stack gap="sm">
          <Title order={1}>Design system</Title>
          <Text size="md" c="dimmed">
            Every value comes from src/theme.js and every example from src/components. Change the theme, and this page
            changes with it.
          </Text>
        </Stack>
        <Tabs value={page} onChange={select}>
          <Tabs.List>
            <Tabs.Tab value="primitives">Primitives</Tabs.Tab>
            <Tabs.Tab value="components">Components</Tabs.Tab>
          </Tabs.List>
        </Tabs>
        <Box className={classes.body}>
          <Box className={classes.content}>{page === 'primitives' ? <Primitives /> : <Components />}</Box>
          <PageNav key={page} page={page} />
        </Box>
      </Stack>
    </Box>
  );
}
