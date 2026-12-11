import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { MemoryRouter } from 'react-router-dom';
import { MantineProvider } from '@mantine/core';
import { Toaster } from 'sonner';
import { theme, cssVariablesResolver } from '@/theme';
import '@/themeStyles';
import App from './App';

// The same provider as the app (src/main.jsx). MemoryRouter: some components
// render links, and this page must not take the URL from them.
createRoot(document.getElementById('root')).render(
  <StrictMode>
    <MantineProvider theme={theme} defaultColorScheme="light" cssVariablesResolver={cssVariablesResolver}>
      <MemoryRouter>
        <App />
      </MemoryRouter>
      <Toaster position="top-right" />
    </MantineProvider>
  </StrictMode>
);
