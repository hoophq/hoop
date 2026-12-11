import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';
import { MantineProvider } from '@mantine/core';
import { theme, cssVariablesResolver } from '@/theme';
import { watchAccountSwitch } from '@/features/AccountSwitch';
import App from './App';

// The global CSS, in the order the cascade layers need (see themeStyles.js).
import './themeStyles';

// Signal to the parked ClojureScript bundle (which keeps a document-level
// keydown listener alive for its own command palette) that the React shell
// is in charge. Combined with __hoopReactShellCljsVisible toggled by
// ClojureApp.jsx, this lets the CLJS handler bail out on React-only routes
// instead of opening a second Radix dialog underneath the Mantine Spotlight.
window.__hoopReactShellPresent = true;

// A sign-in as another account in another tab reloads this one.
watchAccountSwitch();

createRoot(document.getElementById('root')).render(
  <StrictMode>
    <MantineProvider theme={theme} defaultColorScheme="light" cssVariablesResolver={cssVariablesResolver}>
      <BrowserRouter>
        <App />
      </BrowserRouter>
    </MantineProvider>
  </StrictMode>
);
